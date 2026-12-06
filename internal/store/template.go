package store

import (
	"database/sql"
	"sort"
	"strings"
)

// NameTemplate returns the stored name template for kind, or def when none
// has been saved.
func NameTemplate(db *sql.DB, kind, def string) (string, error) {
	var t string
	err := db.QueryRow(`SELECT template FROM name_template WHERE kind=?`, kind).Scan(&t)
	if err == sql.ErrNoRows {
		return def, nil
	}
	return t, err
}

// SetNameTemplate saves kind's template; a blank one removes the row, which
// restores the default.
func SetNameTemplate(db *sql.DB, kind, tmpl string) error {
	if strings.TrimSpace(tmpl) == "" {
		_, err := db.Exec(`DELETE FROM name_template WHERE kind=?`, kind)
		return err
	}
	_, err := db.Exec(`INSERT INTO name_template (kind, template) VALUES (?,?)
		ON CONFLICT(kind) DO UPDATE SET template=excluded.template`, kind, strings.TrimSpace(tmpl))
	return err
}

// NameTemplates maps every kind with a stored template to its text.
func NameTemplates(db *sql.DB) (map[string]string, error) {
	rows, err := db.Query(`SELECT kind, template FROM name_template`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, t string
		if err := rows.Scan(&k, &t); err != nil {
			return nil, err
		}
		out[k] = t
	}
	return out, rows.Err()
}

// PartKinds lists the kinds in use on parts or templates, plus extra, sorted
// and without duplicates. Kinds are open text; this is what forms suggest.
func PartKinds(db *sql.DB, extra ...string) ([]string, error) {
	rows, err := db.Query(`SELECT kind FROM part UNION SELECT kind FROM name_template`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if k = strings.TrimSpace(k); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		add(k)
	}
	for _, k := range extra {
		add(k)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// NameDecisions maps part id to the proposed name the user already answered.
func NameDecisions(db *sql.DB) (map[int64]string, error) {
	rows, err := db.Query(`SELECT part_id, proposed FROM name_decision`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// DecideName records that proposed has been answered for partID and, when
// newName is not empty, renames the part to it. Accept passes the proposal,
// edit passes the edited text, keep-as-is passes "".
func DecideName(q querier, partID int64, proposed, newName string) error {
	if newName = strings.TrimSpace(newName); newName != "" {
		if _, err := q.Exec(`UPDATE part SET name=?, updated_at=datetime('now') WHERE id=?`, newName, partID); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return &NameTakenError{Name: newName}
			}
			return err
		}
	}
	_, err := q.Exec(`INSERT INTO name_decision (part_id, proposed) VALUES (?,?)
		ON CONFLICT(part_id) DO UPDATE SET proposed=excluded.proposed`, partID, proposed)
	return err
}

// NameTakenError is a rename refused because another part has that name.
type NameTakenError struct{ Name string }

func (e *NameTakenError) Error() string {
	return "another part is already called " + `"` + e.Name + `"`
}
