package store

import "database/sql"

// PartFields is what the assistant stored for a part: naming fields as JSON,
// a short note, and the version of the instructions that produced them.
type PartFields struct {
	Fields string // the assistant's answer, JSON; "" = none
	Note   string
	Prompt string
	Own    string // values the user typed, JSON object; "{}" = none
}

// AllPartFields maps part id to its stored assistant fields.
func AllPartFields(db *sql.DB) (map[int64]PartFields, error) {
	rows, err := db.Query(`SELECT part_id, fields, note, prompt, own FROM part_fields`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]PartFields{}
	for rows.Next() {
		var id int64
		var f PartFields
		if err := rows.Scan(&id, &f.Fields, &f.Note, &f.Prompt, &f.Own); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}

// SetPartFields stores (or replaces) a part's assistant answer, leaving what
// the user typed alone.
func SetPartFields(db *sql.DB, partID int64, f PartFields) error {
	_, err := db.Exec(`INSERT INTO part_fields (part_id, fields, note, prompt) VALUES (?,?,?,?)
		ON CONFLICT(part_id) DO UPDATE SET fields=excluded.fields, note=excluded.note, prompt=excluded.prompt`,
		partID, f.Fields, f.Note, f.Prompt)
	return err
}

// ClearPartFields drops a part's assistant answer, so the rules apply again.
// Values the user typed stay; a row left with neither is removed.
func ClearPartFields(db *sql.DB, partID int64) error {
	if _, err := db.Exec(`UPDATE part_fields SET fields='', note='', prompt='' WHERE part_id=?`, partID); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM part_fields WHERE part_id=? AND own IN ('', '{}')`, partID)
	return err
}

// SetOwnFields stores the naming values the user typed for a part (a JSON
// object), leaving the assistant's answer alone.
func SetOwnFields(db *sql.DB, partID int64, own string) error {
	if own == "" {
		own = "{}"
	}
	_, err := db.Exec(`INSERT INTO part_fields (part_id, fields, own) VALUES (?, '', ?)
		ON CONFLICT(part_id) DO UPDATE SET own=excluded.own`, partID, own)
	if err != nil {
		return err
	}
	_, err = db.Exec(`DELETE FROM part_fields WHERE part_id=? AND own IN ('', '{}') AND fields=''`, partID)
	return err
}

// GetPartFields returns one part's stored fields (zero value when none).
func GetPartFields(db *sql.DB, partID int64) (PartFields, error) {
	f := PartFields{Own: "{}"}
	err := db.QueryRow(`SELECT fields, note, prompt, own FROM part_fields WHERE part_id=?`, partID).
		Scan(&f.Fields, &f.Note, &f.Prompt, &f.Own)
	if err == sql.ErrNoRows {
		return f, nil
	}
	return f, err
}
