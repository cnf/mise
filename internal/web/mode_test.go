package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cnf/mise/internal/bom"
	"github.com/cnf/mise/internal/store"
)

// Read mode is the default; edit mode is opt-in (?edit=1). This is the rule the
// app had no way to express before: an assembly page was 30 form controls with
// nothing saying you were editing. These tests hold the line in both directions,
// because the failure mode is silent — a read page quietly full of controls.

// TestAssemblyReadModeHasNoEditControls: a GET (Edit=false) must render the
// assembly as something to look at, with no inputs that mutate anything.
func TestAssemblyReadModeHasNoEditControls(t *testing.T) {
	tmpl := parseTemplates(t)
	db, ids := mkFixture(t)
	a, _ := store.GetAssembly(db, ids["frame"])
	ls, _ := store.Lines(db, ids["frame"])
	parts, _ := store.ListParts(db, "")
	asms, _ := store.ListAssemblies(db)

	var buf bytes.Buffer
	data := map[string]any{
		"Assembly": a, "Lines": ls, "Parts": parts, "All": asms,
		"Back": "/assemblies/1", "Edit": false,
	}
	if err := tmpl.ExecuteTemplate(&buf, "assembly_view.html", data); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	// no mutation surfaces
	for _, banned := range []string{"_action", "<input", "<select", "<textarea"} {
		if strings.Contains(out, banned) {
			t.Errorf("read-mode assembly view contains %q — read mode must not be an editor", banned)
		}
	}
	// it still shows the content
	for _, want := range []string{"Contents", "M4x20", "Edit contents"} {
		if !strings.Contains(out, want) {
			t.Errorf("read-mode assembly view is missing %q", want)
		}
	}
	// and it states the two things the tool is for, rather than being a bare table
	for _, want := range []string{"Gather the parts", "Follow the build"} {
		if !strings.Contains(out, want) {
			t.Errorf("read-mode assembly view is missing the %q affordance", want)
		}
	}
}

// TestAssemblyReadModeRendersPartsAsList: the read surface is a parts list, not
// a table of the same editor fields with the inputs hidden. A slot in particular
// must show its alternatives as options, because "this hardware fits rev A, B or
// C" is the thing a reader needs to see and the editor cannot express.
func TestAssemblyReadModeRendersPartsAsList(t *testing.T) {
	tmpl := parseTemplates(t)
	db, ids := mkFixture(t)
	// the fixture puts the variant slot on carrier, so that is the assembly whose
	// read view must render the alternatives
	a, _ := store.GetAssembly(db, ids["carrier"])
	ls, _ := store.Lines(db, ids["carrier"])
	parts, _ := store.ListParts(db, "")
	asms, _ := store.ListAssemblies(db)

	var buf bytes.Buffer
	data := map[string]any{
		"Assembly": a, "Lines": ls, "Parts": parts, "All": asms,
		"Back": "/assemblies/1", "Edit": false, "LineCount": 3, "CompCount": 5,
	}
	if err := tmpl.ExecuteTemplate(&buf, "assembly_view.html", data); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, `class="plist"`) {
		t.Error("read-mode assembly view does not use the parts list")
	}
	if !strings.Contains(out, `class="choice`) {
		t.Error("a variant slot in read mode does not render its alternatives")
	}
	// the summary strip must state what the page is about
	for _, want := range []string{"lines", "components"} {
		if !strings.Contains(out, want) {
			t.Errorf("read-mode assembly view is missing the %q summary", want)
		}
	}
}

// TestAssemblyEditModeHasEditControls: the opt-in editor must still be a full
// editor. A read-only fix that also broke editing would pass the test above.
func TestAssemblyEditModeHasEditControls(t *testing.T) {
	tmpl := parseTemplates(t)
	db, ids := mkFixture(t)
	a, _ := store.GetAssembly(db, ids["frame"])
	ls, _ := store.Lines(db, ids["frame"])
	parts, _ := store.ListParts(db, "")
	asms, _ := store.ListAssemblies(db)

	var buf bytes.Buffer
	data := map[string]any{
		"Assembly": a, "Lines": ls, "Parts": parts, "All": asms,
		"Back": "/assemblies/1", "Edit": true,
	}
	if err := tmpl.ExecuteTemplate(&buf, "assembly_view.html", data); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"add_part", "add_sub", "add_slot", "editing", "_back"} {
		if !strings.Contains(out, want) {
			t.Errorf("edit-mode assembly view is missing %q", want)
		}
	}
	// and edit controls must carry the mode back, so an add does not dump you
	// into read mode mid-task
	if !strings.Contains(out, "edit=1") {
		t.Error("edit-mode back-links do not preserve the edit mode")
	}
}

// TestManualReadModeHasNoEditControls is the same rule on the manual page, which
// is the denser of the two (recursive steps, each previously with 9 forms).
func TestManualReadModeHasNoEditControls(t *testing.T) {
	tmpl := parseTemplates(t)
	db, ids := mkFixture(t)
	noteID, _ := store.AddStep(db, &store.Step{AssemblyID: ids["frame"], ItemType: "note", Title: "hello", Body: "text"})
	if _, err := store.AddImage(db, noteID, "p.png", "image/png", tick(), "cap"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		edit bool
	}{{"read", false}, {"edit", true}} {
		m, err := bom.Manual(db, ids["frame"], nil)
		if err != nil {
			t.Fatal(err)
		}
		m.Edit = tc.edit
		m.Back = "/manuals/1"
		m.PropagateMode(tc.edit, m.Back)
		a, _ := store.GetAssembly(db, ids["frame"])
		asms, _ := store.ListAssemblies(db)
		parts, _ := store.ListParts(db, "")
		slots, _ := store.ListSlots(db, ids["frame"])

		var buf bytes.Buffer
		data := map[string]any{
			"Assembly": a, "Manual": m, "Parts": parts, "All": asms,
			"Slots": slots, "Label": "", "BuildQuery": "", "Back": m.Back,
			"Edit": tc.edit, "NeedsViewer": m.HasModel(),
		}
		if err := tmpl.ExecuteTemplate(&buf, "manual_view.html", data); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		out := buf.String()

		if tc.edit {
			for _, want := range []string{"editing", "Add a step", "add image", "_action"} {
				if !strings.Contains(out, want) {
					t.Errorf("edit-mode manual missing %q", want)
				}
			}
			continue
		}
		// read mode: the step's text and its photo, but no editor
		for _, want := range []string{"hello", "cap", "Edit this manual"} {
			if !strings.Contains(out, want) {
				t.Errorf("read-mode manual missing %q", want)
			}
		}
		if strings.Contains(out, "_action") {
			t.Error("read-mode manual still contains mutation forms")
		}
	}
}

// TestPropagateModeReachesSubManuals: a sub-manual is rendered by the same
// recursive template, so if the mode is not pushed down a nested manual silently
// renders read-only while its parent is being edited.
func TestPropagateModeReachesSubManuals(t *testing.T) {
	db, ids := mkFixture(t)
	if _, err := store.AddStep(db, &store.Step{AssemblyID: ids["carrier"], ItemType: "note", Title: "inner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddStep(db, &store.Step{AssemblyID: ids["frame"], ItemType: "assembly", ChildAssemblyID: p(ids["carrier"])}); err != nil {
		t.Fatal(err)
	}
	m, err := bom.Manual(db, ids["frame"], nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Edit = true
	m.Back = "/manuals/1?edit=1"
	m.PropagateMode(m.Edit, m.Back)

	ref := m.Steps[0].Reference
	if ref == nil {
		t.Fatal("expected a sub-manual reference")
	}
	if !ref.Edit {
		t.Error("sub-manual did not inherit edit mode")
	}
	if ref.Back != "/manuals/1?edit=1" {
		t.Errorf("sub-manual back-link = %q, want the parent's", ref.Back)
	}
}

// Adding a part posts to the bare assembly URL, so edit mode survives only if
// the handler honours _back. A regression here drops you into read mode after
// every add.
func TestAssemblyMutationStaysInEditMode(t *testing.T) {
	db, ids := mkFixture(t)
	srv, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	post := func(back string) string {
		form := url.Values{"_action": {"add_part"}, "part_id": {strconv.FormatInt(ids["bolt"], 10)}, "qty": {"1"}}
		if back != "" {
			form.Set("_back", back)
		}
		path := "/assemblies/" + strconv.FormatInt(ids["frame"], 10)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Header().Get("Location")
	}
	if loc := post(path0(ids) + "?edit=1"); !strings.HasSuffix(loc, "?edit=1") {
		t.Errorf("add from edit mode redirected to %q, want ?edit=1", loc)
	}
	if loc := post(""); strings.Contains(loc, "edit") {
		t.Errorf("add from read mode redirected to %q, want no edit", loc)
	}
}

func path0(ids map[string]int64) string { return "/assemblies/" + strconv.FormatInt(ids["frame"], 10) }

// Searching for a part that does not exist creates it from the add box; an
// existing name is reused, not duplicated.
func TestAddPartCreatesWhenMissing(t *testing.T) {
	db, ids := mkFixture(t)
	srv, _ := New(db)
	h := srv.Handler()
	post := func(f url.Values) {
		f.Set("_action", "add_part")
		f.Set("_back", path0(ids)+"?edit=1")
		req := httptest.NewRequest(http.MethodPost, path0(ids), strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	count := func() int { p, _ := store.ListParts(db, ""); return len(p) }
	before := count()
	post(url.Values{"new_part_name": {"Brand new nut"}, "new_part_kind": {"fastener"}, "qty": {"4"}})
	if count() != before+1 {
		t.Fatal("part was not created")
	}
	ps, _ := store.ListParts(db, "Brand new nut")
	if len(ps) != 1 || ps[0].Kind != "fastener" {
		t.Fatalf("created part wrong: %+v", ps)
	}
	post(url.Values{"new_part_name": {"brand NEW nut"}, "new_part_kind": {"bogus"}, "qty": {"1"}})
	if count() != before+1 {
		t.Error("same name (any case) must reuse the existing part")
	}
	post(url.Values{"new_part_name": {"Odd"}, "new_part_kind": {"bogus"}, "qty": {"1"}})
	if ps, _ := store.ListParts(db, "Odd"); len(ps) != 1 || ps[0].Kind != "bogus" {
		t.Errorf("a typed kind should be kept as typed (kinds are open): %+v", ps)
	}
	lines, _ := store.Lines(db, ids["frame"])
	n := 0
	for _, l := range lines {
		if l.PartName == "Brand new nut" || l.PartName == "Odd" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("want 3 lines added, got %d", n)
	}
}

// A part sold by length keeps its unit through gather, and the quantity
// multiplies through a sub-assembly: 2 harnesses x 40 cm = 80 cm.
func TestPartUnitThroughGather(t *testing.T) {
	db, ids := mkFixture(t)
	wire, err := store.UpsertPart(db, &store.Part{Name: "Wire x", Kind: "wire", Unit: "cm"})
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := store.GetPart(db, ids["bolt"]); p.Unit != "pcs" {
		t.Errorf("default unit = %q, want pcs", p.Unit)
	}
	harness, _ := store.UpsertAssembly(db, &store.Assembly{Name: "Harness"})
	if _, err := store.AddLine(db, &store.Line{AssemblyID: harness, ItemType: "part", PartID: &wire, Qty: 40}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddLine(db, &store.Line{AssemblyID: ids["frame"], ItemType: "assembly", ChildAssemblyID: &harness, Qty: 2}); err != nil {
		t.Fatal(err)
	}
	g, err := bom.Gather(db, ids["frame"], nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range g.Total {
		if p.PartID == wire {
			found = true
			if p.Qty != 80 || p.Unit != "cm" {
				t.Errorf("wire = %v %q, want 80 cm", p.Qty, p.Unit)
			}
		}
	}
	if !found {
		t.Fatal("wire missing from the gather")
	}
	// the summary counts the wire as one component, not 80
	srv, _ := New(db)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path0(ids), nil))
	want := 0
	for _, p := range g.Total {
		if isPieces(p.Unit) {
			want += int(p.Qty)
		} else {
			want++
		}
	}
	if !strings.Contains(rec.Body.String(), "<b>"+strconv.Itoa(want)+"</b><span class=\"muted small\">components") {
		t.Errorf("component count should be %d (wire counted once)", want)
	}
	if got := QtyU(80, "cm"); got != "80 cm" {
		t.Errorf("QtyU = %q", got)
	}
	if got := QtyU(4, "pcs"); got != "4×" {
		t.Errorf("QtyU pieces = %q", got)
	}
	if got := TrimNum(0.1 + 0.2); got != "0.3" {
		t.Errorf("TrimNum float noise: %q", got)
	}
}

// Rotation is a stored quarter-turn count, applied on display; the image bytes
// never change, and four turns come back to 0.
func TestImageRotation(t *testing.T) {
	db, ids := mkFixture(t)
	stepID, _ := store.AddStep(db, &store.Step{AssemblyID: ids["frame"], ItemType: "note", Title: "photo"})
	png := []byte("\x89PNG\r\n\x1a\n")
	imgID, err := store.AddImage(db, stepID, "a.png", "image/png", png, "")
	if err != nil {
		t.Fatal(err)
	}
	rot := func() int {
		s, _ := store.GetStep(db, stepID)
		return s.Images[0].Rotation
	}
	for i, want := range []int{90, 180, 270, 0} {
		if err := store.RotateImage(db, imgID, 1); err != nil || rot() != want {
			t.Fatalf("cw step %d: got %d want %d (%v)", i, rot(), want, err)
		}
	}
	if err := store.RotateImage(db, imgID, -1); err != nil || rot() != 270 {
		t.Errorf("ccw from 0 should be 270, got %d", rot())
	}
	if b, _, _ := store.ImageBytes(db, imgID); !bytes.Equal(b, png) {
		t.Error("rotating must not touch the stored bytes")
	}
	if err := store.RotateImage(db, 99999, 1); err == nil {
		t.Error("rotating a missing image should fail")
	}
}
