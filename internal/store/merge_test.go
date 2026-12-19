package store

import (
	"database/sql"
	"testing"
)

// TestMergeParts: lines, options and aliases move to the kept part, lines on
// the same board combine (qty adds, refs join, step picks follow), empty
// fields fill in, and the dropped parts are gone.
func TestMergeParts(t *testing.T) {
	db, err := OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	must(`INSERT INTO part (id,name,kind,mpn) VALUES (1,'GND (TP)','electronic',''),(2,'+5V (TP)','electronic','5015'),(3,'other','electronic','')`)
	must(`INSERT INTO part (id,name,kind,notes,unit_price) VALUES (4,'SDA (TP)','electronic','gold',0.4)`)
	must(`INSERT INTO assembly (id,name) VALUES (1,'board'),(2,'other board')`)
	must(`INSERT INTO assembly_line (id,assembly_id,item_type,part_id,qty,notes) VALUES
		(10,1,'part',1,1,'TP4'),(11,1,'part',2,2,'TP5, TP6'),(12,2,'part',2,1,'TP1'),(13,1,'part',4,1,'TP1'),(14,1,'part',3,1,'R1')`)
	must(`INSERT INTO manual_step (id,assembly_id,item_type) VALUES (1,1,'note'),(2,1,'note')`)
	must(`INSERT INTO step_line (step_id,line_id,qty) VALUES (1,10,1),(1,11,2),(2,13,NULL)`)
	must(`INSERT INTO variant_slot (id,assembly_id,name) VALUES (1,2,'tp')`)
	must(`INSERT INTO variant_option (slot_id,label,target_type,part_id) VALUES (1,'x','part',4)`)
	must(`INSERT INTO part_alias (value_key,footprint,part_id) VALUES ('gnd','TP',1),('+5v','TP',2),('sda','TP',4)`)

	if err := MergeParts(db, 1, []int64{2, 4}, "TP Keystone 5015"); err != nil {
		t.Fatal(err)
	}
	p, _ := GetPart(db, 1)
	if p.Name != "TP Keystone 5015" || p.MPN != "5015" || p.Notes != "gold" || p.UnitPrice == nil {
		t.Errorf("kept part: %+v", p)
	}
	count := func(q string, args ...any) (n int) {
		db.QueryRow(q, args...).Scan(&n)
		return
	}
	if n := count(`SELECT COUNT(*) FROM part WHERE id IN (2,4)`); n != 0 {
		t.Errorf("%d dropped parts left", n)
	}
	var qty float64
	var notes string
	db.QueryRow(`SELECT qty, notes FROM assembly_line WHERE assembly_id=1 AND part_id=1`).Scan(&qty, &notes)
	if qty != 4 || notes != "TP4, TP5, TP6, TP1" {
		t.Errorf("combined line: qty %v notes %q", qty, notes)
	}
	if n := count(`SELECT COUNT(*) FROM assembly_line WHERE part_id=1`); n != 2 {
		t.Errorf("%d lines for the kept part, want 2 (one per board)", n)
	}
	if n := count(`SELECT COUNT(*) FROM assembly_line WHERE part_id=3`); n != 1 {
		t.Error("an unrelated line was touched")
	}
	var sq sql.NullFloat64
	db.QueryRow(`SELECT qty FROM step_line WHERE step_id=1 AND line_id=10`).Scan(&sq)
	if !sq.Valid || sq.Float64 != 3 {
		t.Errorf("step 1 pick: %v, want 3", sq)
	}
	db.QueryRow(`SELECT qty FROM step_line WHERE step_id=2 AND line_id=10`).Scan(&sq)
	if sq.Valid {
		t.Errorf("step 2 pick lost 'whole line': %v", sq)
	}
	if n := count(`SELECT COUNT(*) FROM variant_option WHERE part_id=1`); n != 1 {
		t.Error("variant option not moved")
	}
	if n := count(`SELECT COUNT(*) FROM part_alias WHERE part_id=1`); n != 3 {
		t.Errorf("%d aliases on the kept part, want 3", n)
	}

	// a name another part already has refuses the whole merge
	must(`INSERT INTO part (id,name,kind) VALUES (5,'taken','electronic'),(6,'six','electronic')`)
	if _, ok := MergeParts(db, 3, []int64{6}, "taken").(*NameTakenError); !ok {
		t.Error("merge onto a taken name was not refused")
	}
	if n := count(`SELECT COUNT(*) FROM part WHERE id=6`); n != 1 {
		t.Error("refused merge still deleted the dropped part")
	}
}
