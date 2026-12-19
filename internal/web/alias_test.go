package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cnf/mise/internal/ibom"
	"github.com/cnf/mise/internal/store"
)

// fixtureBoard wraps the committed pcbdata blob into the minimal file shape
// the importer reads.
func fixtureBoard(t *testing.T) []byte {
	t.Helper()
	b64, err := os.ReadFile("testdata/pcbdata.b64")
	if err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	return []byte("pcbdata = JSON.parse(LZString.decompressFromBase64(\"" +
		strings.TrimSpace(string(b64)) + "\"));")
}

// TestReimportFindsRenamedParts is the reason aliases exist: the importer used
// to find a part by its generated name, so renaming one made the next import
// create a duplicate under the old name. Now it finds it by value + footprint.
func TestReimportFindsRenamedParts(t *testing.T) {
	raw := fixtureBoard(t)
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	asmID, _, err := ibom.ImportIBOM(db, raw, "")
	if err != nil {
		t.Fatal(err)
	}
	var before int
	db.QueryRow(`SELECT COUNT(*) FROM part`).Scan(&before)

	// rename every imported part
	if _, err := db.Exec(`UPDATE part SET name = 'renamed ' || id`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ibom.ImportIBOM(db, raw, ""); err != nil {
		t.Fatal(err)
	}
	var after, stale int
	db.QueryRow(`SELECT COUNT(*) FROM part`).Scan(&after)
	db.QueryRow(`SELECT COUNT(*) FROM part WHERE name NOT LIKE 'renamed %'`).Scan(&stale)
	if after != before || stale != 0 {
		t.Errorf("re-import after rename: %d parts (was %d), %d recreated under the old name", after, before, stale)
	}
	var lines int
	db.QueryRow(`SELECT COUNT(*) FROM assembly_line l JOIN part p ON p.id=l.part_id
		WHERE l.assembly_id=? AND p.name LIKE 'renamed %'`, asmID).Scan(&lines)
	if lines == 0 {
		t.Error("re-imported lines do not point at the renamed parts")
	}
}

// TestAliasFoldsValueSpellings: a second board writing the same resistor as
// "1kΩ" instead of "1k" lands on the existing part, but a different footprint
// or value does not.
func TestAliasFoldsValueSpellings(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Exec(`INSERT INTO part (name,kind) VALUES ('R 1k 0805','electronic')`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	fp := "R_0805_2012Metric"
	if err := store.AddAlias(db, "1k", fp, id); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1k", "1kΩ", "1K", "1000", "1 kOhm"} {
		got, err := store.FindPartByAlias(db, v, fp)
		if err != nil || got != id {
			t.Errorf("FindPartByAlias(%q) = %d, %v; want %d", v, got, err, id)
		}
	}
	for _, c := range [][2]string{{"10k", fp}, {"1k", "R_0603_1608Metric"}} {
		if got, _ := store.FindPartByAlias(db, c[0], c[1]); got != 0 {
			t.Errorf("FindPartByAlias(%q, %q) = %d, want no match", c[0], c[1], got)
		}
	}
}

// TestAliasMigrationBackfills: parts imported before 010 have no alias, only
// attrs. The migration must derive one, or the first re-import after upgrade
// duplicates every renamed part.
func TestAliasMigrationBackfills(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	db, err := store.OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM migrations WHERE name='010_part_alias'; DROP TABLE part_alias;`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
		(1,'renamed resistor','electronic','{"footprint":"R_0805_2012Metric","refs":["R1"],"value":"2.7kΩ"}'),
		(2,'M3x20','fastener','{}')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	got, err := store.FindPartByAlias(db, "2.7k", "R_0805_2012Metric")
	if err != nil || got != 1 {
		t.Errorf("backfilled alias: got part %d, %v; want 1", got, err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM part_alias`).Scan(&n)
	if n != 1 {
		t.Errorf("%d aliases after backfill, want 1 (parts without import data get none)", n)
	}
}

// TestReimportKeepsStepPicks: re-importing a board updates its lines in place,
// so a manual step that uses them still does. It used to delete and re-insert
// every line, and step_line cascades, so each re-import emptied the steps.
func TestReimportKeepsStepPicks(t *testing.T) {
	raw := fixtureBoard(t)
	db, err := store.OpenDB(":memory:")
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
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := db.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	first, err := ibom.Import(db, raw, "")
	if err != nil {
		t.Fatal(err)
	}
	asm := first.AssemblyID
	lines := count(`SELECT COUNT(*) FROM assembly_line WHERE assembly_id=?`, asm)
	if first.Added != lines || first.Kept != 0 || first.Removed != 0 {
		t.Fatalf("first import: %+v for %d lines", first, lines)
	}

	// a step using every line, a line that is no longer on the board, a line
	// whose part changed (same designators, new value), and a hand-added
	// sub-assembly line
	must(`INSERT INTO manual_step (id,assembly_id,item_type) VALUES (1,?,'note')`, asm)
	must(`INSERT INTO step_line (step_id,line_id,qty) SELECT 1,id,qty FROM assembly_line WHERE assembly_id=?`, asm)
	must(`INSERT INTO part (id,name,kind) VALUES (900,'gone','electronic'),(901,'old value','electronic')`)
	must(`INSERT INTO assembly_line (id,assembly_id,item_type,part_id,qty,notes) VALUES (9000,?,'part',900,1,'X99')`, asm)
	must(`INSERT INTO step_line (step_id,line_id,qty) VALUES (1,9000,1)`)
	var changedLine, boardPart int64
	if err := db.QueryRow(`SELECT id, part_id FROM assembly_line WHERE assembly_id=? AND id<>9000 ORDER BY id LIMIT 1`, asm).Scan(&changedLine, &boardPart); err != nil {
		t.Fatal(err)
	}
	must(`UPDATE assembly_line SET part_id=901 WHERE id=?`, changedLine)
	must(`INSERT INTO assembly (id,name) VALUES (500,'cable')`)
	must(`INSERT INTO assembly_line (assembly_id,item_type,child_assembly_id,qty) VALUES (?,'assembly',500,1)`, asm)
	picks := count(`SELECT COUNT(*) FROM step_line WHERE step_id=1`)

	again, err := ibom.Import(db, raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.AssemblyID != asm || again.Kept != lines || again.Added != 0 || again.Removed != 1 {
		t.Errorf("re-import: %+v, want %d kept, 0 added, 1 removed", again, lines)
	}
	if got := count(`SELECT COUNT(*) FROM step_line WHERE step_id=1`); got != picks-1 {
		t.Errorf("step picks after re-import: %d, want %d (only the removed line's)", got, picks-1)
	}
	if got := count(`SELECT part_id FROM assembly_line WHERE id=?`, changedLine); int64(got) != boardPart {
		t.Errorf("line on the same designators kept part %d, want the board's %d", got, boardPart)
	}
	if got := count(`SELECT COUNT(*) FROM assembly_line WHERE assembly_id=? AND item_type='assembly'`, asm); got != 1 {
		t.Errorf("hand-added sub-assembly line: %d left, want 1", got)
	}
}
