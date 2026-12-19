package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cnf/mise/internal/ibom"
	"github.com/cnf/mise/internal/store"
)

func post(t *testing.T, h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(rec, req)
	return rec
}

func get(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d", path, rec.Code)
	}
	return rec.Body.String()
}

// TestNamingReview walks the review list: viewing renames nothing; accept
// takes the proposal, an edited accept takes the edit, reject keeps the name
// and is not asked again; parts that would share a name are held out as
// duplicates rather than offered as renames.
func TestNamingReview(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fp := "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder"
	tp := "TestPoint_Keystone_Miniature_5015_SurfaceMount"
	if _, err := db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
		(1,'2.7kΩ (` + fp + `)','electronic','{"refs":["R15"],"value":"2.7kΩ","footprint":"` + fp + `"}'),
		(2,'1k (` + fp + `)','electronic','{"refs":["R5"],"value":"1k","footprint":"` + fp + `"}'),
		(3,'33Ω (` + fp + `)','electronic','{"refs":["R2"],"value":"33Ω","footprint":"` + fp + `"}'),
		(4,'GND (` + tp + `)','electronic','{"refs":["TP4"],"value":"GND","footprint":"` + tp + `"}'),
		(5,'+5V (` + tp + `)','electronic','{"refs":["TP5"],"value":"+5V","footprint":"` + tp + `"}'),
		(6,'M3x20 Hex','fastener','{}')`); err != nil {
		t.Fatal(err)
	}
	name := func(id int) string {
		var n string
		db.QueryRow(`SELECT name FROM part WHERE id=?`, id).Scan(&n)
		return n
	}
	srv, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	page := get(t, h, "/parts/naming")
	if name(1) != "2.7kΩ ("+fp+")" {
		t.Fatal("viewing the review renamed a part")
	}
	for _, want := range []string{`name="name_1"`, `name="name_2"`, `name="name_3"`, "likely duplicates", `href="/parts/naming?kind=fastener"`} {
		if !strings.Contains(page, want) {
			t.Errorf("review page missing %q", want)
		}
	}
	if strings.Contains(page, `name="name_4"`) {
		t.Error("a part whose proposal collides is offered as a plain rename")
	}

	rec := post(t, h, "/parts/naming", url.Values{
		"_action": {"apply"},
		"ans_1":   {"accept"}, "name_1": {"R 2.7kΩ 0805"},
		"name_2": {"R 1k 0805 (pull-up)"}, // edited, no answer: accepted as typed
		"ans_3":  {"keep"}, "name_3": {"R 33Ω 0805"},
	})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "answered=3") {
		t.Fatalf("apply: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := name(1); got != "R 2.7kΩ 0805" {
		t.Errorf("accepted: %q", got)
	}
	if got := name(2); got != "R 1k 0805 (pull-up)" {
		t.Errorf("edited accept: %q", got)
	}
	if got := name(3); got != "33Ω ("+fp+")" {
		t.Errorf("kept part was renamed to %q", got)
	}
	if got := name(4); got != "GND ("+tp+")" {
		t.Errorf("duplicate renamed to %q", got)
	}

	page = get(t, h, "/parts/naming")
	for _, gone := range []string{`name="name_1"`, `name="name_2"`, `name="name_3"`} {
		if strings.Contains(page, gone) {
			t.Errorf("answered row %s asked again", gone)
		}
	}
	if !strings.Contains(page, "Nothing to review") {
		t.Error("review list not empty after answering every row")
	}

	// a template change is a new point of view: the kept part and the edited
	// part are both asked again, and "keep as is" still works on them
	post(t, h, "/parts/naming", url.Values{"_action": {"template"}, "template": {"{value} {package}"}})
	page = get(t, h, "/parts/naming")
	for _, want := range []string{`name="name_2"`, `name="name_3"`} {
		if !strings.Contains(page, want) {
			t.Errorf("after a template change %s was not offered again", want)
		}
	}
	post(t, h, "/parts/naming", url.Values{"_action": {"keep_rest"}})
	if got := name(2); got != "R 1k 0805 (pull-up)" {
		t.Errorf("keep as is after a template change lost the edit: %q", got)
	}
}

// TestNamingTheRest: marked rows keep their own answer; "accept the rest" /
// "keep the rest" answers only the unmarked ones, and "apply marked only"
// leaves them in the list.
func TestNamingTheRest(t *testing.T) {
	fp := "C_0805_2012Metric"
	setup := func() (*sql.DB, http.Handler) {
		db, err := store.OpenDB(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
			(1,'a','electronic','{"refs":["C1"],"value":"100 nF","footprint":"` + fp + `"}'),
			(2,'b','electronic','{"refs":["C2"],"value":"1µF","footprint":"` + fp + `"}'),
			(3,'c','electronic','{"refs":["C3"],"value":"10µF","footprint":"` + fp + `"}')`)
		srv, _ := New(db)
		return db, srv.Handler()
	}
	names := func(db *sql.DB) [3]string {
		var out [3]string
		for i := range out {
			db.QueryRow(`SELECT name FROM part WHERE id=?`, i+1).Scan(&out[i])
		}
		return out
	}
	marked := url.Values{"ans_1": {"keep"}, "name_2": {"C 1µF 0805 X7R"}}
	cases := map[string][3]string{
		"accept_rest": {"a", "C 1µF 0805 X7R", "C 10µF 0805"},
		"keep_rest":   {"a", "C 1µF 0805 X7R", "c"},
		"apply":       {"a", "C 1µF 0805 X7R", "c"},
	}
	for action, want := range cases {
		db, h := setup()
		form := url.Values{"_action": {action}}
		for k, v := range marked {
			form[k] = v
		}
		post(t, h, "/parts/naming", form)
		if got := names(db); got != want {
			t.Errorf("%s: %q, want %q", action, got, want)
		}
		stillAsked := strings.Contains(get(t, h, "/parts/naming"), `name="name_3"`)
		if stillAsked != (action == "apply") {
			t.Errorf("%s: unmarked row still in the list = %v", action, stillAsked)
		}
	}
}

// TestNamingRenameToTakenName: a rename onto a name another part holds is
// refused as a whole, not half-applied.
func TestNamingRenameToTakenName(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fp := "C_0805_2012Metric"
	db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
		(1,'a','electronic','{"refs":["C1"],"value":"100 nF","footprint":"` + fp + `"}'),
		(2,'b','electronic','{"refs":["C2"],"value":"1µF","footprint":"` + fp + `"}'),
		(3,'Taken','fastener','{}')`)
	srv, _ := New(db)
	rec := post(t, srv.Handler(), "/parts/naming", url.Values{
		"_action": {"apply"}, "ans_1": {"accept"}, "name_1": {"C ok"}, "ans_2": {"accept"}, "name_2": {"Taken"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("rename onto a taken name: %d, want 409", rec.Code)
	}
	var a string
	db.QueryRow(`SELECT name FROM part WHERE id=1`).Scan(&a)
	if a != "a" {
		t.Errorf("first rename applied (%q) although the batch failed", a)
	}
}

// TestImportLandsOnNamingReview: importing a board goes to the review for that
// board's parts, carrying the import count.
func TestImportLandsOnNamingReview(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	asmID, _, err := ibom.ImportIBOM(db, fixtureBoard(t), "")
	if err != nil {
		t.Fatal(err)
	}
	// a part not on the board must not appear in the board's review
	db.Exec(`INSERT INTO part (name,kind,attrs) VALUES ('elsewhere','electronic','{"refs":["R99"],"value":"4k7","footprint":"R_0603_1608Metric"}')`)
	srv, _ := New(db)
	page := get(t, srv.Handler(), "/parts/naming?assembly="+strconv.FormatInt(asmID, 10)+"&imported=12")
	if !strings.Contains(page, "imported 12 components") {
		t.Error("import count not shown")
	}
	if strings.Contains(page, "elsewhere") {
		t.Error("review for one board lists a part from elsewhere")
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
	rows := namingRows(parts, "{prefix} {mpn} {value} {rating} {package}", nil)
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4", len(rows))
	}
	for _, r := range rows {
		if r.Part.ID == 4 {
			if !r.Empty || r.Pending() {
				t.Errorf("a part with no board data and no values should wait, got %+v", r)
			}
			continue
		}
		want := 0
		if r.Part.ID != 3 {
			want = 1
		}
		if r.Clash != want {
			t.Errorf("%s → %s: clash %d, want %d", r.Part.Name, r.Proposed, r.Clash, want)
		}
	}
}

func TestNamingRowWordDiff(t *testing.T) {
	marks := func(ws []diffWord, gone bool) (out []string) {
		for _, w := range ws {
			if (gone && w.Gone) || (!gone && w.New) {
				out = append(out, w.Text)
			}
		}
		return out
	}
	for _, c := range []struct {
		name, fp, desc, prop string
		nowName, nowFP       string
		showDesc             bool
		gone, isNew          []string
	}{
		{"2.7kΩ (R_0805_2012Metric_Pad1.20x1.40mm_HandSolder)", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder",
			"R 2.7kΩ 0805", "2.7kΩ", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", false, nil, nil},
		{"Servo (PinHeader_1x03_P2.54mm_Vertical_SMD_Pin1Left)", "PinHeader_1x03_P2.54mm_Vertical_SMD_Pin1Left", "",
			"J PinHeader 1x03", "Servo", "PinHeader_1x03_P2.54mm_Vertical_SMD_Pin1Left", false, []string{"Servo"}, []string{"J"}},
		{"CUI_UJ20-C-V-C-3-SMT-TR (CUI_UJ20-C-V-C-3-SMT-TR)", "CUI_UJ20-C-V-C-3-SMT-TR", "CUI_UJ20-C-V-C-3-SMT-TR",
			"J CUI UJ20-C-V-C-3 USB-C", "CUI_UJ20-C-V-C-3-SMT-TR", "", false, nil, []string{"J", "USB-C"}},
		{"ESP32-S3-WROOM-1 (ESP32-S3-WROOM-1)", "ESP32-S3-WROOM-1", "ESP32 Bluetooth module",
			"U ESP32-S3-WROOM-1U-N16R8", "ESP32-S3-WROOM-1", "", true, nil, []string{"U", "ESP32-S3-WROOM-1U-N16R8"}},
		{"JST XH 3pin", "", "", "J JST XH 3pin", "JST XH 3pin", "", false, nil, []string{"J"}},
	} {
		r := namingRow{Part: store.Part{Name: c.name, Description: c.desc}, Footprint: c.fp, Proposed: c.prop}
		if r.NowName() != c.nowName || r.NowFootprint() != c.nowFP || r.ShowDesc() != c.showDesc {
			t.Errorf("%s: now %q fp %q desc %v", c.name, r.NowName(), r.NowFootprint(), r.ShowDesc())
		}
		if g := marks(r.NowWords(), true); strings.Join(g, "|") != strings.Join(c.gone, "|") {
			t.Errorf("%s: gone %q, want %q", c.name, g, c.gone)
		}
		if n := marks(r.PropWords(), false); strings.Join(n, "|") != strings.Join(c.isNew, "|") {
			t.Errorf("%s: new %q, want %q", c.name, n, c.isNew)
		}
	}
}
