package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cnf/mise/internal/store"
)

// mcpCall posts one JSON-RPC request to /mcp and returns the decoded reply.
func mcpCall(t *testing.T, h http.Handler, method string, params any) rpcResponse {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: HTTP %d %s", method, rec.Code, rec.Body)
	}
	var out struct {
		rpcResponse
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v in %s", method, err, rec.Body)
	}
	out.rpcResponse.Result = out.Result
	return out.rpcResponse
}

// tool calls a tool and returns its JSON payload, and whether it was an error.
func tool(t *testing.T, h http.Handler, name string, args any) (map[string]any, bool) {
	t.Helper()
	resp := mcpCall(t, h, "tools/call", map[string]any{"name": name, "arguments": args})
	if resp.Error != nil {
		t.Fatalf("%s: rpc error %+v", name, resp.Error)
	}
	var res struct {
		Content []struct{ Text string } `json:"content"`
		IsError bool                    `json:"isError"`
	}
	if err := json.Unmarshal(resp.Result.(json.RawMessage), &res); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &payload); err != nil {
		// list results are arrays
		payload = map[string]any{"list": json.RawMessage(res.Content[0].Text)}
	}
	return payload, res.IsError
}

func newTestServer(t *testing.T) (*Server, http.Handler, map[string]int64) {
	t.Helper()
	db, ids := mkFixture(t)
	srv, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return srv, srv.Handler(), ids
}

func TestMCPHandshake(t *testing.T) {
	_, h, _ := newTestServer(t)
	init := mcpCall(t, h, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}})
	if init.Error != nil || !strings.Contains(string(init.Result.(json.RawMessage)), `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("initialize: %+v %s", init.Error, init.Result)
	}
	// a notification gets 202 and no body
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("notification: %d %q", rec.Code, rec.Body)
	}
	list := mcpCall(t, h, "tools/list", nil)
	for _, name := range []string{"search_parts", "create_draft_assembly", "add_line", "add_subassembly"} {
		if !strings.Contains(string(list.Result.(json.RawMessage)), `"`+name+`"`) {
			t.Errorf("tools/list lacks %s", name)
		}
	}
	if r := mcpCall(t, h, "nope", nil); r.Error == nil || r.Error.Code != -32601 {
		t.Errorf("unknown method: %+v", r.Error)
	}
}

// The agent builds a draft: reuses a library part, creates a new one whose
// name comes from its kind's template, links an existing assembly. It cannot
// touch an assembly the user owns.
func TestMCPBuildsDraft(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	if err := store.SetNameTemplate(db, "fastener", "{thread}x{length} {head}\nthread: M size\nlength: mm\nhead: head type"); err != nil {
		t.Fatal(err)
	}

	got, isErr := tool(t, h, "search_parts", map[string]any{"query": "M4x20"})
	if isErr || got["total"].(float64) != 1 {
		t.Fatalf("search: %v", got)
	}

	d, isErr := tool(t, h, "create_draft_assembly", map[string]any{"name": "Flapper box"})
	if isErr {
		t.Fatalf("create: %v", d)
	}
	asm := int64(d["id"].(float64))

	if r, isErr := tool(t, h, "add_line", map[string]any{"assembly_id": asm, "part_id": ids["bolt"], "qty": 8}); isErr {
		t.Fatalf("add existing: %v", r)
	}
	r, isErr := tool(t, h, "add_line", map[string]any{"assembly_id": asm, "qty": 4,
		"new_part": map[string]any{"kind": "fastener", "fields": map[string]string{"thread": "M3", "length": "8", "head": "button"}}})
	if isErr || r["part"].(map[string]any)["name"] != "M3x8 button" {
		t.Fatalf("add new: %v", r)
	}
	// the same part again is refused with the id to reuse
	r, isErr = tool(t, h, "add_line", map[string]any{"assembly_id": asm,
		"new_part": map[string]any{"kind": "fastener", "fields": map[string]string{"thread": "M3", "length": "8", "head": "button"}}})
	if !isErr || !strings.Contains(r["error"].(string), "use part_id") {
		t.Fatalf("duplicate new part: %v", r)
	}
	// a field the template does not have is refused
	if r, isErr = tool(t, h, "add_line", map[string]any{"assembly_id": asm,
		"new_part": map[string]any{"kind": "fastener", "fields": map[string]string{"colour": "black"}}}); !isErr {
		t.Fatalf("unknown field accepted: %v", r)
	}
	if r, isErr := tool(t, h, "add_subassembly", map[string]any{"assembly_id": asm, "child_assembly_id": ids["pcbA"]}); isErr {
		t.Fatalf("add sub: %v", r)
	}

	// the user's own assembly is off limits
	before, _ := store.Lines(db, ids["frame"])
	r, isErr = tool(t, h, "add_line", map[string]any{"assembly_id": ids["frame"], "part_id": ids["bolt"]})
	if !isErr || !strings.Contains(r["error"].(string), "not a draft") {
		t.Fatalf("wrote to a user assembly: %v", r)
	}
	ls, _ := store.Lines(db, ids["frame"])
	if len(ls) != len(before) {
		t.Fatalf("frame lines changed: %d → %d", len(before), len(ls))
	}

	ls, _ = store.Lines(db, asm)
	if len(ls) != 3 {
		t.Fatalf("draft lines = %d, want 3", len(ls))
	}
	// the agent's fields are stored as the assistant's answer, for review
	newIDs, _ := store.DraftPartIDs(db, asm)
	if len(newIDs) != 1 {
		t.Fatalf("draft parts = %v", newIDs)
	}
	pf, _ := store.GetPartFields(db, newIDs[0])
	if !strings.Contains(pf.Fields, `"thread":"M3"`) {
		t.Fatalf("fields not stored: %+v", pf)
	}

	// the page says it is a draft and offers accept/discard
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assemblies/"+strconv.FormatInt(asm, 10), nil))
	for _, want := range []string{"draft", "accept_draft", "discard_draft", "1 new part"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("draft page lacks %q", want)
		}
	}
}

func postAction(t *testing.T, h http.Handler, asm int64, action string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"_action": {action}}
	req := httptest.NewRequest(http.MethodPost, "/assemblies/"+strconv.FormatInt(asm, 10), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDraftAcceptAndDiscard(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	mk := func(name string) (int64, int64) {
		d, _ := tool(t, h, "create_draft_assembly", map[string]any{"name": name})
		asm := int64(d["id"].(float64))
		r, isErr := tool(t, h, "add_line", map[string]any{"assembly_id": asm,
			"new_part": map[string]any{"kind": "other", "name": name + " bracket"}})
		if isErr {
			t.Fatal(r)
		}
		return asm, int64(r["part"].(map[string]any)["id"].(float64))
	}

	// accept: no longer a draft, the new part stays and is an ordinary part
	asm, part := mk("Kept")
	if rec := postAction(t, h, asm, "accept_draft"); rec.Code != http.StatusSeeOther {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	a, _ := store.GetAssembly(db, asm)
	if a.Draft {
		t.Fatal("still a draft after accept")
	}
	if left, _ := store.DraftPartIDs(db, asm); len(left) != 0 {
		t.Fatalf("parts still tied to accepted draft: %v", left)
	}
	if p, _ := store.GetPart(db, part); p == nil {
		t.Fatal("accepted part gone")
	}
	// and the agent can no longer change it
	if r, isErr := tool(t, h, "add_line", map[string]any{"assembly_id": asm, "part_id": ids["bolt"]}); !isErr {
		t.Fatalf("wrote to an accepted assembly: %v", r)
	}

	// discard: the draft and its unused new part go; a library part it used stays
	asm, part = mk("Dropped")
	tool(t, h, "add_line", map[string]any{"assembly_id": asm, "part_id": ids["bolt"]})
	if rec := postAction(t, h, asm, "discard_draft"); rec.Code != http.StatusSeeOther {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body)
	}
	if a, _ := store.GetAssembly(db, asm); a != nil {
		t.Fatal("draft survived discard")
	}
	if p, _ := store.GetPart(db, part); p != nil {
		t.Fatal("draft part survived discard")
	}
	if p, _ := store.GetPart(db, ids["bolt"]); p == nil {
		t.Fatal("discard removed a library part")
	}

	// discard of a draft part the user meanwhile used elsewhere keeps the part
	asm, part = mk("Shared")
	frame := ids["frame"]
	if _, err := store.AddLine(db, &store.Line{AssemblyID: frame, ItemType: "part", PartID: &part, Qty: 1}); err != nil {
		t.Fatal(err)
	}
	postAction(t, h, asm, "discard_draft")
	if p, _ := store.GetPart(db, part); p == nil {
		t.Fatal("discard removed a part another assembly uses")
	}

	// discard refuses a non-draft
	if rec := postAction(t, h, frame, "discard_draft"); rec.Code != 409 {
		t.Fatalf("discard of a user assembly: %d", rec.Code)
	}
}

func TestMCPWritesManual(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	d, _ := tool(t, h, "create_draft_assembly", map[string]any{"name": "Flapper box"})
	asm := int64(d["id"].(float64))
	r, _ := tool(t, h, "add_line", map[string]any{"assembly_id": asm, "part_id": ids["bolt"], "qty": 8})
	bolts := int64(r["line_id"].(float64))
	tool(t, h, "add_subassembly", map[string]any{"assembly_id": asm, "child_assembly_id": ids["pcbA"]})

	// a sub-assembly step, then an action step using 4 of the 8 bolts
	r, isErr := tool(t, h, "add_step", map[string]any{"assembly_id": asm, "title": "Build the board", "subassembly_id": ids["pcbA"]})
	if isErr {
		t.Fatalf("sub step: %v", r)
	}
	board := int64(r["step_id"].(float64))
	r, isErr = tool(t, h, "add_step", map[string]any{"assembly_id": asm, "title": "Bolt the uprights", "body": "Hand tight first.",
		"needs": []map[string]any{{"line_id": bolts, "qty": 4}}})
	if isErr {
		t.Fatalf("add step: %v", r)
	}
	step := int64(r["step_id"].(float64))
	st, _ := store.GetStep(db, step)
	if len(st.Needs) != 1 || st.Needs[0].Qty != 4 || st.Body != "Hand tight first." {
		t.Fatalf("step = %+v", st)
	}

	// a line from another assembly is refused, and leaves no half-made step
	frameLines, _ := store.Lines(db, ids["frame"])
	r, isErr = tool(t, h, "add_step", map[string]any{"assembly_id": asm, "title": "Wrong",
		"needs": []map[string]any{{"line_id": frameLines[0].ID}}})
	if !isErr {
		t.Fatalf("foreign line accepted: %v", r)
	}
	if steps, _ := store.Steps(db, asm); len(steps) != 2 {
		t.Fatalf("steps = %d after refused add, want 2", len(steps))
	}
	// more than the line holds is refused by update, and the list is kept
	if r, isErr = tool(t, h, "update_step", map[string]any{"step_id": step, "needs": []map[string]any{{"line_id": bolts, "qty": 9}}}); !isErr {
		t.Fatalf("over-qty accepted: %v", r)
	}
	if st, _ = store.GetStep(db, step); len(st.Needs) != 1 {
		t.Fatalf("needs lost on refused update: %+v", st.Needs)
	}
	if r, isErr = tool(t, h, "update_step", map[string]any{"step_id": step, "title": "Bolt the uprights square", "needs": []map[string]any{}}); isErr {
		t.Fatalf("update: %v", r)
	}
	if st, _ = store.GetStep(db, step); st.Title != "Bolt the uprights square" || len(st.Needs) != 0 || st.Body != "Hand tight first." {
		t.Fatalf("after update = %+v", st)
	}

	// move puts the bolting first
	if r, isErr = tool(t, h, "move_step", map[string]any{"step_id": step, "direction": "up"}); isErr {
		t.Fatalf("move: %v", r)
	}
	if steps, _ := store.Steps(db, asm); steps[0].ID != step {
		t.Fatalf("order after move: %d first", steps[0].ID)
	}

	// images: base64 through the tool, raw bytes through /mcp/images; the
	// type comes from the bytes
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	if r, isErr = tool(t, h, "attach_image", map[string]any{"step_id": step, "data_base64": base64.StdEncoding.EncodeToString(png), "caption": "front"}); isErr {
		t.Fatalf("attach: %v", r)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/images?step_id="+strconv.FormatInt(step, 10)+"&filename=p.png", bytes.NewReader(png)))
	if rec.Code != 200 {
		t.Fatalf("raw upload: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/images?step_id="+strconv.FormatInt(step, 10), strings.NewReader("not an image")))
	if rec.Code != 400 {
		t.Fatalf("non-image upload: %d", rec.Code)
	}
	if st, _ = store.GetStep(db, step); len(st.Images) != 2 || st.Images[0].Mime != "image/png" || st.Images[0].Caption != "front" {
		t.Fatalf("images = %+v", st.Images)
	}

	// get_assembly shows the manual the agent wrote
	g, _ := tool(t, h, "get_assembly", map[string]any{"id": asm})
	if steps := g["steps"].([]any); len(steps) != 2 || steps[0].(map[string]any)["images"].(float64) != 2 {
		t.Fatalf("get_assembly steps = %v", g["steps"])
	}

	if r, isErr = tool(t, h, "remove_step", map[string]any{"step_id": board}); isErr {
		t.Fatalf("remove: %v", r)
	}

	// the user's own manual is off limits, through every door
	own, err := store.AddStep(db, &store.Step{AssemblyID: ids["frame"], ItemType: "note", Title: "Mine"})
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]map[string]any{
		"add_step":     {"assembly_id": ids["frame"], "title": "x"},
		"update_step":  {"step_id": own, "title": "x"},
		"remove_step":  {"step_id": own},
		"move_step":    {"step_id": own, "direction": "down"},
		"attach_image": {"step_id": own, "data_base64": base64.StdEncoding.EncodeToString(png)},
	} {
		if r, isErr := tool(t, h, name, args); !isErr || !strings.Contains(r["error"].(string), "not a draft") {
			t.Errorf("%s on a user step: %v", name, r)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/images?step_id="+strconv.FormatInt(own, 10), bytes.NewReader(png)))
	if rec.Code != 400 {
		t.Errorf("raw upload to a user step: %d", rec.Code)
	}
	if st, _ := store.GetStep(db, own); st == nil || st.Title != "Mine" || len(st.Images) != 0 {
		t.Fatalf("user step changed: %+v", st)
	}
}

func TestMCPCloneAssembly(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	src := ids["carrier"]

	// give the source a manual: a slot step, a needs list and an image
	srcLines, _ := store.Lines(db, src)
	var partLine int64
	for _, l := range srcLines {
		if l.ItemType == "part" {
			partLine = l.ID
			break
		}
	}
	if partLine == 0 {
		p := ids["bolt"]
		if partLine, _ = store.AddLine(db, &store.Line{AssemblyID: src, ItemType: "part", PartID: &p, Qty: 3}); partLine == 0 {
			t.Fatal("no part line to need")
		}
	}
	slotStep, _ := store.AddStep(db, &store.Step{AssemblyID: src, ItemType: "slot", SlotID: &[]int64{ids["slot"]}[0], Title: "Fit the board"})
	noteStep, _ := store.AddStep(db, &store.Step{AssemblyID: src, ItemType: "note", Title: "Tighten", Body: "Hand tight."})
	if err := store.AddStepNeed(db, noteStep, partLine, nil); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	if _, err := store.AddImage(db, noteStep, "a.png", "image/png", append(png, 1), "front"); err != nil {
		t.Fatal(err)
	}

	r, isErr := tool(t, h, "clone_assembly", map[string]any{"source_assembly_id": src})
	if isErr {
		t.Fatalf("clone: %v", r)
	}
	dup := int64(r["id"].(float64))
	a, _ := store.GetAssembly(db, dup)
	if a == nil || !a.Draft || a.Name != "Carrier (draft)" {
		t.Fatalf("clone = %+v", a)
	}

	// lines: same shape, but new ids, and the slot line points at a copied slot
	gotLines, _ := store.Lines(db, dup)
	wantLines, _ := store.Lines(db, src)
	if len(gotLines) != len(wantLines) {
		t.Fatalf("lines %d vs %d", len(gotLines), len(wantLines))
	}
	for i := range gotLines {
		if gotLines[i].ID == wantLines[i].ID || gotLines[i].ItemType != wantLines[i].ItemType || gotLines[i].Qty != wantLines[i].Qty {
			t.Fatalf("line %d: %+v vs %+v", i, gotLines[i], wantLines[i])
		}
	}
	var newSlot int64
	for _, l := range gotLines {
		if l.ItemType == "slot" {
			newSlot = *l.SlotID
		}
	}
	if newSlot == 0 || newSlot == ids["slot"] {
		t.Fatalf("slot not copied: %d", newSlot)
	}
	opts, _ := store.OptionsForSlot(db, newSlot)
	if len(opts) != 2 || !opts[0].IsDefault {
		t.Fatalf("options not copied: %+v", opts)
	}

	// manual: steps, the slot step re-pointed at the copy, needs mapped, image copied
	steps, _ := store.Steps(db, dup)
	if len(steps) != 2 {
		t.Fatalf("steps = %d", len(steps))
	}
	var gotNote *store.Step
	for i := range steps {
		if steps[i].Title == "Tighten" {
			gotNote = &steps[i]
		}
		if steps[i].Title == "Fit the board" && (steps[i].SlotID == nil || *steps[i].SlotID != newSlot) {
			t.Fatalf("slot step not re-pointed: %+v", steps[i])
		}
	}
	if gotNote == nil || len(gotNote.Needs) != 1 || gotNote.Needs[0].LineID == partLine || gotNote.Needs[0].Qty != 3 {
		t.Fatalf("needs not mapped: %+v", gotNote)
	}
	if len(gotNote.Images) != 1 || gotNote.Images[0].Caption != "front" || gotNote.ID == slotStep || gotNote.ID == noteStep {
		t.Fatalf("images: %+v", gotNote.Images)
	}

	// the source is untouched and still not a draft
	srcAsm, _ := store.GetAssembly(db, src)
	if srcAsm.Draft {
		t.Fatal("clone un-drafted the source")
	}
	if steps, _ := store.Steps(db, src); len(steps) != 2 {
		t.Fatalf("source steps changed: %d", len(steps))
	}

	// the agent may edit the copy (it is a draft)...
	if r, isErr := tool(t, h, "update_step", map[string]any{"step_id": gotNote.ID, "body": "Tighten in a cross pattern."}); isErr {
		t.Fatalf("edit copy: %v", r)
	}
	// ...and the copy's slot is its own: removing the copy's slot step and
	// slot works, while the source slot and its step stay
	steps, _ = store.Steps(db, dup)
	for _, st := range steps {
		if st.SlotID != nil {
			if err := store.DeleteStep(db, st.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.DeleteSlot(db, newSlot); err != nil {
		t.Fatalf("delete copied slot: %v", err)
	}
	if sl, _ := store.GetSlot(db, ids["slot"]); sl == nil {
		t.Fatal("source slot gone")
	}

	// a clashing name is refused; an explicit name and description are kept
	if r, isErr := tool(t, h, "clone_assembly", map[string]any{"source_assembly_id": src, "name": "Carrier (draft)"}); !isErr {
		t.Fatalf("clash accepted: %v", r)
	}
	desc := "the 90% one"
	r, isErr = tool(t, h, "clone_assembly", map[string]any{"source_assembly_id": src, "name": "Carrier v2", "description": desc})
	if isErr {
		t.Fatalf("named clone: %v", r)
	}
	if a, _ := store.GetAssembly(db, int64(r["id"].(float64))); a.Name != "Carrier v2" || a.Description != desc || !a.Draft {
		t.Fatalf("named clone = %+v", a)
	}
	if r, isErr := tool(t, h, "clone_assembly", map[string]any{"source_assembly_id": 9999}); !isErr {
		t.Fatalf("cloned a missing assembly: %v", r)
	}
}

func TestMCPAttachDocument(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	d, _ := tool(t, h, "create_draft_assembly", map[string]any{"name": "Bracket"})
	asm := int64(d["id"].(float64))
	r, _ := tool(t, h, "add_step", map[string]any{"assembly_id": asm, "title": "Print the bracket", "body": "0.2 mm layers."})
	step := int64(r["step_id"].(float64))

	stl := []byte("solid x\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 10 0 0\nvertex 0 10 0\nendloop\nendfacet\nendsolid")
	r, isErr := tool(t, h, "attach_document", map[string]any{"step_id": step, "data_base64": base64.StdEncoding.EncodeToString(stl), "filename": "bracket.stl", "title": "Bracket model"})
	if isErr {
		t.Fatalf("attach: %v", r)
	}
	st, _ := store.GetStep(db, step)
	if st.ItemType != "document" || st.Title != "Bracket model" || st.Document == nil || st.Document.Mime != store.MimeSTL {
		t.Fatalf("step = %+v doc=%+v", st, st.Document)
	}
	// and the manual page renders it as a model, not as markup
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manuals/"+strconv.FormatInt(asm, 10), nil))
	if !strings.Contains(rec.Body.String(), "model-viewer") {
		t.Errorf("manual does not show the model")
	}

	// a second file replaces the first
	if r, isErr = tool(t, h, "attach_document", map[string]any{"step_id": step, "data_base64": base64.StdEncoding.EncodeToString(stl), "filename": "v2.stl"}); isErr {
		t.Fatalf("replace: %v", r)
	}
	if st, _ = store.GetStep(db, step); st.Document.Filename != "v2.stl" || st.Title != "Bracket model" {
		t.Fatalf("replace: %+v", st.Document)
	}

	// HTML that is not an iBOM, and garbage, are refused; the old file stays
	for _, bad := range []string{"<html><script>alert(1)</script></html>", "not a model"} {
		if r, isErr = tool(t, h, "attach_document", map[string]any{"step_id": step, "data_base64": base64.StdEncoding.EncodeToString([]byte(bad))}); !isErr {
			t.Fatalf("accepted %q: %v", bad, r)
		}
	}
	if st, _ = store.GetStep(db, step); st.Document == nil || st.Document.Filename != "v2.stl" {
		t.Fatalf("refused attach dropped the file: %+v", st.Document)
	}

	// raw bytes: a missing step and a file that is not a document are both 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/documents?step_id="+strconv.FormatInt(step, 10)+"&filename=r.stl", bytes.NewReader(stl)))
	if rec.Code != 200 {
		t.Fatalf("raw upload: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/documents?step_id="+strconv.FormatInt(step, 10), strings.NewReader("nope")))
	if rec.Code != 400 {
		t.Fatalf("garbage upload: %d", rec.Code)
	}

	// a variant step cannot carry a document; the user's own step is refused
	sl := ids["slot"]
	vstep, _ := store.AddStep(db, &store.Step{AssemblyID: asm, ItemType: "slot", SlotID: &sl, Title: "Pick a board"})
	if r, isErr = tool(t, h, "attach_document", map[string]any{"step_id": vstep, "data_base64": base64.StdEncoding.EncodeToString(stl)}); !isErr {
		t.Fatalf("variant step accepted a document: %v", r)
	}
	own, _ := store.AddStep(db, &store.Step{AssemblyID: ids["frame"], ItemType: "document", Title: "Mine"})
	for _, name := range []string{"attach_document"} {
		if r, isErr := tool(t, h, name, map[string]any{"step_id": own, "data_base64": base64.StdEncoding.EncodeToString(stl)}); !isErr || !strings.Contains(r["error"].(string), "not a draft") {
			t.Errorf("%s on a user step: %v", name, r)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/documents?step_id="+strconv.FormatInt(own, 10), bytes.NewReader(stl)))
	if rec.Code != 400 {
		t.Errorf("raw upload to a user step: %d", rec.Code)
	}
	if st, _ := store.GetStep(db, own); st.Document != nil || st.ItemType != "document" {
		t.Fatalf("user step changed: %+v", st)
	}
}

func TestMCPDraftTreeAndCleanup(t *testing.T) {
	srv, h, ids := newTestServer(t)
	db := srv.db
	mk := func(name string) int64 {
		d, isErr := tool(t, h, "create_draft_assembly", map[string]any{"name": name})
		if isErr {
			t.Fatal(d)
		}
		return int64(d["id"].(float64))
	}
	// a unit draft holding two sub-assembly drafts, as the flapper build did
	unit := mk("Unit")
	subA, subB := mk("Sub A"), mk("Sub B")
	for _, c := range []int64{subA, subB} {
		if r, isErr := tool(t, h, "add_subassembly", map[string]any{"assembly_id": unit, "child_assembly_id": c}); isErr {
			t.Fatal(r)
		}
	}
	// a child accepted on its own is not an error, and the unit still accepts
	// cleanly afterwards without un-accepting the child
	if rec := postAction(t, h, subB, "accept_draft"); rec.Code != http.StatusSeeOther {
		t.Fatalf("sub-draft accept: %d %s", rec.Code, rec.Body)
	}
	if rec := postAction(t, h, unit, "accept_draft"); rec.Code != http.StatusSeeOther {
		t.Fatalf("accept after a child was accepted: %d %s", rec.Code, rec.Body)
	}
	// nothing is left dangling: the unit's lines point at real assemblies
	for _, id := range []int64{unit, subA, subB} {
		if a, _ := store.GetAssembly(db, id); a == nil || a.Draft {
			t.Fatalf("assembly %d still a draft", id)
		}
	}

	// discard takes the tree too; parts made for the sub-drafts go with them
	unit = mk("Unit 2")
	sub := mk("Sub C")
	tool(t, h, "add_subassembly", map[string]any{"assembly_id": unit, "child_assembly_id": sub})
	r, _ := tool(t, h, "add_line", map[string]any{"assembly_id": sub,
		"new_part": map[string]any{"kind": "other", "name": "Sub C bracket"}})
	subPart := int64(r["part"].(map[string]any)["id"].(float64))
	if rec := postAction(t, h, unit, "discard_draft"); rec.Code != http.StatusSeeOther {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body)
	}
	for _, id := range []int64{unit, sub} {
		if a, _ := store.GetAssembly(db, id); a != nil {
			t.Fatalf("assembly %d survived discard", id)
		}
	}
	if p, _ := store.GetPart(db, subPart); p != nil {
		t.Fatal("sub-draft part survived discard")
	}

	// abandoned parts: listed as unused, and the agent can delete them itself
	asm := mk("Messy")
	r, _ = tool(t, h, "add_line", map[string]any{"assembly_id": asm,
		"new_part": map[string]any{"kind": "other", "name": "Wrong bracket"}})
	wrongPart := int64(r["part"].(map[string]any)["id"].(float64))
	wrongLine := int64(r["line_id"].(float64))
	r, _ = tool(t, h, "add_line", map[string]any{"assembly_id": asm,
		"new_part": map[string]any{"kind": "other", "name": "Right bracket"}})
	// a part still on a line cannot be deleted
	if r, isErr := tool(t, h, "delete_part", map[string]any{"part_id": wrongPart}); !isErr ||
		!strings.Contains(r["error"].(string), "used by") {
		t.Fatalf("deleted a part still in use: %v", r)
	}
	// a library part cannot be deleted either
	if r, isErr := tool(t, h, "delete_part", map[string]any{"part_id": ids["bolt"]}); !isErr ||
		!strings.Contains(r["error"].(string), "library part") {
		t.Fatalf("deleted a library part: %v", r)
	}
	tool(t, h, "remove_line", map[string]any{"line_id": wrongLine})
	// the page lists the now-unused part with a delete button
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assemblies/"+strconv.FormatInt(asm, 10), nil))
	for _, want := range []string{"Unused parts", "Wrong bracket", "delete_draft_part"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// the page's own delete button works, and the count drops
	form := url.Values{"_action": {"delete_draft_part"}, "part_id": {strconv.FormatInt(wrongPart, 10)}}
	req := httptest.NewRequest(http.MethodPost, "/assemblies/"+strconv.FormatInt(asm, 10), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("page delete: %d %s", rec.Code, rec.Body)
	}
	if p, _ := store.GetPart(db, wrongPart); p != nil {
		t.Fatal("page delete left the part")
	}
	// ...and the agent's tool does the same for the rest
	r, _ = tool(t, h, "add_line", map[string]any{"assembly_id": asm,
		"new_part": map[string]any{"kind": "other", "name": "Also wrong"}})
	alsoWrong := int64(r["part"].(map[string]any)["id"].(float64))
	tool(t, h, "remove_line", map[string]any{"line_id": int64(r["line_id"].(float64))})
	if r, isErr := tool(t, h, "delete_part", map[string]any{"part_id": alsoWrong}); isErr {
		t.Fatalf("agent delete: %v", r)
	}
	if p, _ := store.GetPart(db, alsoWrong); p != nil {
		t.Fatal("agent delete left the part")
	}
	if left, _ := store.OrphanDraftParts(db, []int64{asm}); len(left) != 0 {
		t.Fatalf("unused parts left: %+v", left)
	}

	// an image uploaded without a filename gets one from its mime
	step, _ := tool(t, h, "add_step", map[string]any{"assembly_id": asm, "title": "x"})
	sid := int64(step["step_id"].(float64))
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/images?step_id="+strconv.FormatInt(sid, 10), bytes.NewReader(png)))
	if rec.Code != 200 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	st, _ := store.GetStep(db, sid)
	if len(st.Images) != 1 || st.Images[0].Filename != "image.png" {
		t.Fatalf("filename = %+v", st.Images)
	}
}
