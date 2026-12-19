package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cnf/mise/internal/store"
)

// TestNamingAnyKind: a kind the code knows nothing about gets names from a
// template the user writes. Parts sit waiting until something fills a
// field; the assistant's values (marked guessed when the part's text lacks
// them) and typed values (which win) make proposals; nothing is renamed
// until accepted.
func TestNamingAnyKind(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv, _ := New(db)
	h := srv.Handler()

	// kinds are open text
	if rec := post(t, h, "/parts/new", url.Values{"name": {"M4x10 Hex PanHead"}, "kind": {" Gizmo "}}); rec.Code != 303 {
		t.Fatalf("new part: %d", rec.Code)
	}
	var kind string
	db.QueryRow(`SELECT kind FROM part WHERE name='M4x10 Hex PanHead'`).Scan(&kind)
	if kind != "gizmo" {
		t.Fatalf("typed kind stored as %q, want gizmo", kind)
	}
	db.Exec(`UPDATE part SET kind='fastener' WHERE kind='gizmo'`)
	db.Exec(`INSERT INTO part (id,name,kind,description) VALUES (20,'M3 screw','fastener','socket cap, 12 long')`)

	page := get(t, h, "/parts/naming?kind=fastener")
	if !strings.Contains(page, "none yet") || strings.Contains(page, `value="assist"`) {
		t.Error("a kind without a template should say so and offer no assistant")
	}
	tmpl := "{thread}x{length} {head}\nthread: metric thread, e.g. M3\nlength: mm, number only\nhead: head style"
	if rec := post(t, h, "/parts/naming?kind=fastener", url.Values{"_action": {"template"}, "template": {tmpl}}); rec.Code != 303 {
		t.Fatalf("save template: %d", rec.Code)
	}
	if page = get(t, h, "/parts/naming?kind=fastener"); !strings.Contains(page, "Nothing to go on yet") {
		t.Errorf("parts with no values should wait, not be proposed:\n%s", page[strings.Index(page, "<main"):])
	}
	// the electronic template is untouched
	if got, _ := kindTemplate(db, "electronic"); got == tmpl {
		t.Error("saving the fastener template changed the electronic one")
	}

	fake := &fakeAssistant{byName: map[string]string{
		"M4x10 Hex PanHead": `{"thread":"M4","length":"10","head":"PanHead"}`,
		"M3 screw":          `{"thread":"M3","length":"","head":"Torx"}`,
	}}
	srv.SetAssistant(fake)
	post(t, h, "/parts/naming?kind=fastener", url.Values{"_action": {"assist"}})
	for i := 0; srv.job.status().Running; i++ {
		if i > 200 {
			t.Fatal("assistant run never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{"thread: metric thread, e.g. M3", `"description":"socket cap, 12 long"`} {
		if !strings.Contains(fake.asked, want) {
			t.Errorf("assistant was not told %q:\n%s", want, fake.asked)
		}
	}
	page = get(t, h, "/parts/naming?kind=fastener")
	for _, want := range []string{`value="M4x10 PanHead"`, `value="M3x Torx"`, "missing: length", "guessed: head"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}

	// typed values win, and fill the gap
	if rec := post(t, h, "/parts/20", url.Values{"_action": {"own_fields"}, "f_length": {"12"}, "f_head": {"SocketCap"}}); rec.Code != 303 {
		t.Fatalf("own fields: %d", rec.Code)
	}
	if v := get(t, h, "/parts/20"); !strings.Contains(v, "M3x12 SocketCap") {
		t.Error("part page does not show the name from typed values")
	}
	page = get(t, h, "/parts/naming?kind=fastener")
	if !strings.Contains(page, `value="M3x12 SocketCap"`) || strings.Contains(page, "missing: length") {
		t.Error("typed values did not make the proposal")
	}
	var name string
	db.QueryRow(`SELECT name FROM part WHERE id=20`).Scan(&name)
	if name != "M3 screw" {
		t.Errorf("a part was renamed without review: %q", name)
	}
	// a new answer from the assistant does not override typed values
	post(t, h, "/parts/naming?kind=fastener", url.Values{"_action": {"assist"}})
	for i := 0; srv.job.status().Running; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if page = get(t, h, "/parts/naming?kind=fastener"); !strings.Contains(page, `value="M3x12 SocketCap"`) {
		t.Error("asking again overrode typed values")
	}
}
