package store

import (
	"database/sql"
	"fmt"
)

// The helpers called inside a transaction here take *sql.DB (they are the
// public read helpers), so they may run on a different pooled connection than
// the transaction itself. On a file database that is invisible; on :memory: the
// other connection is a different, empty database. So the clone reads its
// source through the transaction (txQuery) instead.

// txLines returns the source assembly's lines inside tx.
func txLines(tx *sql.Tx, assemblyID int64) ([]Line, error) {
	rows, err := tx.Query(`SELECT id,assembly_id,sort,item_type,part_id,child_assembly_id,slot_id,qty,dnp,notes
		FROM assembly_line WHERE assembly_id=? ORDER BY sort, id`, assemblyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Line
	for rows.Next() {
		var l Line
		if err := rows.Scan(&l.ID, &l.AssemblyID, &l.Sort, &l.ItemType, &l.PartID, &l.ChildAssemblyID,
			&l.SlotID, &l.Qty, &l.DNP, &l.Notes); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// txSlots returns the source assembly's variant slots inside tx.
func txSlots(tx *sql.Tx, assemblyID int64) ([]VariantSlot, error) {
	rows, err := tx.Query(`SELECT id,assembly_id,name,notes,sort FROM variant_slot WHERE assembly_id=? ORDER BY sort, id`, assemblyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VariantSlot
	for rows.Next() {
		var s VariantSlot
		if err := rows.Scan(&s.ID, &s.AssemblyID, &s.Name, &s.Notes, &s.Sort); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// txOptions returns a slot's options inside tx.
func txOptions(tx *sql.Tx, slotID int64) ([]Option, error) {
	rows, err := tx.Query(`SELECT id,slot_id,label,target_type,part_id,child_assembly_id,qty,notes,is_default,sort
		FROM variant_option WHERE slot_id=? ORDER BY sort, id`, slotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Option
	for rows.Next() {
		var o Option
		if err := rows.Scan(&o.ID, &o.SlotID, &o.Label, &o.TargetType, &o.PartID, &o.ChildAssemblyID,
			&o.Qty, &o.Notes, &o.IsDefault, &o.Sort); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// txSteps returns the source assembly's steps (metadata only) inside tx.
func txSteps(tx *sql.Tx, assemblyID int64) ([]Step, error) {
	rows, err := tx.Query(`SELECT id,assembly_id,sort,item_type,title,body,child_assembly_id,slot_id
		FROM manual_step WHERE assembly_id=? ORDER BY sort, id`, assemblyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		var st Step
		if err := rows.Scan(&st.ID, &st.AssemblyID, &st.Sort, &st.ItemType, &st.Title, &st.Body,
			&st.ChildAssemblyID, &st.SlotID); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// txStepNeeds returns a step's needed lines (id and step quantity) inside tx.
func txStepNeeds(tx *sql.Tx, stepID int64) (map[int64]float64, error) {
	rows, err := tx.Query(`SELECT sl.line_id, COALESCE(sl.qty, l.qty)
		FROM step_line sl JOIN assembly_line l ON l.id = sl.line_id WHERE sl.step_id=?`, stepID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]float64{}
	for rows.Next() {
		var id int64
		var qty float64
		if err := rows.Scan(&id, &qty); err != nil {
			return nil, err
		}
		out[id] = qty
	}
	return out, rows.Err()
}

// CloneAssembly copies an assembly into a new draft: its lines, its variant
// slots with their options, and its manual (steps with their "you will need"
// lists and images). It exists because the user's usual input is a prototype
// that already works and is already in mise, but only 90% right — the agent
// starts from that copy and changes the delta, instead of rebuilding the BOM
// from a photo and duplicating parts that already exist.
//
// Lines reference the same parts and child assemblies (no part is copied);
// slots and their options are copied because they belong to the assembly.
// Steps that reference a slot are re-pointed at the copy's slot, so the copy
// is independent: deleting the original's slot later does not break it.
//
// The copy is a draft, so the agent may write to it and the user reviews it.
func CloneAssembly(db *sql.DB, srcID int64, name string) (int64, error) {
	src, err := GetAssembly(db, srcID)
	if err != nil {
		return 0, err
	}
	if src == nil {
		return 0, fmt.Errorf("no assembly %d", srcID)
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`INSERT INTO assembly (name,description,project_id,draft) VALUES (?,?,?,1)`,
		name, src.Description, src.ProjectID)
	if err != nil {
		return 0, err
	}
	dstID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	// slots first: a line or step may point at one
	slots, err := txSlots(tx, srcID)
	if err != nil {
		return 0, err
	}
	slotMap := map[int64]int64{}
	for _, s := range slots {
		sr, err := tx.Exec(`INSERT INTO variant_slot (assembly_id,name,notes,sort) VALUES (?,?,?,?)`,
			dstID, s.Name, s.Notes, s.Sort)
		if err != nil {
			return 0, err
		}
		newID, err := sr.LastInsertId()
		if err != nil {
			return 0, err
		}
		slotMap[s.ID] = newID
		opts, err := txOptions(tx, s.ID)
		if err != nil {
			return 0, err
		}
		for _, o := range opts {
			isDefault := 0
			if o.IsDefault {
				isDefault = 1
			}
			if _, err := tx.Exec(`INSERT INTO variant_option
				(slot_id,label,target_type,part_id,child_assembly_id,qty,notes,is_default,sort)
				VALUES (?,?,?,?,?,?,?,?,?)`,
				newID, o.Label, o.TargetType, o.PartID, o.ChildAssemblyID, o.Qty, o.Notes, isDefault, o.Sort); err != nil {
				return 0, err
			}
		}
	}

	lines, err := txLines(tx, srcID)
	if err != nil {
		return 0, err
	}
	lineMap := map[int64]int64{}
	for _, l := range lines {
		var slot *int64
		if l.SlotID != nil {
			if id, ok := slotMap[*l.SlotID]; ok {
				slot = &id
			}
		}
		lr, err := tx.Exec(`INSERT INTO assembly_line
			(assembly_id,sort,item_type,part_id,child_assembly_id,slot_id,qty,dnp,notes)
			VALUES (?,?,?,?,?,?,?,?,?)`,
			dstID, l.Sort, l.ItemType, l.PartID, l.ChildAssemblyID, slot, l.Qty, l.DNP, l.Notes)
		if err != nil {
			return 0, err
		}
		newID, err := lr.LastInsertId()
		if err != nil {
			return 0, err
		}
		lineMap[l.ID] = newID
	}

	steps, err := txSteps(tx, srcID)
	if err != nil {
		return 0, err
	}
	for _, st := range steps {
		var slot *int64
		if st.SlotID != nil {
			if id, ok := slotMap[*st.SlotID]; ok {
				slot = &id
			}
		}
		sr, err := tx.Exec(`INSERT INTO manual_step
			(assembly_id,sort,item_type,title,body,child_assembly_id,slot_id)
			VALUES (?,?,?,?,?,?,?)`,
			dstID, st.Sort, st.ItemType, st.Title, st.Body, st.ChildAssemblyID, slot)
		if err != nil {
			return 0, err
		}
		newStep, err := sr.LastInsertId()
		if err != nil {
			return 0, err
		}
		// needs: the step's lines map to the copy's lines, keeping the step's
		// own quantity (not the line's total)
		needs, err := txStepNeeds(tx, st.ID)
		if err != nil {
			return 0, err
		}
		for oldLine, qty := range needs {
			lid, ok := lineMap[oldLine]
			if !ok {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO step_line (step_id,line_id,qty) VALUES (?,?,?)
				ON CONFLICT(step_id,line_id) DO UPDATE SET qty=excluded.qty`, newStep, lid, qty); err != nil {
				return 0, err
			}
		}
		// images: same bytes, same caption, same rotation
		if _, err := tx.Exec(`INSERT INTO step_image (step_id,sort,filename,mime,caption,size,rotation,bytes)
			SELECT ?,sort,filename,mime,caption,size,rotation,bytes FROM step_image WHERE step_id=?`,
			newStep, st.ID); err != nil {
			return 0, err
		}
		// a document step's file is content (an iBOM, a model), so it comes too
		if _, err := tx.Exec(`INSERT INTO document (step_id,filename,mime,size,bytes)
			SELECT ?,filename,mime,size,bytes FROM document WHERE step_id=?`,
			newStep, st.ID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return dstID, nil
}
