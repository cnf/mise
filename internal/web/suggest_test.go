package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/cnf/mise/internal/store"
)

type templateAssistant struct{ calls int }

func (f *templateAssistant) JSON(_ context.Context, _, user, _ string, _ any) (string, error) {
	f.calls++
	return `{"format":"{size} <{length}mm>","fields":[{"name":"size","hint":"profile, e.g. 2020"},{"name":"length","hint":"mm"}],"note":"no colours seen"}`, nil
}

// TestSuggestTemplatePage: the suggestion fills the editor and is not
// saved until the user saves; discarding brings back the saved template.
func TestSuggestTemplatePage(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO part (id,name,kind,description) VALUES (1,'2020-Base','extrusion','2020 200mm')`)
	srv, _ := New(db)
	h := srv.Handler()
	u := "/parts/naming?kind=extrusion"
	if strings.Contains(get(t, h, u), "suggest_template") {
		t.Error("suggest button shown without an assistant")
	}
	fake := &templateAssistant{}
	srv.SetAssistant(fake)
	if !strings.Contains(get(t, h, u), `value="suggest_template"`) {
		t.Fatal("no suggest button")
	}
	if rec := post(t, h, u, url.Values{"_action": {"suggest_template"}}); rec.Code != 303 {
		t.Fatalf("suggest: %d", rec.Code)
	}
	page := get(t, h, u)
	for _, want := range []string{"{size} &lt;{length}mm&gt;\nsize: profile, e.g. 2020", "not saved yet", "no colours seen", "Discard suggestion"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if got, _ := kindTemplate(db, "extrusion"); got != "" {
		t.Errorf("suggestion saved by itself: %q", got)
	}
	post(t, h, u, url.Values{"_action": {"drop_suggestion"}})
	if strings.Contains(get(t, h, u), "not saved yet") {
		t.Error("discard kept the suggestion")
	}
	post(t, h, u, url.Values{"_action": {"suggest_template"}})
	post(t, h, u, url.Values{"_action": {"template"}, "template": {"{size} <{length}mm>"}})
	if got, _ := kindTemplate(db, "extrusion"); got != "{size} <{length}mm>" {
		t.Errorf("saved %q", got)
	}
	if strings.Contains(get(t, h, u), "not saved yet") {
		t.Error("suggestion still shown after saving")
	}
}
