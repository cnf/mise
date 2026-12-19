package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cnf/mise/internal/store"
)

// fakeAssistant answers with fixed fields per board value and records what
// it was asked.
type fakeAssistant struct {
	byValue map[string]string // board_value → fields JSON
	byName  map[string]string // current_name → fields JSON
	mu      sync.Mutex
	asked   string
}

func (f *fakeAssistant) JSON(_ context.Context, _, user, _ string, _ any) (string, error) {
	f.mu.Lock()
	f.asked += user
	f.mu.Unlock()
	i := strings.Index(user, "Parts:\n")
	if i < 0 {
		return "", nil
	}
	var in []struct {
		ID    int64  `json:"id"`
		Value string `json:"board_value"`
		Name  string `json:"current_name"`
	}
	if err := json.Unmarshal([]byte(user[i+len("Parts:\n"):]), &in); err != nil {
		return "", err
	}
	var out []string
	for _, p := range in {
		fj, ok := f.byValue[p.Value]
		if n, ok2 := f.byName[p.Name]; ok2 {
			fj, ok = n, true
		}
		if ok {
			out = append(out, `{"id":`+itoa(p.ID)+`,"fields":`+fj+`,"note":"shortened the package"}`)
		}
	}
	out = append(out, `{"id":999,"fields":{"prefix":"X","value":"","rating":"","mpn":"","package":""},"note":"not asked"}`)
	// fenced and chatty, the way some models answer despite the schema
	return "```json\n" + `{"parts":[` + strings.Join(out, ",") + `]}` + "\n```\n", nil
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
	if rec.Code != 303 {
		t.Fatalf("assist: %d", rec.Code)
	}
	for i := 0; srv.job.status().Running; i++ {
		if i > 200 {
			t.Fatal("assistant run never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := srv.job.status(); st.Done != 1 || st.Total != 2 || st.Err != "" {
		t.Fatalf("assist status: %+v", st)
	}
	if !strings.Contains(fake.asked, `"footprint":"SW_Push_1P1T_NO_CK_KMR2"`) || !strings.Contains(fake.asked, "Name template:") {
		t.Errorf("assistant was not given the board data:\n%s", fake.asked)
	}
	var name string
	db.QueryRow(`SELECT name FROM part WHERE id=1`).Scan(&name)
	if name != "RST (SW_Push_1P1T_NO_CK_KMR2)" {
		t.Errorf("asking the assistant renamed a part: %q", name)
	}
	page := get(t, h, "/parts/naming")
	for _, want := range []string{`value="SW CK KMR2"`, "assistant: changed package: shortened the package", `value="R 1kΩ 0805"`, `value="unassist"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM part_fields`).Scan(&n)
	if n != 1 {
		t.Errorf("%d stored answers, want 1 (an unasked id must be ignored)", n)
	}
	if strings.Contains(page, "from older instructions") || strings.Contains(page, `value="reassist"`) {
		t.Error("a fresh answer is marked as from older instructions")
	}

	// an answer from older instructions is flagged, and "ask again" sends
	// only that part
	db.Exec(`UPDATE part_fields SET prompt='old'`)
	page = get(t, h, "/parts/naming")
	if !strings.Contains(page, "from older instructions") || !strings.Contains(page, `value="reassist"`) {
		t.Error("an answer from older instructions is not flagged")
	}
	fake.mu.Lock()
	fake.asked = ""
	fake.mu.Unlock()
	post(t, h, "/parts/naming", url.Values{"_action": {"reassist"}})
	for i := 0; srv.job.status().Running; i++ {
		if i > 200 {
			t.Fatal("assistant run never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := srv.job.status(); st.Total != 1 {
		t.Errorf("ask again sent %d parts, want only the 1 stale one", st.Total)
	}
	if strings.Contains(get(t, h, "/parts/naming"), "from older instructions") {
		t.Error("asking again did not refresh the stale answer")
	}

	post(t, h, "/parts/naming", url.Values{"_action": {"unassist"}})
	if page := get(t, h, "/parts/naming"); !strings.Contains(page, `value="SW Push CK KMR2"`) {
		t.Error("dropping the answers did not bring back the rule proposal")
	}
}
