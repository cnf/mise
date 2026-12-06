package store

import (
	"database/sql"
	"fmt"
)

// A draft is an assembly an agent built for the user to review. It is an
// ordinary assembly with draft=1; parts the agent created for it carry
// draft_assembly_id, so a discard removes them along with it and an accept
// keeps them as ordinary parts.

// AddDraftPart creates a part that belongs to draft assembly asmID until the
// draft is accepted.
func AddDraftPart(db *sql.DB, asmID int64, p *Part) (int64, error) {
	id, err := UpsertPart(db, p)
	if err != nil {
		return 0, err
	}
	if _, err := db.Exec(`UPDATE part SET draft_assembly_id=? WHERE id=?`, asmID, id); err != nil {
		return 0, err
	}
	return id, nil
}

// DraftPartIDs lists the parts created for draft asmID.
func DraftPartIDs(db *sql.DB, asmID int64) ([]int64, error) {
	rows, err := db.Query(`SELECT id FROM part WHERE draft_assembly_id=? ORDER BY id`, asmID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AcceptDraft makes a draft an ordinary assembly; its new parts stay.
func AcceptDraft(db *sql.DB, asmID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE assembly SET draft=0, updated_at=datetime('now') WHERE id=?`, asmID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE part SET draft_assembly_id=NULL WHERE draft_assembly_id=?`, asmID); err != nil {
		return err
	}
	return tx.Commit()
}

// DiscardDraft deletes a draft assembly (its lines, slots and steps go with
// it) and the parts created for it that nothing else uses. A draft another
// assembly or a build already uses is refused, like any assembly delete.
func DiscardDraft(db *sql.DB, asmID int64) error {
	a, err := GetAssembly(db, asmID)
	if err != nil {
		return err
	}
	if a == nil || !a.Draft {
		return fmt.Errorf("assembly %d is not a draft", asmID)
	}
	parts, err := DraftPartIDs(db, asmID)
	if err != nil {
		return err
	}
	if err := DeleteAssembly(db, asmID); err != nil {
		return err
	}
	for _, id := range parts {
		// still used elsewhere (the user added it to another assembly):
		// keep it as an ordinary part
		_ = DeletePart(db, id)
	}
	return nil
}
