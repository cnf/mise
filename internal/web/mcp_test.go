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
