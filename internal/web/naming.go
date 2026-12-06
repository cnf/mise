package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cnf/mise/internal/naming"
	"github.com/cnf/mise/internal/store"
)

// namingRow is one part on the naming page: what it is called now and what the
// template would call it.
type namingRow struct {
	Part     store.Part
	Proposed string
	Changed  bool
	Clash    int    // other parts proposed under the same name; >0 = likely duplicate
	Decided  bool   // the user already answered this exact proposal
	Assisted bool   // proposed from the assistant's fields, not the rules
	Note     string // the assistant's note on what it changed
	// AssistChanged names the fields where the assistant differs from the
	// rules; empty means it agreed with them.
	AssistChanged []string
	// AssistStale: the answer came from an older version of the
	// assistant's instructions.
	AssistStale bool
	Footprint   string // from the board import
}

// diffWord is one word of a name, marked for the review's word diff: Gone on
// the current name (it is not in the proposal), New on the proposal (it is
// not in the current name or footprint).
type diffWord struct {
	Text      string
	Gone, New bool
}

// diffTokens splits at spaces, _, -, and parentheses, case-folded, so "0805"
// in a proposal is found inside "R_0805_2012Metric".
func diffTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r == ' ' || r == '_' || r == '-' || r == '(' || r == ')'
	})
}

func tokenSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range diffTokens(s) {
		m[t] = true
	}
	return m
}

// NowName is the current name without the footprint an import appends to it:
// "2.7kΩ (R_0805_…)" → "2.7kΩ".
func (r namingRow) NowName() string {
	if r.Footprint != "" {
		if s, ok := strings.CutSuffix(r.Part.Name, " ("+r.Footprint+")"); ok {
			return s
		}
	}
	return r.Part.Name
}

// NowFootprint is the footprint to show under the name, unless the name is
// the footprint already.
func (r namingRow) NowFootprint() string {
	if r.Footprint == r.NowName() {
		return ""
	}
	return r.Footprint
}

// ShowDesc: the description says something the name and footprint don't.
func (r namingRow) ShowDesc() bool {
	d := r.Part.Description
	return d != "" && d != r.Footprint && !strings.Contains(r.Part.Name, d)
}

// NowWords marks the words of the current name the proposal drops.
func (r namingRow) NowWords() []diffWord {
	prop := tokenSet(r.Proposed)
	var out []diffWord
	for _, w := range strings.Fields(r.NowName()) {
		gone := true
		for _, t := range diffTokens(w) {
			if prop[t] {
				gone = false
			}
		}
		out = append(out, diffWord{Text: w, Gone: gone})
	}
	return out
}

// PropWords marks the words of the proposal that are new: not in the
// current name or its footprint.
func (r namingRow) PropWords() []diffWord {
	now := tokenSet(r.Part.Name + " " + r.Footprint)
	var out []diffWord
	for _, w := range strings.Fields(r.Proposed) {
		isNew := false
		for _, t := range diffTokens(w) {
			if !now[t] {
				isNew = true
			}
		}
		out = append(out, diffWord{Text: w, New: isNew})
	}
	return out
}

// changedFields lists the template fields where b differs from a.
func changedFields(a, b naming.Fields) []string {
	var out []string
	for _, c := range []struct {
		name string
		a, b string
	}{
		{"prefix", a.Prefix, b.Prefix}, {"mpn", a.MPN, b.MPN}, {"value", a.Value, b.Value},
		{"rating", a.Rating, b.Rating}, {"package", a.Package, b.Package},
	} {
		if c.a != c.b {
			out = append(out, c.name)
		}
	}
	return out
}

// Pending is a row still waiting for an answer: it would change the name, has
// not been answered, and does not collide (a collision is a merge, not a
// rename — names are unique, so only one of the group could take it).
func (r namingRow) Pending() bool { return r.Changed && !r.Decided && r.Clash == 0 }

// namingPage is the review list. GET shows every imported part with its
// proposed name; POST either saves the template or applies the answers. With
// ?assembly=N it covers only that assembly's parts (the import lands here).
func (s *Server) namingPage(w http.ResponseWriter, r *http.Request) {
	const kind = "electronic"
	asmID, _ := strconv.ParseInt(r.URL.Query().Get("assembly"), 10, 64)
	tmpl, err := store.NameTemplate(s.db, kind, naming.DefaultTemplate)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		back := "/parts/naming"
		if asmID != 0 {
			back += "?assembly=" + strconv.FormatInt(asmID, 10)
		}
		if r.FormValue("_action") == "template" {
			if err := store.SetNameTemplate(s.db, kind, r.FormValue("template")); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		if r.FormValue("_action") == "merge" {
			s.mergeFromNaming(w, r, back)
			return
		}
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		switch action := r.FormValue("_action"); action {
		case "assist", "reassist":
			if s.assist == nil {
				http.Error(w, "no assistant configured (start mise with -llm-url and -llm-model)", 400)
				return
			}
			if err := s.assistNaming(tmpl, asmID, action == "reassist"); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		case "unassist":
			rows, _, err := s.namingRowsFor(tmpl, asmID)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			for _, row := range rows {
				if row.Assisted {
					if err := store.ClearPartFields(s.db, row.Part.ID); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
				}
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		rows, _, err := s.namingRowsFor(tmpl, asmID)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		n, err := applyNameAnswers(s.db, rows, r.Form)
		if err != nil {
			var taken *store.NameTakenError
			if errors.As(err, &taken) {
				http.Error(w, err.Error(), 409)
				return
			}
			http.Error(w, err.Error(), 500)
			return
		}
		http.Redirect(w, r, back+sep+"answered="+strconv.Itoa(n), http.StatusSeeOther)
		return
	}

	rows, uncovered, err := s.namingRowsFor(tmpl, asmID)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var pending, clashing, settled []namingRow
	for _, row := range rows {
		switch {
		case row.Pending():
			pending = append(pending, row)
		case row.Clash > 0:
			clashing = append(clashing, row)
		default:
			settled = append(settled, row)
		}
	}
	data := map[string]any{
		"Template": tmpl, "Default": naming.DefaultTemplate, "Fields": naming.TemplateFields,
		"Pending": pending, "Clashing": clashGroups(clashing), "Settled": settled, "Uncovered": uncovered,
		"Answered": r.URL.Query().Get("answered"), "Merged": r.URL.Query().Get("merged"),
		"HasAssistant": s.assist != nil, "Assist": s.job.status(), "AnyAssisted": anyAssisted(rows),
		"Stale":    countStale(rows),
		"Imported": r.URL.Query().Get("imported"), "ImportErr": r.URL.Query().Get("ibom_step_error"),
		"Kept": r.URL.Query().Get("kept"), "Added": r.URL.Query().Get("added"), "Removed": r.URL.Query().Get("removed"),
		"Assembly": (*store.Assembly)(nil),
	}
	if asmID != 0 {
		a, err := store.GetAssembly(s.db, asmID)
		if err != nil || a == nil {
			http.NotFound(w, r)
			return
		}
		data["Assembly"] = a
	}
	s.render(w, "naming.html", data)
}

// applyNameAnswers applies the posted answers to pending rows, in one
// transaction. Per row the form carries ans_<id> = accept | keep (or nothing)
// and name_<id> = the name to accept, possibly edited. A row with no answer
// but an edited name counts as accepted: typing a name and losing it on
// "apply" would be a trap. _action=accept_rest / keep_rest answers only the
// rows still unanswered, so marking the exceptions and then taking the rest
// is one pass; a row's own answer always wins.
func applyNameAnswers(db *sql.DB, rows []namingRow, form url.Values) (int, error) {
	rest := form.Get("_action")
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, row := range rows {
		if !row.Pending() {
			continue
		}
		id := strconv.FormatInt(row.Part.ID, 10)
		ans := form.Get("ans_" + id)
		name := strings.TrimSpace(form.Get("name_" + id))
		if ans == "" && name != "" && name != row.Proposed {
			ans = "accept"
		}
		if ans == "" {
			switch rest {
			case "accept_rest":
				ans = "accept"
			case "keep_rest":
				ans = "keep"
			}
		}
		switch ans {
		case "accept":
			if name == "" {
				name = row.Proposed
			}
			err = store.DecideName(tx, row.Part.ID, row.Proposed, name)
		case "keep":
			err = store.DecideName(tx, row.Part.ID, row.Proposed, "")
		default:
			continue
		}
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// mergeFromNaming merges one group of likely duplicates: merge_<n> lists the
// part ids of group n, keep_<n> the one to keep and mname_<n> its name.
// Posting a group merges only that group (_group=n), so each merge is its
// own confirmed step.
func (s *Server) mergeFromNaming(w http.ResponseWriter, r *http.Request, back string) {
	g := r.FormValue("_group")
	keep, err := strconv.ParseInt(r.FormValue("keep_"+g), 10, 64)
	if err != nil {
		http.Error(w, "pick the part to keep", 400)
		return
	}
	var drop []int64
	for _, v := range r.Form["merge_"+g] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id != keep {
			drop = append(drop, id)
		}
	}
	if len(drop) == 0 {
		http.Error(w, "tick at least one other part to merge", 400)
		return
	}
	if err := store.MergeParts(s.db, keep, drop, r.FormValue("mname_"+g)); err != nil {
		var taken *store.NameTakenError
		if errors.As(err, &taken) {
			http.Error(w, err.Error(), 409)
			return
		}
		http.Error(w, err.Error(), 500)
		return
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, back+sep+"merged="+strconv.Itoa(len(drop)+1), http.StatusSeeOther)
}

func anyAssisted(rows []namingRow) bool {
	for _, r := range rows {
		if r.Assisted {
			return true
		}
	}
	return false
}

func countStale(rows []namingRow) int {
	n := 0
	for _, r := range rows {
		if r.AssistStale {
			n++
		}
	}
	return n
}

// clashGroup is a set of parts proposed under the same name.
type clashGroup struct {
	Proposed string
	Rows     []namingRow
}

func clashGroups(rows []namingRow) []clashGroup {
	var out []clashGroup
	for _, row := range rows { // rows arrive sorted by proposed name
		if n := len(out); n > 0 && out[n-1].Proposed == row.Proposed {
			out[n-1].Rows = append(out[n-1].Rows, row)
			continue
		}
		out = append(out, clashGroup{Proposed: row.Proposed, Rows: []namingRow{row}})
	}
	return out
}

// namingRowsFor loads the parts (all, or one assembly's direct part lines)
// and proposes names for them.
func (s *Server) namingRowsFor(tmpl string, asmID int64) ([]namingRow, []store.Part, error) {
	parts, err := store.ListParts(s.db, "")
	if err != nil {
		return nil, nil, err
	}
	if asmID != 0 {
		lines, err := store.Lines(s.db, asmID)
		if err != nil {
			return nil, nil, err
		}
		on := map[int64]bool{}
		for _, l := range lines {
			if l.PartID != nil {
				on[*l.PartID] = true
			}
		}
		kept := parts[:0]
		for _, p := range parts {
			if on[p.ID] {
				kept = append(kept, p)
			}
		}
		parts = kept
	}
	decided, err := store.NameDecisions(s.db)
	if err != nil {
		return nil, nil, err
	}
	assisted, err := store.AllPartFields(s.db)
	if err != nil {
		return nil, nil, err
	}
	rows, uncovered := namingRows(parts, tmpl, assisted)
	for i := range rows {
		rows[i].Decided = decided[rows[i].Part.ID] == rows[i].Proposed
	}
	return rows, uncovered, nil
}

// boardAttrs is what an iBOM import stores in part.attrs.
type boardAttrs struct {
	Refs      []string `json:"refs"`
	Value     string   `json:"value"`
	Footprint string   `json:"footprint"`
}

// namingRows proposes a name for every part with board data, sorted so parts
// proposed under the same name sit together. A part with stored assistant
// fields is named from those instead of the rules.
func namingRows(parts []store.Part, tmpl string, assisted map[int64]store.PartFields) (rows []namingRow, uncovered []store.Part) {
	count := map[string]int{}
	for _, p := range parts {
		var a boardAttrs
		if p.Kind != "electronic" || json.Unmarshal([]byte(p.Attrs), &a) != nil || a.Footprint == "" {
			uncovered = append(uncovered, p)
			continue
		}
		f := naming.WithRecordMPN(naming.Extract(a.Refs, a.Value, a.Footprint), p.MPN)
		row := namingRow{Part: p, Footprint: a.Footprint}
		if pf, ok := assisted[p.ID]; ok {
			var af naming.Fields
			if json.Unmarshal([]byte(pf.Fields), &af) == nil {
				row.Assisted, row.Note = true, pf.Note
				row.AssistStale = pf.Prompt != naming.PromptVersion
				row.AssistChanged = changedFields(f, af)
				f = af
			}
		}
		row.Proposed = naming.Render(tmpl, f)
		row.Changed = row.Proposed != p.Name
		rows = append(rows, row)
		count[row.Proposed]++
	}
	for i := range rows {
		rows[i].Clash = count[rows[i].Proposed] - 1
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Proposed < rows[j].Proposed })
	return rows, uncovered
}

// assistNaming starts the assistant on every part in scope (onlyStale: just
// those whose answer came from older instructions), in the background: the
// page returns at once and fills in as batches come back. Only one run at a
// time; a second press while one runs does nothing.
func (s *Server) assistNaming(tmpl string, asmID int64, onlyStale bool) error {
	rows, _, err := s.namingRowsFor(tmpl, asmID)
	if err != nil {
		return err
	}
	var in []naming.AskInput
	var examples []string
	for _, row := range rows {
		if row.Decided && !row.Changed && len(examples) < 15 {
			examples = append(examples, row.Part.Name)
		}
		if onlyStale && !row.AssistStale {
			continue
		}
		var a boardAttrs
		json.Unmarshal([]byte(row.Part.Attrs), &a)
		in = append(in, naming.AskInput{
			ID: row.Part.ID, Name: row.Part.Name, Refs: a.Refs, Value: a.Value, Footprint: a.Footprint,
			MPN: row.Part.MPN, Manufacturer: row.Part.Manufacturer, Description: row.Part.Description,
			Rules: naming.WithRecordMPN(naming.Extract(a.Refs, a.Value, a.Footprint), row.Part.MPN),
		})
	}
	if len(in) == 0 || !s.job.start(len(in)) {
		return nil
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := naming.Ask(ctx, s.assist, tmpl, examples, in, func(got map[int64]naming.Suggestion) error {
			for id, sug := range got {
				raw, _ := json.Marshal(sug.Fields)
				if err := store.SetPartFields(s.db, id, store.PartFields{Fields: string(raw), Note: sug.Note, Prompt: naming.PromptVersion}); err != nil {
					return err
				}
			}
			s.job.add(len(got))
			return nil
		})
		s.job.finish(err)
	}()
	return nil
}

// assistJob is the one background assistant run and how far it got.
type assistJob struct {
	mu      sync.Mutex
	running bool
	total   int
	done    int
	err     string
}

func (j *assistJob) start(total int) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		return false
	}
	j.running, j.total, j.done, j.err = true, total, 0, ""
	return true
}

func (j *assistJob) add(n int) { j.mu.Lock(); j.done += n; j.mu.Unlock() }

func (j *assistJob) finish(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	if err != nil {
		j.err = err.Error()
	}
}

// AssistStatus is what the page shows about the last run.
type AssistStatus struct {
	Running     bool
	Done, Total int
	Err         string
}

func (j *assistJob) status() AssistStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	return AssistStatus{Running: j.running, Done: j.done, Total: j.total, Err: j.err}
}
