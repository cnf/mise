package store

import (
	"database/sql"
	"fmt"
)

// A draft is an assembly an agent built for the user to review. It is an
// ordinary assembly with draft=1; parts the agent created for it carry
// draft_assembly_id, so a discard removes them along with it and an accept
// keeps them as ordinary parts.
//
// Drafts reference each other: an agent building a unit makes a draft per
// sub-assembly and adds them as lines of the unit draft (clone_assembly's
// children, or add_subassembly). Accepting or discarding must then move the
// whole tree, or the database keeps a real assembly pointing at a draft (or a
// draft that a real assembly still uses, which cannot be deleted).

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

// DraftTree returns asmID and every draft below it, deepest last. A draft that
// is only partly below another (an agent shared one draft in two parents) is
// returned once.
func DraftTree(db *sql.DB, asmID int64) ([]int64, error) {
	seen := map[int64]bool{}
	var out []int64
	var walk func(id int64, depth int) error
	walk = func(id int64, depth int) error {
		if seen[id] || depth > 64 {
			return nil
		}
		a, err := GetAssembly(db, id)
		if err != nil {
			return err
		}
		if a == nil {
			return fmt.Errorf("no assembly %d", id)
		}
		seen[id] = true
		// children first, so a delete can go deepest-last
		rows, err := db.Query(`SELECT DISTINCT child_assembly_id FROM assembly_line
			WHERE assembly_id=? AND item_type='assembly' AND child_assembly_id IS NOT NULL`, id)
		if err != nil {
			return err
		}
		var kids []int64
		for rows.Next() {
			var c int64
			if err := rows.Scan(&c); err != nil {
				rows.Close()
				return err
			}
			kids = append(kids, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range kids {
			if !seen[c] {
				if err := walk(c, depth+1); err != nil {
					return err
				}
			}
		}
		out = append(out, id)
		return nil
	}
	if err := walk(asmID, 0); err != nil {
		return nil, err
	}
	// reverse: the root first, which is the order the page lists them in
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// assemblyInTx reads an assembly inside a transaction. Like clone.go, a read
// through the pool inside an open transaction may land on another connection
// (a different database on :memory:).
func assemblyInTx(tx *sql.Tx, id int64) (*Assembly, error) {
	var a Assembly
	err := tx.QueryRow(`SELECT id,name,description,project_id,draft FROM assembly WHERE id=?`, id).
		Scan(&a.ID, &a.Name, &a.Description, &a.ProjectID, &a.Draft)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// DraftPartLine is an agent-created part that no line uses, with the assembly
// that created it. Such a part was added and then replaced or removed; accepting
// the drafts would quietly make it a library part.
type DraftPartLine struct {
	ID         int64
	Name       string
	Kind       string
	AssemblyID int64 // the draft that created it
}

// OrphanDraftParts lists the parts created by the given drafts that nothing
// uses: no assembly line, no variant option. They are what a suggested delete
// is for.
func OrphanDraftParts(db *sql.DB, asmIDs []int64) ([]DraftPartLine, error) {
	var out []DraftPartLine
	for _, asmID := range asmIDs {
		rows, err := db.Query(`SELECT p.id,p.name,p.kind FROM part p
			WHERE p.draft_assembly_id=?
			  AND NOT EXISTS (SELECT 1 FROM assembly_line l WHERE l.part_id=p.id)
			  AND NOT EXISTS (SELECT 1 FROM variant_option o WHERE o.part_id=p.id)
			ORDER BY p.id`, asmID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p DraftPartLine
			if err := rows.Scan(&p.ID, &p.Name, &p.Kind); err != nil {
				rows.Close()
				return nil, err
			}
			p.AssemblyID = asmID
			out = append(out, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AcceptDraft makes a draft, and every draft below it, an ordinary assembly.
// Its new parts stay: unused ones too, because the user saw them listed and
// accepted; DeleteDraftPart is how they go.
//
// A child the user (or an earlier accept) already made real is skipped, not an
// error: its lines are the parent's business now, and refusing would leave the
// parent un-acceptable for a reason the user cannot fix from the page.
func AcceptDraft(db *sql.DB, asmID int64) ([]int64, error) {
	root, err := GetAssembly(db, asmID)
	if err != nil {
		return nil, err
	}
	if root == nil || !root.Draft {
		return nil, fmt.Errorf("assembly %d is not a draft", asmID)
	}
	tree, err := DraftTree(db, asmID)
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var accepted []int64
	for _, id := range tree {
		a, err := assemblyInTx(tx, id)
		if err != nil {
			return nil, err
		}
		if a == nil || !a.Draft {
			continue
		}
		if _, err := tx.Exec(`UPDATE assembly SET draft=0, updated_at=datetime('now') WHERE id=?`, id); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE part SET draft_assembly_id=NULL WHERE draft_assembly_id=?`, id); err != nil {
			return nil, err
		}
		accepted = append(accepted, id)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return accepted, nil
}

// DiscardDraft deletes a draft, every draft below it, and the parts created for
// them that nothing uses. Parts a real assembly already uses are kept as
// ordinary parts, so a discard never breaks an accepted assembly.
func DiscardDraft(db *sql.DB, asmID int64) ([]int64, error) {
	a, err := GetAssembly(db, asmID)
	if err != nil {
		return nil, err
	}
	if a == nil || !a.Draft {
		return nil, fmt.Errorf("assembly %d is not a draft", asmID)
	}
	tree, err := DraftTree(db, asmID)
	if err != nil {
		return nil, err
	}
	var parts []int64
	for _, id := range tree {
		ids, err := DraftPartIDs(db, id)
		if err != nil {
			return nil, err
		}
		parts = append(parts, ids...)
	}
	// root first: deleting a parent takes its lines with it, so the child is no
	// longer referenced by the time it is deleted. A child that is no longer a
	// draft stays: it is a real assembly the user accepted, and only the
	// parent's line to it went.
	for _, id := range tree {
		ch, err := GetAssembly(db, id)
		if err != nil {
			return nil, err
		}
		if ch == nil || !ch.Draft {
			continue
		}
		if err := DeleteAssembly(db, id); err != nil {
			return nil, err
		}
	}
	for _, id := range parts {
		// still used elsewhere (the user added it to another assembly):
		// DeletePart refuses, which keeps it as an ordinary part
		_ = DeletePart(db, id)
	}
	return tree, nil
}

// DeleteDraftPart removes a part the agent created for a draft. It is the
// explicit cleanup a discard-time hint is not: the part must still belong to a
// draft, and must not be used by any line or option, so it can only ever delete
// something the agent added and then abandoned.
func DeleteDraftPart(db *sql.DB, partID int64) error {
	var draftAsm sql.NullInt64
	var name string
	if err := db.QueryRow(`SELECT name,draft_assembly_id FROM part WHERE id=?`, partID).Scan(&name, &draftAsm); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no part %d", partID)
		}
		return err
	}
	if !draftAsm.Valid {
		return fmt.Errorf("part %d (%s) is a library part, not one made for a draft", partID, name)
	}
	if err := DeletePart(db, partID); err != nil {
		return fmt.Errorf("part %d (%s): %w", partID, name, err)
	}
	return nil
}
