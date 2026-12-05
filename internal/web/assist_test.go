package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"example.com/cnf/mise/internal/store"
)

// fakeAssistant answers with fixed fields per board value and records what
// it was asked.
type fakeAssistant struct {
	byValue map[string]string // board_value → fields JSON
	asked   string
}

func (f *fakeAssistant) JSON(_ context.Context, _, user, _ string, _ any) (string, error) {
	f.asked += user
	i := strings.Index(user, "Parts:\n")
	var in []struct {
		ID    int64  `json:"id"`
		Value string `json:"board_value"`
	}
	if err := json.Unmarshal([]byte(user[i+len("Parts:\n"):]), &in); err != nil {
		return "", err
	}
	var out []string
	for _, p := range in {
		if fj, ok := f.byValue[p.Value]; ok {
			out = append(out, `{"id":`+itoa(p.ID)+`,"fields":`+fj+`,"note":"shortened the package"}`)
		}
	}
	out = append(out, `{"id":999,"fields":{"prefix":"X","value":"","rating":"","mpn":"","package":""},"note":"not asked"}`)
	return `{"parts":[` + strings.Join(out, ",") + `]}`, nil
}

// TestNamingAssistant: the assistant's fields replace the rules' for the
// parts it answered, show up as ordinary proposals with its note, never
// rename anything on their own, and can be dropped again.
func TestNamingAssistant(t *testing.T) {
	db, err := store.OpenDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO part (id,name,kind,attrs) VALUES
		(1,'RST (SW_Push_1P1T_NO_CK_KMR2)','electronic','{"refs":["SW1"],"value":"RST","footprint":"SW_Push_1P1T_NO_CK_KMR2"}'),
		(2,'1k (R_0805_2012Metric)','electronic','{"refs":["R1"],"value":"1k","footprint":"R_0805_2012Metric"}')`)
	srv, _ := New(db)
	h := srv.Handler()

	if strings.Contains(get(t, h, "/parts/naming"), `value="assist"`) {
		t.Error("assist button shown without an assistant")
	}
	if rec := post(t, h, "/parts/naming", url.Values{"_action": {"assist"}}); rec.Code != 400 {
		t.Errorf("assist without an assistant: %d", rec.Code)
	}

	fake := &fakeAssistant{byValue: map[string]string{
		"RST": `{"prefix":"SW","value":"","rating":"","mpn":"","package":"CK KMR2"}`,
	}}
	srv.SetAssistant(fake)
	rec := post(t, h, "/parts/naming", url.Values{"_action": {"assist"}})
	if loc := rec.Header().Get("Location"); rec.Code != 303 || !strings.Contains(loc, "assisted=1") || strings.Contains(loc, "assist_error") {
		t.Fatalf("assist: %d %s", rec.Code, loc)
	}
	if !strings.Contains(fake.asked, `"footprint": "SW_Push_1P1T_NO_CK_KMR2"`) || !strings.Contains(fake.asked, "Name template:") {
		t.Errorf("assistant was not given the board data:\n%s", fake.asked)
	}
	var name string
	db.QueryRow(`SELECT name FROM part WHERE id=1`).Scan(&name)
	if name != "RST (SW_Push_1P1T_NO_CK_KMR2)" {
		t.Errorf("asking the assistant renamed a part: %q", name)
	}
	page := get(t, h, "/parts/naming")
	for _, want := range []string{`value="SW CK KMR2"`, "assistant: shortened the package", `value="R 1kΩ 0805"`, `value="unassist"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM part_fields`).Scan(&n)
	if n != 1 {
		t.Errorf("%d stored answers, want 1 (an unasked id must be ignored)", n)
	}

	post(t, h, "/parts/naming", url.Values{"_action": {"unassist"}})
	if page := get(t, h, "/parts/naming"); !strings.Contains(page, `value="SW Push 1P1T NO CK KMR2"`) {
		t.Error("dropping the answers did not bring back the rule proposal")
	}
}
