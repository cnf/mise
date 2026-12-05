package store

import (
	"database/sql"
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
