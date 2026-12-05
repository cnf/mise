package web

import (
	"encoding/json"
	"net/http"
	"sort"

	"example.com/cnf/mise/internal/naming"
	"example.com/cnf/mise/internal/store"
)

// namingRow is one part on the naming preview: what it is called now and what
// the template would call it.
type namingRow struct {
	Part     store.Part
	Proposed string
	Changed  bool
	Clash    int // other parts proposed under the same name; >0 = likely duplicate
}

// namingPreview shows, for every part a board import created, the name the
// current template would give it. It writes nothing but the template: renaming
// is a later, reviewed step. Parts without board data (made by hand, or not
// electronic) are listed apart, because no rule covers them yet.
func (s *Server) namingPreview(w http.ResponseWriter, r *http.Request) {
	const kind = "electronic"
	if r.Method == http.MethodPost {
		if err := store.SetNameTemplate(s.db, kind, r.FormValue("template")); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		http.Redirect(w, r, "/parts/naming", http.StatusSeeOther)
		return
	}
	tmpl, err := store.NameTemplate(s.db, kind, naming.DefaultTemplate)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	parts, err := store.ListParts(s.db, "")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	rows, uncovered := namingRows(parts, tmpl)
	clashes, changed := 0, 0
	for _, row := range rows {
		if row.Clash > 0 {
			clashes++
		}
		if row.Changed {
			changed++
		}
	}
	s.render(w, "naming.html", map[string]any{
		"Template": tmpl, "Default": naming.DefaultTemplate, "Fields": naming.TemplateFields,
		"Rows": rows, "Uncovered": uncovered, "Changed": changed, "Clashes": clashes,
	})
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
