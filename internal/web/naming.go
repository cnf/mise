package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"example.com/cnf/mise/internal/naming"
	"example.com/cnf/mise/internal/store"
)

// namingRow is one part on the naming page: what it is called now and what the
// template would call it.
type namingRow struct {
	Part     store.Part
	Proposed string
	Changed  bool
	Clash    int  // other parts proposed under the same name; >0 = likely duplicate
	Decided  bool // the user already answered this exact proposal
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
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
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
		"Imported": r.URL.Query().Get("imported"), "ImportErr": r.URL.Query().Get("ibom_step_error"),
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
	rows, uncovered := namingRows(parts, tmpl)
	for i := range rows {
		rows[i].Decided = decided[rows[i].Part.ID] == rows[i].Proposed
	}
	return rows, uncovered, nil
}

// namingRows proposes a name for every part with board data, sorted so parts
// proposed under the same name sit together.
func namingRows(parts []store.Part, tmpl string) (rows []namingRow, uncovered []store.Part) {
	count := map[string]int{}
	for _, p := range parts {
		var a struct {
			Refs      []string `json:"refs"`
			Value     string   `json:"value"`
			Footprint string   `json:"footprint"`
		}
		if p.Kind != "electronic" || json.Unmarshal([]byte(p.Attrs), &a) != nil || a.Footprint == "" {
			uncovered = append(uncovered, p)
			continue
		}
		name := naming.Render(tmpl, naming.Extract(a.Refs, a.Value, a.Footprint))
		rows = append(rows, namingRow{Part: p, Proposed: name, Changed: name != p.Name})
		count[name]++
	}
	for i := range rows {
		rows[i].Clash = count[rows[i].Proposed] - 1
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Proposed < rows[j].Proposed })
	return rows, uncovered
}
