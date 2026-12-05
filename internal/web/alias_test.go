package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/cnf/mise/internal/ibom"
	"example.com/cnf/mise/internal/store"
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
