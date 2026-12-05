package store

import (
	"database/sql"
	"encoding/json"
	"strings"

	"example.com/cnf/mise/internal/value"
)

// A part alias is one raw way a board names a part: the value text (as its
// value.Key, so "1k" and "1kΩ" are one alias) plus the footprint. The import
// finds parts through aliases, never through the part's display name, so the
// name is free to be edited. An alias row exists per distinct spelling, not per
// import, so the table stays small as projects accumulate.

type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

// AliasKey returns the stored form of a raw value + footprint pair.
func AliasKey(rawValue, footprint string) (valueKey, fp string) {
	return value.Key(rawValue), strings.TrimSpace(footprint)
}

// FindPartByAlias returns the part a raw value + footprint maps to, or 0.
func FindPartByAlias(q querier, rawValue, footprint string) (int64, error) {
	vk, fp := AliasKey(rawValue, footprint)
	var id int64
	err := q.QueryRow(`SELECT part_id FROM part_alias WHERE value_key=? AND footprint=?`, vk, fp).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// AddAlias records that a raw value + footprint means partID. An existing
// alias for the same pair is kept: the first answer wins until a merge moves it.
func AddAlias(q querier, rawValue, footprint string, partID int64) error {
	vk, fp := AliasKey(rawValue, footprint)
	_, err := q.Exec(`INSERT OR IGNORE INTO part_alias (value_key, footprint, part_id) VALUES (?,?,?)`, vk, fp, partID)
	return err
}

// backfillPartAliases gives every part already imported from a board an alias
// from the value + footprint its import left in attrs, so the first re-import
// after migration 010 finds them instead of duplicating them.
func backfillPartAliases(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id, attrs FROM part WHERE json_valid(attrs)
		AND json_extract(attrs, '$.footprint') IS NOT NULL ORDER BY id`)
	if err != nil {
		return err
	}
	type pa struct {
		id    int64
		v, fp string
	}
	var all []pa
	for rows.Next() {
		var id int64
		var attrs string
		if err := rows.Scan(&id, &attrs); err != nil {
			rows.Close()
			return err
		}
		var a struct {
			Value     string `json:"value"`
			Footprint string `json:"footprint"`
		}
		if json.Unmarshal([]byte(attrs), &a) == nil {
			all = append(all, pa{id, a.Value, a.Footprint})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range all {
		if err := AddAlias(tx, p.v, p.fp, p.id); err != nil {
			return err
		}
	}
	return nil
}
