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
	Kind        string
	// Missing: template fields nothing filled in. Shown beside the proposal
	// rather than as "?" inside it, so accepting never writes a "?".
	Missing []string
	// Inferred: assistant values the part's own text does not contain, i.e.
	// guessed rather than read.
	Inferred []string
	Own      bool // the user typed values for this part
	// Empty: no field has a value at all, so there is nothing to propose;
	// the part waits for the assistant or typed values.
	Empty bool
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
func changedFields(fields []string, a, b naming.Values) []string {
	var out []string
	for _, f := range fields {
		if strings.TrimSpace(a[f]) != strings.TrimSpace(b[f]) {
			out = append(out, f)
		}
	}
	return out
}

// Pending is a row still waiting for an answer: it would change the name, has
// not been answered, and does not collide (a collision is a merge, not a
// rename — names are unique, so only one of the group could take it).
func (r namingRow) Pending() bool { return r.Changed && !r.Decided && r.Clash == 0 && !r.Empty }

// namingPage is the review list. GET shows every imported part with its
// proposed name; POST either saves the template or applies the answers. With
// ?assembly=N it covers only that assembly's parts (the import lands here).
func (s *Server) namingPage(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kind == "" {
		kind = "electronic"
	}
	asmID, _ := strconv.ParseInt(r.URL.Query().Get("assembly"), 10, 64)
	tmpl, err := kindTemplate(s.db, kind)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		back := namingURL(kind, asmID)
		if r.FormValue("_action") == "template" {
			if err := store.SetNameTemplate(s.db, kind, r.FormValue("template")); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			s.suggested.drop(kind)
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		switch r.FormValue("_action") {
		case "suggest_template":
			if s.assist == nil {
				http.Error(w, "no assistant configured (start mise with -llm-url and -llm-model)", 400)
				return
			}
			if err := s.suggestTemplate(r.Context(), kind); err != nil {
				http.Error(w, err.Error(), 502)
				return
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		case "drop_suggestion":
			s.suggested.drop(kind)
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
			if tmpl == "" {
				http.Error(w, "this kind has no name template yet", 400)
				return
			}
			if err := s.assistNaming(kind, tmpl, asmID, action == "reassist"); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		case "unassist":
			rows, err := s.namingRowsFor(kind, tmpl, asmID)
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
		rows, err := s.namingRowsFor(kind, tmpl, asmID)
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

	rows, err := s.namingRowsFor(kind, tmpl, asmID)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var pending, clashing, settled, waiting []namingRow
	for _, row := range rows {
		switch {
		case row.Empty:
			waiting = append(waiting, row)
		case row.Pending():
			pending = append(pending, row)
		case row.Clash > 0:
			clashing = append(clashing, row)
		default:
			settled = append(settled, row)
		}
	}
	kinds, err := s.namingKinds(kind)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	t := naming.ParseTemplate(tmpl)
	sug, hasSug := s.suggested.get(kind)
	var sugProblems []string
	if hasSug {
		sugProblems = naming.ParseTemplate(sug.Text).Problems(sug.Text)
	}
	data := map[string]any{
		"Suggested": sug, "HasSuggested": hasSug, "SuggestedProblems": sugProblems,
		"Kind": kind, "Kinds": kinds, "Template": tmpl, "Format": t.Format, "Fields": t.Fields(), "Problems": t.Problems(tmpl),
		"Default": naming.DefaultTemplate, "Back": namingURL(kind, asmID),
		"Pending": pending, "Clashing": clashGroups(clashing), "Settled": settled, "Waiting": waiting,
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

// namingURL is the review page for kind (and assembly, when set).
func namingURL(kind string, asmID int64) string {
	q := url.Values{}
	if kind != "" && kind != "electronic" {
		q.Set("kind", kind)
	}
	if asmID != 0 {
		q.Set("assembly", strconv.FormatInt(asmID, 10))
	}
	if len(q) == 0 {
		return "/parts/naming"
	}
	return "/parts/naming?" + q.Encode()
}

// kindTemplate is kind's stored template text; electronic parts fall back to
// the built-in default, other kinds have none until the user writes one.
func kindTemplate(db *sql.DB, kind string) (string, error) {
	def := ""
	if kind == "electronic" {
		def = naming.DefaultTemplate
	}
	return store.NameTemplate(db, kind, def)
}

// namingKind is one entry of the kind picker on the review page.
type namingKind struct {
	Name        string
	Parts       int
	HasTemplate bool
	Current     bool
}

func (s *Server) namingKinds(current string) ([]namingKind, error) {
	kinds, err := store.PartKinds(s.db, "electronic", current)
	if err != nil {
		return nil, err
	}
	tmpls, err := store.NameTemplates(s.db)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	rows, err := s.db.Query(`SELECT kind, COUNT(*) FROM part GROUP BY kind`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		counts[k] = n
	}
	rows.Close()
	out := make([]namingKind, 0, len(kinds))
	for _, k := range kinds {
		_, has := tmpls[k]
		out = append(out, namingKind{Name: k, Parts: counts[k], HasTemplate: has || k == "electronic", Current: k == current})
	}
	return out, nil
}

// namingRowsFor loads kind's parts (all, or one assembly's direct part lines)
// and proposes names for them. A kind with no template has no rows.
func (s *Server) namingRowsFor(kind, tmpl string, asmID int64) ([]namingRow, error) {
	if strings.TrimSpace(tmpl) == "" {
		return nil, nil
	}
	parts, err := store.ListParts(s.db, "")
	if err != nil {
		return nil, err
	}
	var on map[int64]bool
	if asmID != 0 {
		lines, err := store.Lines(s.db, asmID)
		if err != nil {
			return nil, err
		}
		on = map[int64]bool{}
		for _, l := range lines {
			if l.PartID != nil {
				on[*l.PartID] = true
			}
		}
	}
	kept := parts[:0]
	for _, p := range parts {
		if p.Kind == kind && (on == nil || on[p.ID]) {
			kept = append(kept, p)
		}
	}
	decided, err := store.NameDecisions(s.db)
	if err != nil {
		return nil, err
	}
	stored, err := store.AllPartFields(s.db)
	if err != nil {
		return nil, err
	}
	rows := namingRows(kept, tmpl, stored)
	for i := range rows {
		rows[i].Decided = decided[rows[i].Part.ID] == rows[i].Proposed
	}
	return rows, nil
}

// boardAttrs is what an iBOM import stores in part.attrs.
type boardAttrs struct {
	Refs      []string `json:"refs"`
	Value     string   `json:"value"`
	Footprint string   `json:"footprint"`
}

// ruleValues are the fields the rules read from a part's board data; nil when
// it has none (made by hand, or not from a board).
func ruleValues(p store.Part) (naming.Values, boardAttrs) {
	var a boardAttrs
	if json.Unmarshal([]byte(p.Attrs), &a) != nil || a.Footprint == "" {
		return nil, a
	}
	return naming.WithRecordMPN(naming.Extract(a.Refs, a.Value, a.Footprint), p.MPN).Values(), a
}

// decodeValues reads a stored JSON object of field values; anything else is
// empty.
func decodeValues(raw string) naming.Values {
	v := naming.Values{}
	if raw == "" {
		return v
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return v
	}
	for k, x := range m {
		if s, ok := x.(string); ok {
			v[k] = s
		}
	}
	return v
}

// namingRows proposes a name for every part, sorted so parts proposed under
// the same name sit together. Fields come from, lowest first: the rules
// (board parts only), the assistant's answer, and values the user typed.
func namingRows(parts []store.Part, tmplText string, stored map[int64]store.PartFields) []namingRow {
	t := naming.ParseTemplate(tmplText)
	fields := t.Fields()
	version := naming.AnswerVersion(tmplText)
	count := map[string]int{}
	var rows []namingRow
	for _, p := range parts {
		rules, a := ruleValues(p)
		row := namingRow{Part: p, Footprint: a.Footprint, Kind: p.Kind}
		v := naming.Merge(rules)
		if pf, ok := stored[p.ID]; ok {
			if pf.Fields != "" {
				av := decodeValues(pf.Fields)
				row.Assisted, row.Note = true, pf.Note
				row.AssistStale = pf.Prompt != version
				row.AssistChanged = changedFields(fields, rules, av)
				guessed := naming.Values{}
				for _, f := range row.AssistChanged {
					guessed[f] = av[f]
				}
				row.Inferred = naming.Inferred(guessed, p.Name, p.Description, p.MPN, p.Manufacturer, p.Notes, p.Attrs)
				v = naming.Merge(v, av)
			}
			if own := decodeValues(pf.Own); len(own) > 0 {
				row.Own = true
				v = naming.Merge(v, own)
			}
		}
		row.Proposed = t.Render(v)
		row.Empty = row.Proposed == ""
		if rules == nil {
			row.Missing = t.Missing(v)
		}
		row.Changed = row.Proposed != p.Name
		rows = append(rows, row)
		if !row.Empty {
			count[row.Proposed]++
		}
	}
	for i := range rows {
		if !rows[i].Empty {
			rows[i].Clash = count[rows[i].Proposed] - 1
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Proposed < rows[j].Proposed })
	return rows
}

// assistNaming starts the assistant on every part of kind in scope
// (onlyStale: just those whose answer came from older instructions or an
// older template), in the background: the page returns at once and fills in
// as batches come back. Only one run at a time; a second press while one
// runs does nothing.
func (s *Server) assistNaming(kind, tmpl string, asmID int64, onlyStale bool) error {
	rows, err := s.namingRowsFor(kind, tmpl, asmID)
	if err != nil {
		return err
	}
	t := naming.ParseTemplate(tmpl)
	k := naming.AskKind{Template: t, Text: tmpl, InUse: map[string][]string{}}
	stored, err := store.AllPartFields(s.db)
	if err != nil {
		return err
	}
	inUse := map[string]map[string]int{}
	var in []naming.AskInput
	for _, row := range rows {
		if row.Decided && !row.Changed {
			if len(k.Examples) < 15 {
				k.Examples = append(k.Examples, row.Part.Name)
			}
			// the values behind a name the user accepted are the vocabulary
			// to reuse
			v := acceptedValues(row.Part, stored[row.Part.ID])
			for _, f := range t.Fields() {
				if x := v[f]; x != "" {
					if inUse[f] == nil {
						inUse[f] = map[string]int{}
					}
					inUse[f][x]++
				}
			}
		}
		if onlyStale && !row.AssistStale {
			continue
		}
		rules, a := ruleValues(row.Part)
		in = append(in, naming.AskInput{
			ID: row.Part.ID, Name: row.Part.Name, Kind: row.Part.Kind, Description: row.Part.Description,
			MPN: row.Part.MPN, Manufacturer: row.Part.Manufacturer, Notes: row.Part.Notes,
			Refs: a.Refs, Value: a.Value, Footprint: a.Footprint, Rules: rules,
		})
	}
	for f, m := range inUse {
		k.InUse[f] = mostUsed(m, 10)
	}
	if len(in) == 0 || !s.job.start(len(in)) {
		return nil
	}
	version := naming.AnswerVersion(tmpl)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := naming.Ask(ctx, s.assist, k, in, func(got map[int64]naming.Suggestion) error {
			for id, sug := range got {
				raw, _ := json.Marshal(sug.Fields)
				if err := store.SetPartFields(s.db, id, store.PartFields{Fields: string(raw), Note: sug.Note, Prompt: version}); err != nil {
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

// acceptedValues are the field values behind a part's current name.
func acceptedValues(p store.Part, pf store.PartFields) naming.Values {
	rules, _ := ruleValues(p)
	return naming.Merge(rules, decodeValues(pf.Fields), decodeValues(pf.Own))
}

// mostUsed returns up to n keys of m, most frequent first.
func mostUsed(m map[string]int, n int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if m[out[i]] != m[out[j]] {
			return m[out[i]] > m[out[j]]
		}
		return out[i] < out[j]
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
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

// partNamingView is the "naming fields" box on a part's page: per template
// field, what the user typed and what it falls back to.
type partNamingView struct {
	Format   string
	Proposed string
	Rows     []partNamingField
}

type partNamingField struct {
	Field, Own, From, Source, Hint string
}

// partNaming builds the box for p, or nil when p's kind has no template.
func (s *Server) partNaming(p *store.Part) (*partNamingView, error) {
	tmpl, err := kindTemplate(s.db, p.Kind)
	if err != nil || strings.TrimSpace(tmpl) == "" {
		return nil, err
	}
	pf, err := store.GetPartFields(s.db, p.ID)
	if err != nil {
		return nil, err
	}
	t := naming.ParseTemplate(tmpl)
	rules, _ := ruleValues(*p)
	assist := decodeValues(pf.Fields)
	own := decodeValues(pf.Own)
	v := &partNamingView{Format: t.Format, Proposed: t.Render(naming.Merge(rules, assist, own))}
	for _, f := range t.Fields() {
		row := partNamingField{Field: f, Own: own[f], Hint: t.Hint(f)}
		switch {
		case strings.TrimSpace(assist[f]) != "":
			row.From, row.Source = assist[f], "assistant: "+assist[f]
		case strings.TrimSpace(rules[f]) != "":
			row.From, row.Source = rules[f], "rules: "+rules[f]
		}
		v.Rows = append(v.Rows, row)
	}
	return v, nil
}

// saveOwnFields stores the values typed on a part's page for its kind's
// template fields. Fields of other templates already stored are kept, so
// switching a template back and forth loses nothing.
func (s *Server) saveOwnFields(id int64, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	pf, err := store.GetPartFields(s.db, id)
	if err != nil {
		return err
	}
	own := decodeValues(pf.Own)
	for k, vs := range r.PostForm {
		f, ok := strings.CutPrefix(k, "f_")
		if !ok || len(vs) == 0 {
			continue
		}
		if v := strings.TrimSpace(vs[0]); v != "" {
			own[f] = v
		} else {
			delete(own, f)
		}
	}
	raw, err := json.Marshal(own)
	if err != nil {
		return err
	}
	return store.SetOwnFields(s.db, id, string(raw))
}

// suggestedTemplates is the per-kind template proposal waiting for the user.
type suggestedTemplates struct {
	mu sync.Mutex
	m  map[string]naming.TemplateSuggestion
}

func (st *suggestedTemplates) get(kind string) (naming.TemplateSuggestion, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.m[kind]
	return s, ok
}

func (st *suggestedTemplates) set(kind string, s naming.TemplateSuggestion) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.m == nil {
		st.m = map[string]naming.TemplateSuggestion{}
	}
	st.m[kind] = s
}

func (st *suggestedTemplates) drop(kind string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.m, kind)
}

// suggestTemplate asks the assistant for a template for kind, from the
// kind's parts and the user's other templates, and keeps it for the page to
// show. One call, made while the request waits.
func (s *Server) suggestTemplate(ctx context.Context, kind string) error {
	parts, err := store.ListParts(s.db, "")
	if err != nil {
		return err
	}
	var in []naming.SuggestInput
	for _, p := range parts {
		if p.Kind == kind {
			in = append(in, naming.SuggestInput{Name: p.Name, Description: p.Description, MPN: p.MPN, Manufacturer: p.Manufacturer, Notes: p.Notes})
		}
	}
	others, err := store.NameTemplates(s.db)
	if err != nil {
		return err
	}
	delete(others, kind)
	for k, v := range others {
		if strings.TrimSpace(v) == "" {
			delete(others, k)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	sug, err := naming.SuggestTemplate(ctx, s.assist, kind, in, others)
	if err != nil {
		return err
	}
	s.suggested.set(kind, sug)
	return nil
}
