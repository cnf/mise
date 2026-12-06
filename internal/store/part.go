package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"example.com/cnf/mise/internal/value"
)

type Part struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Description  string   `json:"description"`
	UnitPrice    *float64 `json:"unit_price"`
	Currency     string   `json:"currency"`
	VendorURL    string   `json:"vendor_url"`
	DatasheetURL string   `json:"datasheet_url"`
	PartDBID     *int64   `json:"partdb_id"`
	MPN          string   `json:"mpn"`
	Manufacturer string   `json:"manufacturer"`
	Attrs        string   `json:"attrs"`
	Notes        string   `json:"notes"`
	Unit         string   `json:"unit"` // what Qty counts: pcs, cm, m, g, ...
}

// ---------- parts ----------

func ListParts(db *sql.DB, q string) ([]Part, error) {
	sqlStr := `SELECT id,name,kind,description,unit_price,currency,vendor_url,datasheet_url,partdb_id,mpn,manufacturer,attrs,notes,unit FROM part`
	var args []any
	if s := strings.TrimSpace(q); s != "" {
		sqlStr += ` WHERE name LIKE ? OR description LIKE ? OR attrs LIKE ? OR mpn LIKE ? OR manufacturer LIKE ?`
		// a space in the query also matches "_" or "-": KiCad footprints
		// join words with underscores ("1P1T NO" finds SW_Push_1P1T_NO_...).
		// LIKE's "_" matches any one character.
		like := "%" + strings.Join(strings.Fields(s), "_") + "%"
		args = append(args, like, like, like, like, like)
	}
	sqlStr += ` ORDER BY kind, name COLLATE NOCASE`
	rows, err := db.Query(sqlStr, args...)
	if err != nil {
		return nil, err
	}
	parts, err := scanParts(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	want, isValue := value.Parse(q)
	if !isValue {
		return parts, nil
	}
	// The query is a value ("100pf"): also match parts carrying the same value
	// in another spelling ("0.1nF"). Text matches stay; value matches join them
	// in the list's usual order.
	all, err := ListParts(db, "")
	if err != nil {
		return nil, err
	}
	hit := map[int64]bool{}
	for _, p := range parts {
		hit[p.ID] = true
	}
	var out []Part
	for _, p := range all {
		if hit[p.ID] || partHasValue(p, want) {
			out = append(out, p)
		}
	}
	return out, nil
}

// partHasValue reports whether p carries v: in the value an import recorded,
// or as a word of its name ("100μF 50V" → "100μF", "50V"). Units must agree
// when both sides state one; a bare number on either side matches any unit.
func partHasValue(p Part, v value.Value) bool {
	cands := strings.FieldsFunc(p.Name, func(r rune) bool {
		return r == ' ' || r == '(' || r == ')' || r == ','
	})
	var a struct {
		Value string `json:"value"`
	}
	if json.Unmarshal([]byte(p.Attrs), &a) == nil && a.Value != "" {
		cands = append(cands, a.Value)
	}
	for _, c := range cands {
		got, ok := value.Parse(c)
		if ok && got.Num == v.Num && (got.Unit == "" || v.Unit == "" || got.Unit == v.Unit) {
			return true
		}
	}
	return false
}

func GetPart(db *sql.DB, id int64) (*Part, error) {
	row := db.QueryRow(`SELECT id,name,kind,description,unit_price,currency,vendor_url,datasheet_url,partdb_id,mpn,manufacturer,attrs,notes,unit FROM part WHERE id=?`, id)
	var p Part
	err := row.Scan(&p.ID, &p.Name, &p.Kind, &p.Description, &p.UnitPrice, &p.Currency, &p.VendorURL, &p.DatasheetURL, &p.PartDBID, &p.MPN, &p.Manufacturer, &p.Attrs, &p.Notes, &p.Unit)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func UpsertPart(db *sql.DB, p *Part) (int64, error) {
	if p.Attrs == "" {
		p.Attrs = "{}"
	}
	if p.Currency == "" {
		p.Currency = "EUR"
	}
	if strings.TrimSpace(p.Unit) == "" {
		p.Unit = "pcs"
	}
	if p.ID == 0 {
		res, err := db.Exec(`INSERT INTO part (name,kind,description,unit_price,currency,vendor_url,datasheet_url,partdb_id,mpn,manufacturer,attrs,notes,unit)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Kind, p.Description, p.UnitPrice, p.Currency, p.VendorURL, p.DatasheetURL, p.PartDBID, p.MPN, p.Manufacturer, p.Attrs, p.Notes, p.Unit)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := db.Exec(`UPDATE part SET name=?,kind=?,description=?,unit_price=?,currency=?,vendor_url=?,datasheet_url=?,partdb_id=?,mpn=?,manufacturer=?,attrs=?,notes=?,unit=?,updated_at=datetime('now') WHERE id=?`,
		p.Name, p.Kind, p.Description, p.UnitPrice, p.Currency, p.VendorURL, p.DatasheetURL, p.PartDBID, p.MPN, p.Manufacturer, p.Attrs, p.Notes, p.Unit, p.ID)
	return p.ID, err
}

func DeletePart(db *sql.DB, id int64) error {
	uses := []struct {
		q    string
		what string
	}{
		{`SELECT COUNT(*) FROM assembly_line WHERE part_id=?`, "assembly line(s)"},
		{`SELECT COUNT(*) FROM variant_option WHERE part_id=?`, "variant option(s)"},
	}
	for _, u := range uses {
		var n int
		if err := db.QueryRow(u.q, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("part is used by %d %s", n, u.what)
		}
	}
	_, err := db.Exec(`DELETE FROM part WHERE id=?`, id)
	return err
}

func scanParts(rows *sql.Rows) ([]Part, error) {
	var out []Part
	for rows.Next() {
		var p Part
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind, &p.Description, &p.UnitPrice, &p.Currency, &p.VendorURL, &p.DatasheetURL, &p.PartDBID, &p.MPN, &p.Manufacturer, &p.Attrs, &p.Notes, &p.Unit); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
