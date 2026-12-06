package web

import (
	"testing"

	"example.com/cnf/mise/internal/store"
)

// TestSearchByValue: searching "100pf" finds a part written "0.1nF", in its
// name or in the value an import recorded, and a unit mismatch does not match.
func TestSearchByValue(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
		(1,'C 0.1nF 0805','electronic','{}'),
		(2,'cap (C_0603)','electronic','{"value":"100 pF","footprint":"C_0603"}'),
		(3,'100μF 50V (CP_Radial)','electronic','{}'),
		(4,'R 100Ω 0805','electronic','{}'),
		(5,'M3x20 Hex','fastener','{}'),
		(6,'SW Push CK KMR2','electronic','{"footprint":"SW_Push_1P1T_NO_CK_KMR2"}')`); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]int64{
		"100pf":     {1, 2},
		"0.1nF":     {1, 2},
		"100uF":     {3},
		"0.1mF":     {3},
		"50V":       {3},
		"100R":      {4},
		"M3x20":     {5}, // not a value: plain text search unchanged
		"0.1 nf":    {1, 2},
		"1p1t no":   {6}, // a space matches the footprint's "_"
		"1P1T_NO":   {6},
		"push  ck":  {6}, // and still a plain space in the name
		"m3x20 hex": {5},
	}
	for q, want := range cases {
		got, err := store.ListParts(db, q)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[int64]bool{}
		for _, p := range got {
			ids[p.ID] = true
		}
		if len(got) != len(want) {
			t.Errorf("search %q: got %d parts %v, want %v", q, len(got), ids, want)
			continue
		}
		for _, id := range want {
			if !ids[id] {
				t.Errorf("search %q: missing part %d (got %v)", q, id, ids)
			}
		}
	}
}
