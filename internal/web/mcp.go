package web

import (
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

Work in this order: list_kinds once; search_parts for every item before creating anything (reuse a library part whenever it is the same thing; the search understands values, 100pF finds 0.1nF); create_draft_assembly; add_line per part; add_subassembly for a PCB or other existing assembly (boards come from the iBOM import, never retype their components). Create a new part only when no existing one fits: give its kind and fill that kind's template fields, which make its name. Say what you were unsure of in the line notes.`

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
	titles := []string{}
	for _, st := range steps {
		titles = append(titles, st.Title)
	}
	return map[string]any{
		"id": asm.ID, "name": asm.Name, "description": asm.Description, "draft": asm.Draft,
		"lines": lines, "steps": titles,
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
	return map[string]any{"id": id, "review": fmt.Sprintf("/assemblies/%d", id)}, nil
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
