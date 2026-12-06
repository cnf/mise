package naming

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// PromptVersion identifies the assistant's built-in instructions: a short hash
// of the system prompt. AnswerVersion adds the kind's template to it, and is
// what is stored with each answer, so editing either marks answers as stale.
var PromptVersion = func() string {
	sum := sha256.Sum256([]byte(assistSystem + electronicRules))
	return hex.EncodeToString(sum[:4])
}()

// AnswerVersion is PromptVersion for a given template text.
func AnswerVersion(templateText string) string {
	sum := sha256.Sum256([]byte(templateText))
	return PromptVersion + "-" + hex.EncodeToString(sum[:3])
}

// AskInput is one part as the assistant sees it: what the part record holds,
// what the board said (if it came from one), and what the rules made of it.
type AskInput struct {
	ID           int64    `json:"id"`
	Name         string   `json:"current_name"`
	Kind         string   `json:"kind"`
	Description  string   `json:"description,omitempty"`
	MPN          string   `json:"mpn,omitempty"`
	Manufacturer string   `json:"manufacturer,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	Refs         []string `json:"refs,omitempty"`
	Value        string   `json:"board_value,omitempty"`
	Footprint    string   `json:"footprint,omitempty"`
	Rules        Values   `json:"rule_fields,omitempty"`
}

// Suggestion is the assistant's reading of one part.
type Suggestion struct {
	ID     int64
	Fields Values
	Note   string
}

// AskKind is what the assistant is told about the kind being named: its
// template, names the user accepted, and the values already in use per
// field, so its spelling follows the user's own.
type AskKind struct {
	Template Template
	Text     string // the stored template text, for AnswerVersion
	Examples []string
	InUse    map[string][]string
}

// Asker is the one call the assistant needs; llm.Client satisfies it.
type Asker interface {
	JSON(ctx context.Context, system, user, schemaName string, schema any) (string, error)
}

const assistSystem = `You fill in the naming fields of parts in a parts library (electronic, mechanical, anything). A part's name is rendered from its kind's template; you only fill the template's fields, never the name.
You get the kind's name template, a hint per field, and the parts as JSON.
Rules:
- Use only facts present in the input (current name, description, mpn, manufacturer, notes, board data). When a field's fact is not there, leave it "". Never guess a number.
- Follow each field's hint for what goes in it and how it is written.
- Reuse the spelling of a value already in use for that field when it means the same thing ("PanHead", not "pan head").
- Match the style of the names the user already accepted.
- Never put the same text in two fields.
- Footprint or packaging variants of one physical part must produce identical fields.
- When rule fields are given, prefer them; change a field only when it is wrong or unreadable.
- note: one short sentence on what you changed or could not find, or "" when there is nothing to say.

Answer with JSON only: no code fence, no text before or after. Exactly this shape, one entry per part you were given, every field present (use "" when empty):
{"parts":[{"id":35,"fields":{"<field>":"<value>"},"note":""}]}`

// electronicRules is added for parts imported from a board.
const electronicRules = `
For parts imported from a board (they have refs, board_value, footprint):
- prefix: keep the rules' prefix unless it is clearly wrong. LEDs (including smart LEDs like WS2812) are always "LED", even though the schematic numbers them D1, D2: that is deliberate, do not change it to D.
- Board values like GND, +5V, 3V3, Boot, RST, UART, I2C, SDA are net or function labels on the PCB. They say nothing about the part: never put them in any field.
- Holders and sockets (fuse holder, battery holder, IC socket) hold another part. The board value ("Fuse 5A") describes what goes in them, not the holder: value and rating are "". The footprint is what identifies a holder, so keep its type and model words in package: "Fuseholder Blade Mini Keystone 3568", never just "Keystone 3568".
- When the record's mpn is a more specific version of the board value (board "ESP32-S3-WROOM-1", record "ESP32-S3-WROOM-1U-N16R8"), use the record's: the suffix is the exact variant.
- When the footprint is just the part's own name (a module or bespoke footprint), package is "": repeating the part number says nothing.`

// schemaFor is the answer schema for a template's fields.
func schemaFor(fields []string) map[string]any {
	props := map[string]any{}
	for _, f := range fields {
		props[f] = map[string]any{"type": "string"}
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"parts": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id": map[string]any{"type": "integer"},
						"fields": map[string]any{
							"type": "object", "properties": props,
							"required": fields, "additionalProperties": false,
						},
						"note": map[string]any{"type": "string"},
					},
					"required":             []string{"id", "fields", "note"},
					"additionalProperties": false,
				},
			},
		},
		"required":             []string{"parts"},
		"additionalProperties": false,
	}
}

// Ask sends parts to the assistant in batches, several at once, and hands each
// batch's suggestions to save as it arrives, so a slow or failing batch does
// not hold back the others. Answers for ids that were not asked are dropped.
// It returns how many parts got an answer and the first error, if any.
func Ask(ctx context.Context, a Asker, k AskKind, parts []AskInput, save func(map[int64]Suggestion) error) (int, error) {
	const (
		batch   = 5 // short answers: each one comes back in seconds
		workers = 4
	)
	asked := map[int64]bool{}
	for _, p := range parts {
		asked[p.ID] = true
	}
	var (
		mu       sync.Mutex
		answered int
		firstErr error
		wg       sync.WaitGroup
		jobs     = make(chan []AskInput)
	)
	fail := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for chunk := range jobs {
				got, err := askBatch(ctx, a, k, chunk, asked)
				if err != nil {
					fail(err)
					continue
				}
				mu.Lock()
				err = save(got)
				answered += len(got)
				mu.Unlock()
				if err != nil {
					fail(err)
				}
			}
		}()
	}
	for start := 0; start < len(parts); start += batch {
		jobs <- parts[start:min(start+batch, len(parts))]
	}
	close(jobs)
	wg.Wait()
	return answered, firstErr
}

func askBatch(ctx context.Context, a Asker, k AskKind, chunk []AskInput, asked map[int64]bool) (map[int64]Suggestion, error) {
	in, err := json.Marshal(chunk)
	if err != nil {
		return nil, err
	}
	fields := k.Template.Fields()
	system := assistSystem
	for _, p := range chunk {
		if p.Footprint != "" {
			system += electronicRules
			break
		}
	}
	var user strings.Builder
	fmt.Fprintf(&user, "Name template: %s\nFields:\n", k.Template.Format)
	for _, f := range fields {
		fmt.Fprintf(&user, "- %s: %s", f, orNone(k.Template.Hint(f)))
		if vs := k.InUse[f]; len(vs) > 0 {
			fmt.Fprintf(&user, " (in use: %s)", strings.Join(vs, ", "))
		}
		user.WriteString("\n")
	}
	if len(k.Examples) > 0 {
		fmt.Fprintf(&user, "Names the user already accepted (match their style):\n- %s\n", strings.Join(k.Examples, "\n- "))
	}
	fmt.Fprintf(&user, "Parts:\n%s\n", in)
	raw, err := a.JSON(ctx, system, user.String(), "part_fields", schemaFor(fields))
	if err != nil {
		return nil, err
	}
	got, err := decodeSuggestions(raw, fields)
	if err != nil {
		return nil, fmt.Errorf("assistant answer is not the expected JSON (%v): %.120q", err, raw)
	}
	out := map[int64]Suggestion{}
	for _, s := range got {
		if asked[s.ID] {
			s.Fields = tidy(s.Fields)
			s.Note = strings.TrimSpace(s.Note)
			out[s.ID] = s
		}
	}
	return out, nil
}

func orNone(s string) string {
	if s == "" {
		return "(no hint; go by the field name)"
	}
	return s
}

// decodeSuggestions reads the answer in the shape asked for, {"parts":[{id,
// fields:{...}, note}]}, and in the shapes models fall back to when an
// endpoint ignores the schema: a bare array, and fields written flat on the
// item ({id, <field>: ..., note}). Chatter around the JSON is dropped. Only
// the template's fields are kept.
func decodeSuggestions(raw string, fields []string) ([]Suggestion, error) {
	start := strings.IndexAny(raw, "[{")
	if start < 0 {
		return nil, fmt.Errorf("no JSON in the reply")
	}
	var items []map[string]json.RawMessage
	if raw[start] == '[' {
		end := strings.LastIndex(raw, "]")
		if end < start {
			return nil, fmt.Errorf("unterminated array")
		}
		if err := json.Unmarshal([]byte(raw[start:end+1]), &items); err != nil {
			return nil, err
		}
	} else {
		end := strings.LastIndex(raw, "}")
		if end < start {
			return nil, fmt.Errorf("unterminated object")
		}
		var resp struct {
			Parts []map[string]json.RawMessage `json:"parts"`
		}
		if err := json.Unmarshal([]byte(raw[start:end+1]), &resp); err != nil {
			return nil, err
		}
		items = resp.Parts
	}
	str := func(m json.RawMessage) string {
		var s string
		if json.Unmarshal(m, &s) == nil {
			return s
		}
		var n json.Number
		if json.Unmarshal(m, &n) == nil {
			return n.String()
		}
		return ""
	}
	out := make([]Suggestion, 0, len(items))
	for _, it := range items {
		var s Suggestion
		if json.Unmarshal(it["id"], &s.ID) != nil {
			continue
		}
		s.Note = str(it["note"])
		src := it
		if nested, ok := it["fields"]; ok {
			var m map[string]json.RawMessage
			if json.Unmarshal(nested, &m) == nil {
				src = m
			}
		}
		s.Fields = Values{}
		for _, f := range fields {
			if v, ok := src[f]; ok {
				s.Fields[f] = str(v)
			}
		}
		out = append(out, s)
	}
	return out, nil
}

func tidy(v Values) Values {
	out := Values{}
	for k, x := range v {
		x = strings.Join(strings.Fields(x), " ")
		if k == "prefix" {
			x = strings.ToUpper(x)
		}
		out[k] = x
	}
	return out
}
