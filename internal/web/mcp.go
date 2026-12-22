package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cnf/mise/internal/naming"
	"github.com/cnf/mise/internal/store"
)

// /mcp is a Model Context Protocol endpoint (streamable HTTP, plain JSON
// replies, no sessions) for an external agent that builds assemblies. The
// agent reads the parts library and writes only to drafts: an assembly it
// creates is flagged draft and lands on the assembly page for the user to
// accept or discard. It cannot touch an assembly the user owns.

const mcpProtocol = "2025-06-18"

var mcpProtocols = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// no server-initiated stream
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST JSON-RPC to this endpoint", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + err.Error()}})
		return
	}
	if len(req.ID) == 0 {
		// a notification (notifications/initialized, cancelled): nothing to say
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	result, rerr := s.mcpDispatch(req)
	if rerr != nil {
		resp.Error = rerr
	} else {
		resp.Result = result
	}
	writeRPC(w, resp)
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) mcpDispatch(req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := mcpProtocol
		if mcpProtocols[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mise", "version": "1"},
			"instructions":    mcpInstructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpTools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "invalid params: " + err.Error()}
		}
		fn, ok := s.mcpHandlers()[p.Name]
		if !ok {
			return nil, &rpcError{-32602, "unknown tool: " + p.Name}
		}
		if len(p.Arguments) == 0 {
			p.Arguments = json.RawMessage("{}")
		}
		out, err := fn(p.Arguments)
		if err != nil {
			// a tool failure is a result the model reads, not a protocol error
			return toolResult(map[string]string{"error": err.Error()}, true), nil
		}
		return toolResult(out, false), nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

func toolResult(v any, isErr bool) map[string]any {
	raw, _ := json.MarshalIndent(v, "", " ")
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(raw)}},
		"isError": isErr,
	}
}

const mcpInstructions = `mise holds the user's parts library and assemblies (bills of materials). You turn what the user shows you (photos, a CAD assembly, a parts list, a built prototype) into a DRAFT assembly the user then reviews and accepts in mise. You can only write to drafts you created.

Work in this order: list_kinds once; search_parts for every item before creating anything (reuse a library part whenever it is the same thing; the search understands values, 100pF finds 0.1nF); create_draft_assembly; add_line per part; add_subassembly for a PCB or other existing assembly (boards come from the iBOM import, never retype their components). Create a new part only when no existing one fits: give its kind and fill that kind's template fields, which make its name. Say what you were unsure of in the line notes.

Then write the manual, which is where you help most: add_step per action, in build order (sub-assemblies first, as their own step with subassembly_id), each listing the lines it uses with how many. Titles are short verbs ("Fit the end stop"); bodies say how, which way round, which hole, what torque, what to check. Attach the user's photos to the step they show (filename and caption); send files with POST /mcp/images instead of base64.

Clean up after yourself before reporting back: if you replaced a part or a step, delete what you abandoned (remove_line, remove_step, delete_part). A part no line uses still becomes a library part when the user accepts, so leaving one behind is a mess the user has to sort out. When done, tell the user the review link.`

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func obj(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

var (
	tInt = map[string]any{"type": "integer"}
	tNum = map[string]any{"type": "number"}
	tStr = map[string]any{"type": "string"}
)

func desc(t map[string]any, d string) map[string]any {
	o := map[string]any{"description": d}
	for k, v := range t {
		o[k] = v
	}
	return o
}

var mcpTools = []toolDef{
	{"list_kinds", "Part kinds in the library, each with its naming template: the format (first line) and what each {field} holds. A new part's name is rendered from its kind's fields.",
		obj(map[string]any{})},
	{"search_parts", "Search the parts library by text or value (\"M4x20\", \"100nF\", \"2020 extrusion\"). A space also matches _ and -. Search before creating any part.",
		obj(map[string]any{
			"query": desc(tStr, "search text; empty lists everything (with kind, that whole kind)"),
			"kind":  desc(tStr, "only this kind"),
			"limit": desc(tInt, "max results, default 25"),
		})},
	{"list_assemblies", "All assemblies (including PCBs imported from iBOM) with id, name, line count and whether it is a draft.",
		obj(map[string]any{})},
	{"get_assembly", "One assembly: its lines (parts, sub-assemblies, variant slots with options) and its manual step titles.",
		obj(map[string]any{"id": tInt}, "id")},
	{"create_draft_assembly", "Create a new draft assembly for the user to review. Returns its id and the page the user reviews it on.",
		obj(map[string]any{"name": tStr, "description": tStr}, "name")},
	{"add_line", "Add a part line to one of your draft assemblies: an existing part (part_id) or a new part (new_part). Quantity is in the part's unit (pcs by default; cm/m/g for wire, filament...).",
		obj(map[string]any{
			"assembly_id": tInt,
			"part_id":     desc(tInt, "an existing part from search_parts"),
			"new_part": desc(obj(map[string]any{
				"kind":         desc(tStr, "one of list_kinds, or a new kind"),
				"fields":       desc(map[string]any{"type": "object", "additionalProperties": tStr}, "the kind's template fields; they render the name"),
				"name":         desc(tStr, "only when the kind has no template"),
				"description":  tStr,
				"unit":         desc(tStr, "pcs (default), cm, m, g, ..."),
				"mpn":          tStr,
				"manufacturer": tStr,
				"vendor_url":   tStr,
			}, "kind"), "a part not in the library yet"),
			"qty":   desc(tNum, "default 1"),
			"notes": desc(tStr, "where it goes, or what you were unsure of"),
		}, "assembly_id")},
	{"add_subassembly", "Add an existing assembly (a PCB, a sub-assembly) as a line of one of your draft assemblies.",
		obj(map[string]any{"assembly_id": tInt, "child_assembly_id": tInt, "qty": desc(tNum, "default 1"), "notes": tStr}, "assembly_id", "child_assembly_id")},
	{"remove_line", "Remove a line from one of your draft assemblies.",
		obj(map[string]any{"line_id": tInt}, "line_id")},
	{"add_step", "Append a step to the manual of one of your draft assemblies. One action per step; the body says how, in plain imperative sentences. needs lists the lines (line_id from get_assembly) the step uses, shown as \"you will need\". Give subassembly_id instead to make the step \"build this sub-assembly first\" (it must be a line of the draft).",
		obj(map[string]any{
			"assembly_id": tInt,
			"title":       tStr,
			"body":        desc(tStr, "the instruction text; may be several lines"),
			"needs": desc(map[string]any{"type": "array", "items": obj(map[string]any{
				"line_id": tInt,
				"qty":     desc(tNum, "how many this step uses; omit for all of the line"),
			}, "line_id")}, "the lines this step uses"),
			"subassembly_id": desc(tInt, "a step that builds this child assembly"),
		}, "assembly_id", "title")},
	{"update_step", "Change a step of one of your drafts. Only the fields you give change; needs, when given, replaces the step's list.",
		obj(map[string]any{
			"step_id": tInt,
			"title":   tStr,
			"body":    tStr,
			"needs": map[string]any{"type": "array", "items": obj(map[string]any{
				"line_id": tInt,
				"qty":     tNum,
			}, "line_id")},
		}, "step_id")},
	{"remove_step", "Delete a step (and its images) from one of your drafts.",
		obj(map[string]any{"step_id": tInt}, "step_id")},
	{"move_step", "Move a step of one of your drafts one place up or down.",
		obj(map[string]any{"step_id": tInt, "direction": map[string]any{"type": "string", "enum": []string{"up", "down"}}}, "step_id", "direction")},
	{"clone_assembly", "Copy an existing assembly into a new draft and return the copy's id: same lines, variant slots and options, and the same manual (steps, needs, images, documents). Use this when the user's prototype already exists in mise: copy it and change only the difference, instead of rebuilding the BOM and duplicating parts.",
		obj(map[string]any{
			"source_assembly_id": tInt,
			"name":               desc(tStr, "default \"<source> (draft)\""),
			"description":        desc(tStr, "default: the source's"),
		}, "source_assembly_id")},
	{"delete_part", "Delete a part you created for one of your drafts and then abandoned. Only a part still tied to a draft and used by no line and no option can be deleted, so this cannot remove a library part. Use it to clean up after a mistake (a part you replaced with a better one); remove_line first if a line still uses it.",
		obj(map[string]any{"part_id": tInt}, "part_id")},
	{"attach_document", "Attach a model or board layout to a step of one of your drafts, making it a document step shown in the manual: a glTF (.glb), STL or 3MF model, or an InteractiveHtmlBom export. For a file on disk do not inline it: POST the raw bytes to /mcp/documents?step_id=N on this server instead (curl --data-binary @part.stl). A step holds one; re-sending replaces it.",
		obj(map[string]any{
			"step_id":     tInt,
			"data_base64": tStr,
			"filename":    tStr,
			"title":       desc(tStr, "defaults to the file name"),
		}, "step_id", "data_base64")},
	{"attach_image", "Attach a small image (png, jpeg, gif, webp; base64) to a step of one of your drafts. For a photo or any file on disk, do not inline it: POST the raw bytes to /mcp/images?step_id=N&caption=... on this server instead (curl --data-binary @photo.jpg).",
		obj(map[string]any{
			"step_id":     tInt,
			"data_base64": tStr,
			"filename":    tStr,
			"caption":     desc(tStr, "what the image shows, or what to look at"),
		}, "step_id", "data_base64")},
}

type toolFn func(json.RawMessage) (any, error)

func (s *Server) mcpHandlers() map[string]toolFn {
	return map[string]toolFn{
		"list_kinds":            s.toolListKinds,
		"search_parts":          s.toolSearchParts,
		"list_assemblies":       s.toolListAssemblies,
		"get_assembly":          s.toolGetAssembly,
		"create_draft_assembly": s.toolCreateDraft,
		"add_line":              s.toolAddLine,
		"add_subassembly":       s.toolAddSub,
		"remove_line":           s.toolRemoveLine,
		"add_step":              s.toolAddStep,
		"update_step":           s.toolUpdateStep,
		"remove_step":           s.toolRemoveStep,
		"move_step":             s.toolMoveStep,
		"clone_assembly":        s.toolCloneAssembly,
		"delete_part":           s.toolDeletePart,
		"attach_document":       s.toolAttachDocument,
		"attach_image":          s.toolAttachImage,
	}
}

func decodeArgs(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

type toolPart struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description,omitempty"`
	Unit        string `json:"unit"`
	MPN         string `json:"mpn,omitempty"`
}

func asToolPart(p store.Part) toolPart {
	return toolPart{p.ID, p.Name, p.Kind, p.Description, p.Unit, p.MPN}
}

func (s *Server) toolListKinds(json.RawMessage) (any, error) {
	type kind struct {
		Kind     string            `json:"kind"`
		Parts    int               `json:"parts"`
		Template string            `json:"template,omitempty"`
		Fields   map[string]string `json:"fields,omitempty"`
	}
	counts := map[string]int{}
	parts, err := store.ListParts(s.db, "")
	if err != nil {
		return nil, err
	}
	for _, p := range parts {
		counts[p.Kind]++
	}
	var out []kind
	for _, k := range s.kinds() {
		tmpl, err := kindTemplate(s.db, k)
		if err != nil {
			return nil, err
		}
		kd := kind{Kind: k, Parts: counts[k]}
		if tmpl != "" {
			t := naming.ParseTemplate(tmpl)
			kd.Template = t.Format
			kd.Fields = map[string]string{}
			for _, f := range t.Fields() {
				kd.Fields[f] = t.Hint(f)
			}
		}
		out = append(out, kd)
	}
	return out, nil
}

func (s *Server) toolSearchParts(raw json.RawMessage) (any, error) {
	var a struct {
		Query string `json:"query"`
		Kind  string `json:"kind"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 25
	}
	parts, err := store.ListParts(s.db, a.Query)
	if err != nil {
		return nil, err
	}
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	out := []toolPart{}
	total := 0
	for _, p := range parts {
		if kind != "" && p.Kind != kind {
			continue
		}
		total++
		if len(out) < a.Limit {
			out = append(out, asToolPart(p))
		}
	}
	return map[string]any{"parts": out, "total": total}, nil
}

func (s *Server) toolListAssemblies(json.RawMessage) (any, error) {
	asms, err := store.ListAssemblies(s.db)
	if err != nil {
		return nil, err
	}
	type row struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Lines       int    `json:"lines"`
		Draft       bool   `json:"draft,omitempty"`
	}
	out := []row{}
	for _, a := range asms {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM assembly_line WHERE assembly_id=?`, a.ID).Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, row{a.ID, a.Name, a.Description, n, a.Draft})
	}
	return out, nil
}

func (s *Server) toolGetAssembly(raw json.RawMessage) (any, error) {
	var a struct {
		ID int64 `json:"id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	asm, err := store.GetAssembly(s.db, a.ID)
	if err != nil {
		return nil, err
	}
	if asm == nil {
		return nil, fmt.Errorf("no assembly %d", a.ID)
	}
	ls, err := store.Lines(s.db, a.ID)
	if err != nil {
		return nil, err
	}
	type option struct {
		Label   string  `json:"label"`
		Target  string  `json:"target"`
		Qty     float64 `json:"qty"`
		Default bool    `json:"default,omitempty"`
	}
	type line struct {
		ID      int64    `json:"id"`
		Type    string   `json:"type"`
		Name    string   `json:"name"`
		PartID  *int64   `json:"part_id,omitempty"`
		ChildID *int64   `json:"child_assembly_id,omitempty"`
		Qty     float64  `json:"qty"`
		Unit    string   `json:"unit,omitempty"`
		DNP     bool     `json:"dnp,omitempty"`
		Notes   string   `json:"notes,omitempty"`
		Options []option `json:"options,omitempty"`
	}
	lines := []line{}
	for _, l := range ls {
		ln := line{ID: l.ID, Type: l.ItemType, Name: l.Name(), PartID: l.PartID, ChildID: l.ChildAssemblyID, Qty: l.Qty, DNP: l.DNP, Notes: l.Notes}
		if l.ItemType == "part" {
			ln.Unit = l.PartUnit
		}
		for _, o := range l.Options {
			ln.Options = append(ln.Options, option{o.Label, o.TargetName(), o.Qty, o.IsDefault})
		}
		lines = append(lines, ln)
	}
	steps, err := store.Steps(s.db, a.ID)
	if err != nil {
		return nil, err
	}
	type need struct {
		LineID int64   `json:"line_id"`
		Name   string  `json:"name"`
		Qty    float64 `json:"qty"`
	}
	type step struct {
		ID            int64  `json:"id"`
		Title         string `json:"title"`
		Body          string `json:"body,omitempty"`
		Type          string `json:"type"`
		Subassembly   string `json:"subassembly,omitempty"`
		Needs         []need `json:"needs,omitempty"`
		Images        int    `json:"images,omitempty"`
		HasAttachment bool   `json:"has_attachment,omitempty"`
	}
	out := []step{}
	for _, st := range steps {
		sp := step{ID: st.ID, Title: st.Title, Body: st.Body, Type: st.ItemType, Subassembly: st.ChildName,
			Images: len(st.Images), HasAttachment: st.Document != nil}
		for _, n := range st.Needs {
			sp.Needs = append(sp.Needs, need{n.LineID, n.Name, n.Qty})
		}
		out = append(out, sp)
	}
	return map[string]any{
		"id": asm.ID, "name": asm.Name, "description": asm.Description, "draft": asm.Draft,
		"lines": lines, "steps": out,
	}, nil
}

func (s *Server) toolCreateDraft(raw json.RawMessage) (any, error) {
	var a struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return nil, errors.New("name required")
	}
	id, err := store.UpsertAssembly(s.db, &store.Assembly{Name: a.Name, Description: a.Description, Draft: true})
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("an assembly is already called %q; pick another name", a.Name)
		}
		return nil, err
	}
	return map[string]any{"id": id, "review": fmt.Sprintf("%s/assemblies/%d", s.base, id)}, nil
}

// draftAssembly loads id and refuses anything that is not a draft: the agent
// never edits the user's own assemblies.
func (s *Server) draftAssembly(id int64) (*store.Assembly, error) {
	a, err := store.GetAssembly(s.db, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fmt.Errorf("no assembly %d", id)
	}
	if !a.Draft {
		return nil, fmt.Errorf("assembly %d (%s) is not a draft; you can only change drafts you created", id, a.Name)
	}
	return a, nil
}

type newPartArgs struct {
	Kind         string            `json:"kind"`
	Fields       map[string]string `json:"fields"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Unit         string            `json:"unit"`
	MPN          string            `json:"mpn"`
	Manufacturer string            `json:"manufacturer"`
	VendorURL    string            `json:"vendor_url"`
}

func (s *Server) toolAddLine(raw json.RawMessage) (any, error) {
	var a struct {
		AssemblyID int64        `json:"assembly_id"`
		PartID     *int64       `json:"part_id"`
		NewPart    *newPartArgs `json:"new_part"`
		Qty        *float64     `json:"qty"`
		Notes      string       `json:"notes"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if _, err := s.draftAssembly(a.AssemblyID); err != nil {
		return nil, err
	}
	if (a.PartID == nil) == (a.NewPart == nil) {
		return nil, errors.New("give exactly one of part_id or new_part")
	}
	qty := 1.0
	if a.Qty != nil {
		if *a.Qty <= 0 {
			return nil, errors.New("qty must be positive")
		}
		qty = *a.Qty
	}
	out := map[string]any{}
	pid := a.PartID
	if pid != nil {
		p, err := store.GetPart(s.db, *pid)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, fmt.Errorf("no part %d", *pid)
		}
		out["part"] = asToolPart(*p)
	} else {
		p, err := s.createDraftPart(a.AssemblyID, a.NewPart)
		if err != nil {
			return nil, err
		}
		pid = &p.ID
		out["part"] = asToolPart(*p)
		out["created"] = true
	}
	lid, err := store.AddLine(s.db, &store.Line{AssemblyID: a.AssemblyID, ItemType: "part", PartID: pid, Qty: qty, Notes: a.Notes})
	if err != nil {
		return nil, err
	}
	out["line_id"] = lid
	return out, nil
}

// createDraftPart makes a new part for draft asmID. Its name is rendered from
// the kind's template and the agent's fields, which are stored as the
// assistant's answer, so the part goes through the naming review like any
// other. A name the library already has is refused with that part's id: the
// agent should have reused it.
func (s *Server) createDraftPart(asmID int64, np *newPartArgs) (*store.Part, error) {
	kind := normKind(np.Kind)
	tmplText, err := kindTemplate(s.db, kind)
	if err != nil {
		return nil, err
	}
	vals := naming.Values{}
	for k, v := range np.Fields {
		if v = strings.TrimSpace(v); v != "" {
			vals[k] = v
		}
	}
	name := strings.TrimSpace(np.Name)
	var fieldsJSON string
	if tmplText != "" {
		t := naming.ParseTemplate(tmplText)
		known := map[string]bool{}
		for _, f := range t.Fields() {
			known[f] = true
		}
		for k := range vals {
			if !known[k] {
				return nil, fmt.Errorf("kind %q has no field %q; its fields are %v", kind, k, t.Fields())
			}
		}
		if r := t.Render(vals); r != "" {
			name = r
		}
		if name == "" {
			return nil, fmt.Errorf("fill the fields of kind %q (%v); they make the name", kind, t.Fields())
		}
		raw, _ := json.Marshal(vals)
		fieldsJSON = string(raw)
	} else if len(vals) > 0 && name == "" {
		return nil, fmt.Errorf("kind %q has no naming template; give a name", kind)
	}
	if name == "" {
		return nil, errors.New("new_part needs a name or template fields")
	}
	existing, err := store.ListParts(s.db, name)
	if err != nil {
		return nil, err
	}
	for _, p := range existing {
		if strings.EqualFold(p.Name, name) {
			return nil, fmt.Errorf("the library already has %q (part_id %d, kind %s); use part_id", p.Name, p.ID, p.Kind)
		}
	}
	p := &store.Part{
		Name: name, Kind: kind, Description: np.Description, Unit: np.Unit,
		MPN: np.MPN, Manufacturer: np.Manufacturer, VendorURL: np.VendorURL,
	}
	id, err := store.AddDraftPart(s.db, asmID, p)
	if err != nil {
		return nil, err
	}
	p.ID = id
	if fieldsJSON != "" {
		if err := store.SetPartFields(s.db, id, store.PartFields{
			Fields: fieldsJSON, Note: "from the agent", Prompt: naming.AnswerVersion(tmplText),
		}); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (s *Server) toolAddSub(raw json.RawMessage) (any, error) {
	var a struct {
		AssemblyID int64    `json:"assembly_id"`
		ChildID    int64    `json:"child_assembly_id"`
		Qty        *float64 `json:"qty"`
		Notes      string   `json:"notes"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if _, err := s.draftAssembly(a.AssemblyID); err != nil {
		return nil, err
	}
	child, err := store.GetAssembly(s.db, a.ChildID)
	if err != nil {
		return nil, err
	}
	if child == nil {
		return nil, fmt.Errorf("no assembly %d", a.ChildID)
	}
	if a.ChildID == a.AssemblyID {
		return nil, errors.New("cannot add an assembly to itself")
	}
	if err := store.WouldCycle(s.db, a.AssemblyID, a.ChildID); err != nil {
		return nil, err
	}
	qty := 1.0
	if a.Qty != nil {
		if *a.Qty <= 0 {
			return nil, errors.New("qty must be positive")
		}
		qty = *a.Qty
	}
	lid, err := store.AddLine(s.db, &store.Line{AssemblyID: a.AssemblyID, ItemType: "assembly", ChildAssemblyID: &a.ChildID, Qty: qty, Notes: a.Notes})
	if err != nil {
		return nil, err
	}
	return map[string]any{"line_id": lid, "child": child.Name}, nil
}

func (s *Server) toolRemoveLine(raw json.RawMessage) (any, error) {
	var a struct {
		LineID int64 `json:"line_id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	var asmID int64
	if err := s.db.QueryRow(`SELECT assembly_id FROM assembly_line WHERE id=?`, a.LineID).Scan(&asmID); err != nil {
		return nil, fmt.Errorf("no line %d", a.LineID)
	}
	if _, err := s.draftAssembly(asmID); err != nil {
		return nil, err
	}
	if err := store.DeleteLine(s.db, a.LineID); err != nil {
		return nil, err
	}
	return map[string]any{"removed": a.LineID}, nil
}

func (s *Server) toolCloneAssembly(raw json.RawMessage) (any, error) {
	var a struct {
		SourceID    int64   `json:"source_assembly_id"`
		Name        string  `json:"name"`
		Description *string `json:"description"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	src, err := store.GetAssembly(s.db, a.SourceID)
	if err != nil {
		return nil, err
	}
	if src == nil {
		return nil, fmt.Errorf("no assembly %d", a.SourceID)
	}
	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = src.Name + " (draft)"
	}
	// the copy is a draft the agent may edit; the user's original is untouched
	if same, err := store.ListAssemblies(s.db); err == nil {
		for _, o := range same {
			if strings.EqualFold(o.Name, name) {
				return nil, fmt.Errorf("an assembly is already called %q; pick another name", name)
			}
		}
	} else {
		return nil, err
	}
	id, err := store.CloneAssembly(s.db, a.SourceID, name)
	if err != nil {
		return nil, err
	}
	if a.Description != nil {
		if _, err := s.db.Exec(`UPDATE assembly SET description=?,updated_at=datetime('now') WHERE id=?`, *a.Description, id); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": id, "from": a.SourceID, "review": fmt.Sprintf("%s/assemblies/%d", s.base, id)}, nil
}

// ---------- manual (phase 2) ----------

type stepNeedArg struct {
	LineID int64    `json:"line_id"`
	Qty    *float64 `json:"qty"`
}

// draftStep loads a step and refuses it unless its assembly is a draft.
func (s *Server) draftStep(id int64) (*store.Step, error) {
	st, err := store.GetStep(s.db, id)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("no step %d", id)
	}
	if _, err := s.draftAssembly(st.AssemblyID); err != nil {
		return nil, err
	}
	return st, nil
}

// setNeeds replaces a step's "you will need" list. Each line must belong to
// the step's assembly (store.AddStepNeed refuses the rest).
func (s *Server) setNeeds(st *store.Step, needs []stepNeedArg) error {
	for _, n := range st.Needs {
		if err := store.RemoveStepNeed(s.db, st.ID, n.LineID); err != nil {
			return err
		}
	}
	for _, n := range needs {
		if err := store.AddStepNeed(s.db, st.ID, n.LineID, n.Qty); err != nil {
			return fmt.Errorf("line %d: %w", n.LineID, err)
		}
	}
	return nil
}

func (s *Server) toolAddStep(raw json.RawMessage) (any, error) {
	var a struct {
		AssemblyID    int64         `json:"assembly_id"`
		Title         string        `json:"title"`
		Body          string        `json:"body"`
		Needs         []stepNeedArg `json:"needs"`
		SubassemblyID *int64        `json:"subassembly_id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if _, err := s.draftAssembly(a.AssemblyID); err != nil {
		return nil, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if a.Title == "" {
		return nil, errors.New("title required")
	}
	st := &store.Step{AssemblyID: a.AssemblyID, ItemType: "note", Title: a.Title, Body: a.Body}
	if a.SubassemblyID != nil {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM assembly_line WHERE assembly_id=? AND item_type='assembly' AND child_assembly_id=?`,
			a.AssemblyID, *a.SubassemblyID).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("assembly %d is not a line of this draft; add_subassembly first", *a.SubassemblyID)
		}
		if err := wouldCycleManual(s.db, a.AssemblyID, *a.SubassemblyID); err != nil {
			return nil, err
		}
		st.ItemType = "assembly"
		st.ChildAssemblyID = a.SubassemblyID
	}
	id, err := store.AddStep(s.db, st)
	if err != nil {
		return nil, err
	}
	st.ID = id
	if err := s.setNeeds(st, a.Needs); err != nil {
		// a step with a wrong list is worse than none: the agent retries whole
		_ = store.DeleteStep(s.db, id)
		return nil, err
	}
	return map[string]any{"step_id": id, "manual": fmt.Sprintf("%s/manuals/%d", s.base, a.AssemblyID)}, nil
}

func (s *Server) toolUpdateStep(raw json.RawMessage) (any, error) {
	var a struct {
		StepID int64          `json:"step_id"`
		Title  *string        `json:"title"`
		Body   *string        `json:"body"`
		Needs  *[]stepNeedArg `json:"needs"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	st, err := s.draftStep(a.StepID)
	if err != nil {
		return nil, err
	}
	if a.Title != nil {
		if strings.TrimSpace(*a.Title) == "" {
			return nil, errors.New("title cannot be empty")
		}
		st.Title = strings.TrimSpace(*a.Title)
	}
	if a.Body != nil {
		st.Body = *a.Body
	}
	if a.Needs != nil {
		// check every line before touching the list, so a bad id leaves it intact
		for _, n := range *a.Needs {
			var asm int64
			var have float64
			var kind string
			if err := s.db.QueryRow(`SELECT assembly_id,qty,item_type FROM assembly_line WHERE id=?`, n.LineID).Scan(&asm, &have, &kind); err != nil || asm != st.AssemblyID {
				return nil, fmt.Errorf("line %d is not part of this step's assembly", n.LineID)
			}
			if n.Qty != nil && (*n.Qty <= 0 || (kind != "slot" && *n.Qty > have)) {
				return nil, fmt.Errorf("line %d: quantity must be above zero and at most %g", n.LineID, have)
			}
		}
		if err := s.setNeeds(st, *a.Needs); err != nil {
			return nil, err
		}
	}
	if err := store.UpdateStep(s.db, st); err != nil {
		return nil, err
	}
	return map[string]any{"step_id": st.ID}, nil
}

func (s *Server) toolRemoveStep(raw json.RawMessage) (any, error) {
	var a struct {
		StepID int64 `json:"step_id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if _, err := s.draftStep(a.StepID); err != nil {
		return nil, err
	}
	if err := store.DeleteStep(s.db, a.StepID); err != nil {
		return nil, err
	}
	return map[string]any{"removed": a.StepID}, nil
}

func (s *Server) toolMoveStep(raw json.RawMessage) (any, error) {
	var a struct {
		StepID    int64  `json:"step_id"`
		Direction string `json:"direction"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if _, err := s.draftStep(a.StepID); err != nil {
		return nil, err
	}
	dir := 0
	switch a.Direction {
	case "up":
		dir = -1
	case "down":
		dir = 1
	default:
		return nil, errors.New(`direction is "up" or "down"`)
	}
	if err := store.MoveStep(s.db, a.StepID, dir); err != nil {
		return nil, err
	}
	return map[string]any{"step_id": a.StepID}, nil
}

func (s *Server) toolAttachImage(raw json.RawMessage) (any, error) {
	var a struct {
		StepID   int64  `json:"step_id"`
		Data     string `json:"data_base64"`
		Filename string `json:"filename"`
		Caption  string `json:"caption"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Data))
	if err != nil {
		return nil, fmt.Errorf("data_base64: %w", err)
	}
	return s.attachImage(a.StepID, a.Filename, a.Caption, data)
}

func (s *Server) toolDeletePart(raw json.RawMessage) (any, error) {
	var a struct {
		PartID int64 `json:"part_id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if err := store.DeleteDraftPart(s.db, a.PartID); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": a.PartID}, nil
}

// attachImage stores an image on a draft's step. The type comes from the
// bytes, not from what the agent claims.
func (s *Server) attachImage(stepID int64, filename, caption string, data []byte) (map[string]any, error) {
	if _, err := s.draftStep(stepID); err != nil {
		return nil, err
	}
	mime := http.DetectContentType(data)
	if filename == "" {
		filename = "image" + imageExt(mime)
	}
	id, err := store.AddImage(s.db, stepID, filename, mime, data, caption)
	if err != nil {
		return nil, err
	}
	return map[string]any{"image_id": id, "step_id": stepID}, nil
}

func (s *Server) toolAttachDocument(raw json.RawMessage) (any, error) {
	var a struct {
		StepID   int64  `json:"step_id"`
		Data     string `json:"data_base64"`
		Filename string `json:"filename"`
		Title    string `json:"title"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Data))
	if err != nil {
		return nil, fmt.Errorf("data_base64: %w", err)
	}
	return s.attachDocument(a.StepID, a.Filename, a.Title, data)
}

// attachDocument stores a model or board layout on a document step of a draft.
// A step that is not a document step is turned into one: that is what the
// manual needs to show the asset, and creating the step is what the agent
// meant anyway. The file is identified by its content (store.SniffDocument),
// so a .stl that is really HTML is refused rather than stored as markup.
func (s *Server) attachDocument(stepID int64, filename, title string, data []byte) (map[string]any, error) {
	st, err := s.draftStep(stepID)
	if err != nil {
		return nil, err
	}
	if st.ItemType != "document" {
		if st.ItemType == "slot" {
			return nil, errors.New("a variant step cannot carry a document; use a separate step")
		}
		if _, err := s.db.Exec(`UPDATE manual_step SET item_type='document' WHERE id=?`, stepID); err != nil {
			return nil, err
		}
	}
	if filename == "" {
		filename = "document"
	}
	id, err := store.AddDocument(s.db, stepID, filename, data)
	if err != nil {
		return nil, err
	}
	if t := strings.TrimSpace(title); t != "" {
		if _, err := s.db.Exec(`UPDATE manual_step SET title=?,updated_at=datetime('now') WHERE id=?`, t, stepID); err != nil {
			return nil, err
		}
	}
	return map[string]any{"document_id": id, "step_id": stepID}, nil
}

// mcpDocument takes raw document bytes (POST /mcp/documents?step_id=N), so a
// model on disk does not have to travel through the model's context as base64.
func (s *Server) mcpDocument(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST the file bytes", http.StatusMethodNotAllowed)
		return
	}
	stepID := parseOptInt(r.URL.Query().Get("step_id"))
	if stepID == nil {
		http.Error(w, "step_id required", 400)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, store.MaxDocumentBytes+1))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	out, err := s.attachDocument(*stepID, r.URL.Query().Get("filename"), r.URL.Query().Get("title"), data)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// imageExt is the file extension for an image mime, so an upload that came
// without a filename is still called something you can save.
func imageExt(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	}
	return ".jpg"
}

// mcpImage takes a raw image body (POST /mcp/images?step_id=N&caption=...),
// so an agent can send a photo from disk without base64 in its context.
func (s *Server) mcpImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST the image bytes", http.StatusMethodNotAllowed)
		return
	}
	stepID := parseOptInt(r.URL.Query().Get("step_id"))
	if stepID == nil {
		http.Error(w, "step_id required", 400)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, store.MaxImageBytes+1))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	out, err := s.attachImage(*stepID, r.URL.Query().Get("filename"), r.URL.Query().Get("caption"), data)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
