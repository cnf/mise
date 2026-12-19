package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// MergeParts folds the parts in drop into keep, in one transaction: every
// assembly line, variant option and board alias that pointed at a dropped part
// points at keep afterwards, empty fields on keep are filled from the dropped
// parts (first non-empty wins, in drop order), and the dropped parts are
// deleted. keep is renamed to name when name is not empty.
//
// Nothing records "merged from": the aliases already carry it where it
// matters (a re-import of the old board finds keep), and a list of old names
// would only grow.
func MergeParts(db *sql.DB, keep int64, drop []int64, name string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	k, err := getPartTx(tx, keep)
	if err != nil {
		return err
	}
	if k == nil {
		return fmt.Errorf("part %d not found", keep)
	}
	for _, id := range drop {
		if id == keep {
			continue
		}
		d, err := getPartTx(tx, id)
		if err != nil {
			return err
		}
		if d == nil {
			return fmt.Errorf("part %d not found", id)
		}
		fillEmpty(k, d)
		for _, q := range []string{
			`UPDATE assembly_line  SET part_id=? WHERE part_id=?`,
			`UPDATE variant_option SET part_id=? WHERE part_id=?`,
			`UPDATE part_alias     SET part_id=? WHERE part_id=?`,
		} {
			if _, err := tx.Exec(q, keep, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM part WHERE id=?`, id); err != nil {
			return err
		}
	}
	if err := combineLines(tx, keep); err != nil {
		return err
	}
	if name = strings.TrimSpace(name); name != "" {
		k.Name = name
	}
	_, err = tx.Exec(`UPDATE part SET name=?,description=?,unit_price=?,currency=?,vendor_url=?,datasheet_url=?,partdb_id=?,mpn=?,manufacturer=?,notes=?,updated_at=datetime('now') WHERE id=?`,
		k.Name, k.Description, k.UnitPrice, k.Currency, k.VendorURL, k.DatasheetURL, k.PartDBID, k.MPN, k.Manufacturer, k.Notes, keep)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return &NameTakenError{Name: k.Name}
		}
		return err
	}
	return tx.Commit()
}

// fillEmpty copies d's fields into the ones k leaves empty. Name, kind, unit
// and attrs stay k's: they describe what k is, not extra facts about it.
func fillEmpty(k, d *Part) {
	str := func(dst *string, src string) {
		if strings.TrimSpace(*dst) == "" {
			*dst = src
		}
	}
	str(&k.Description, d.Description)
	str(&k.VendorURL, d.VendorURL)
	str(&k.DatasheetURL, d.DatasheetURL)
	str(&k.MPN, d.MPN)
	str(&k.Manufacturer, d.Manufacturer)
	str(&k.Notes, d.Notes)
	if k.UnitPrice == nil && d.UnitPrice != nil {
		k.UnitPrice, k.Currency = d.UnitPrice, d.Currency
	}
	if k.PartDBID == nil {
		k.PartDBID = d.PartDBID
	}
}

// combineLines folds an assembly's lines for partID into one per assembly
// (and DNP state) after a merge: quantities add up, notes (the board refs)
// join, and manual steps that named a folded line name the kept one. A step
// that named both keeps "whole line" if either did, else the sum.
func combineLines(tx *sql.Tx, partID int64) error {
	rows, err := tx.Query(`SELECT id, assembly_id, dnp, qty, notes FROM assembly_line
		WHERE item_type='part' AND part_id=? ORDER BY assembly_id, dnp, sort, id`, partID)
	if err != nil {
		return err
	}
	type line struct {
		id, asm int64
		dnp     bool
		qty     float64
		notes   string
	}
	var ls []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.asm, &l.dnp, &l.qty, &l.notes); err != nil {
			rows.Close()
			return err
		}
		ls = append(ls, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := 0; i < len(ls); {
		first := ls[i]
		qty, notes := first.qty, []string{}
		if first.notes != "" {
			notes = append(notes, first.notes)
		}
		j := i + 1
		for ; j < len(ls) && ls[j].asm == first.asm && ls[j].dnp == first.dnp; j++ {
			l := ls[j]
			qty += l.qty
			if l.notes != "" {
				notes = append(notes, l.notes)
			}
			if _, err := tx.Exec(`UPDATE step_line AS a SET qty = CASE
					WHEN a.qty IS NULL OR b.qty IS NULL THEN NULL ELSE a.qty + b.qty END
				FROM step_line AS b WHERE a.line_id=? AND b.line_id=? AND a.step_id=b.step_id`, first.id, l.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE OR IGNORE step_line SET line_id=? WHERE line_id=?`, first.id, l.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM assembly_line WHERE id=?`, l.id); err != nil {
				return err
			}
		}
		if j > i+1 {
			if _, err := tx.Exec(`UPDATE assembly_line SET qty=?, notes=? WHERE id=?`, qty, strings.Join(notes, ", "), first.id); err != nil {
				return err
			}
		}
		i = j
	}
	return nil
}

func getPartTx(tx *sql.Tx, id int64) (*Part, error) {
	rows, err := tx.Query(`SELECT id,name,kind,description,unit_price,currency,vendor_url,datasheet_url,partdb_id,mpn,manufacturer,attrs,notes,unit FROM part WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ps, err := scanParts(rows)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	return &ps[0], nil
}
