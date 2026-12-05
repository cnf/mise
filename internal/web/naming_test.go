package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"example.com/cnf/mise/internal/ibom"
	"example.com/cnf/mise/internal/store"
)

// TestNamingPreviewRenamesNothing: the preview proposes names for imported
// parts, flags parts that would share a name, saves an edited template, and
// leaves every part's name as it was.
func TestNamingPreviewRenamesNothing(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := ibom.ImportIBOM(db, fixtureBoard(t), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO part (name,kind) VALUES ('M3x20 Hex','fastener')`); err != nil {
		t.Fatal(err)
	}
	names := func() string {
		ps, _ := store.ListParts(db, "")
		var b strings.Builder
		for _, p := range ps {
			b.WriteString(p.Name + "\n")
		}
		return b.String()
	}
	before := names()

	srv, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	get := func() string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/parts/naming", nil))
		if rec.Code != 200 {
			t.Fatalf("GET /parts/naming: %d", rec.Code)
		}
		return rec.Body.String()
	}
	page := get()
	if !strings.Contains(page, "Not covered yet") || !strings.Contains(page, "M3x20 Hex") {
		t.Error("hand-made non-electronic part not listed as uncovered")
	}

	// a template without {package} makes same-value parts collide
	form := url.Values{"template": {"{prefix} {value}"}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/parts/naming", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST template: %d", rec.Code)
	}
	if got, _ := store.NameTemplate(db, "electronic", ""); got != "{prefix} {value}" {
		t.Errorf("saved template = %q", got)
	}
	if !strings.Contains(get(), `value="{prefix} {value}"`) {
		t.Error("preview does not show the saved template")
	}

	// blank restores the default
	form = url.Values{"template": {"  "}}
	req = httptest.NewRequest("POST", "/parts/naming", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got, _ := store.NameTemplate(db, "electronic", "DEF"); got != "DEF" {
		t.Errorf("blank template left %q, want the default", got)
	}

	if after := names(); after != before {
		t.Error("the preview renamed parts")
	}
}

// TestNamingRowsFlagDuplicates: test points with different board labels get
// the same proposed name, and each is marked as clashing with the others.
func TestNamingRowsFlagDuplicates(t *testing.T) {
	fp := "TestPoint_Keystone_Miniature_5015_SurfaceMount"
	parts := []store.Part{
		{ID: 1, Name: "GND (" + fp + ")", Kind: "electronic", Attrs: `{"refs":["TP4"],"value":"GND","footprint":"` + fp + `"}`},
		{ID: 2, Name: "+5V (" + fp + ")", Kind: "electronic", Attrs: `{"refs":["TP5"],"value":"+5V","footprint":"` + fp + `"}`},
		{ID: 3, Name: "1k", Kind: "electronic", Attrs: `{"refs":["R5"],"value":"1k","footprint":"R_0805_2012Metric"}`},
		{ID: 4, Name: "JST XH 3pin", Kind: "electronic", Attrs: `{}`},
	}
	rows, unc := namingRows(parts, "{prefix} {mpn} {value} {rating} {package}")
	if len(rows) != 3 || len(unc) != 1 {
		t.Fatalf("got %d rows, %d uncovered; want 3, 1", len(rows), len(unc))
	}
	for _, r := range rows {
		want := 0
		if r.Part.ID != 3 {
			want = 1
		}
		if r.Clash != want {
			t.Errorf("%s → %s: clash %d, want %d", r.Part.Name, r.Proposed, r.Clash, want)
		}
	}
}
