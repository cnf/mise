package store

import "database/sql"

// PartFields is what the assistant stored for a part: naming fields as JSON
// and a short note.
type PartFields struct {
	Fields string
	Note   string
}

// AllPartFields maps part id to its stored assistant fields.
func AllPartFields(db *sql.DB) (map[int64]PartFields, error) {
	rows, err := db.Query(`SELECT part_id, fields, note FROM part_fields`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]PartFields{}
	for rows.Next() {
		var id int64
		var f PartFields
		if err := rows.Scan(&id, &f.Fields, &f.Note); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}

// SetPartFields stores (or replaces) a part's assistant fields.
func SetPartFields(db *sql.DB, partID int64, fieldsJSON, note string) error {
	_, err := db.Exec(`INSERT INTO part_fields (part_id, fields, note) VALUES (?,?,?)
		ON CONFLICT(part_id) DO UPDATE SET fields=excluded.fields, note=excluded.note`, partID, fieldsJSON, note)
	return err
}

// ClearPartFields drops a part's assistant fields, so the rules apply again.
func ClearPartFields(db *sql.DB, partID int64) error {
	_, err := db.Exec(`DELETE FROM part_fields WHERE part_id=?`, partID)
	return err
}
