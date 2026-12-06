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

// PromptVersion identifies the assistant's current instructions: a short hash
// of the system prompt and answer schema. Stored with each answer, it shows
// which answers came from older instructions; any edit to either changes it.
var PromptVersion = func() string {
	schema, _ := json.Marshal(assistSchema)
	sum := sha256.Sum256(append([]byte(assistSystem), schema...))
	return hex.EncodeToString(sum[:4])
}()

// AskInput is one part as the assistant sees it: what the board said, what
// the part record holds, and what the rules made of it.
type AskInput struct {
	ID           int64    `json:"id"`
	Name         string   `json:"current_name"`
	Refs         []string `json:"refs"`
	Value        string   `json:"board_value"`
	Footprint    string   `json:"footprint"`
	MPN          string   `json:"mpn,omitempty"`
	Manufacturer string   `json:"manufacturer,omitempty"`
	Description  string   `json:"description,omitempty"`
	Rules        Fields   `json:"rule_fields"`
}

// Suggestion is the assistant's reading of one part.
type Suggestion struct {
	ID     int64  `json:"id"`
	Fields Fields `json:"fields"`
	Note   string `json:"note"`
}

// Asker is the one call the assistant needs; llm.Client satisfies it.
type Asker interface {
	JSON(ctx context.Context, system, user, schemaName string, schema any) (string, error)
}

const assistSystem = `You clean up part names in an electronics/mechanical parts library.
A part's name is rendered from a template over these fields; you only fill the fields, never the name:
- prefix: schematic designator letters (R, C, L, D, LED, U, Q, J, SW, F, TP, Y, ...). Keep the rules' prefix unless it is clearly wrong. LEDs (including smart LEDs like WS2812) are always "LED", even though the schematic numbers them D1, D2: that is deliberate, do not change it to D.
- value: component value with SI prefix and unit, no space: "2.7kΩ", "100nF", "10µH", "5A". Empty for parts without a value.
- rating: a voltage or power rating the board states ("50V"); empty otherwise. Never invent one.
- mpn: the manufacturer part number when the board or record gives one; empty otherwise. Never invent one. When the record's mpn is a more specific version of the board value (board "ESP32-S3-WROOM-1", record "ESP32-S3-WROOM-1U-N16R8"), use the record's: the suffix is the exact variant.
- package: the short physical package a buyer would recognise: "0805", "SOT-23-5", "SOD-128", "Keystone 5015", "Push CK KMR2", "JST PH 4-pin", "XT30", "USB-C". Drop library prefixes, pad geometry, pitch, mounting and orientation words (HandSolder, SMD, THT, Vertical, P2.00mm, Pad1.2x1.4mm, 2012Metric). When the footprint is just the part's own name (a module or bespoke footprint, e.g. ESP32-S3-WROOM-1 for an ESP32-S3-WROOM-1U-N16R8), package is "": repeating the part number says nothing.
Rules:
- Board values like GND, +5V, 3V3, Boot, RST, UART, I2C, SDA are net or function labels on the PCB. They say nothing about the part: never put them in any field.
- Holders and sockets (fuse holder, battery holder, IC socket) hold another part. The board value ("Fuse 5A") describes what goes in them, not the holder: value and rating are "". The footprint is what identifies a holder, so keep its type and model words in package: "Fuseholder Blade Mini Keystone 3568", never just "Keystone 3568".
- Never put the same text in two fields. A part number belongs in mpn only.
- Footprint variants of one physical part (HandSolder vs plain, Vertical pads) must produce identical fields.
- Prefer the rule fields; change a field only when it is wrong or unreadable. Use only facts present in the input; when unsure, leave the field as the rules had it.
- note: one short sentence on what you changed and why, or "" when the rule fields were already right.

Answer with JSON only: no code fence, no text before or after. Exactly this shape, one entry per part you were given, every field present (use "" when empty):
{"parts":[{"id":35,"fields":{"prefix":"R","value":"2.7kΩ","rating":"","mpn":"","package":"0805"},"note":""}]}`

var assistSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"parts": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "integer"},
					"fields": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"prefix": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"},
							"rating": map[string]any{"type": "string"}, "mpn": map[string]any{"type": "string"},
							"package": map[string]any{"type": "string"},
						},
						"required":             []string{"prefix", "value", "rating", "mpn", "package"},
						"additionalProperties": false,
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

// Ask sends parts to the assistant in batches, several at once, and hands each
// batch's suggestions to save as it arrives, so a slow or failing batch does
// not hold back the others. Answers for ids that were not asked are dropped.
// It returns how many parts got an answer and the first error, if any.
func Ask(ctx context.Context, a Asker, tmpl string, examples []string, parts []AskInput, save func(map[int64]Suggestion) error) (int, error) {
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
				got, err := askBatch(ctx, a, tmpl, examples, chunk, asked)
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

func askBatch(ctx context.Context, a Asker, tmpl string, examples []string, chunk []AskInput, asked map[int64]bool) (map[int64]Suggestion, error) {
	in, err := json.Marshal(chunk)
	if err != nil {
		return nil, err
	}
	var user strings.Builder
	fmt.Fprintf(&user, "Name template: %s\n", tmpl)
	if len(examples) > 0 {
		fmt.Fprintf(&user, "Names the user already accepted (match their style):\n- %s\n", strings.Join(examples, "\n- "))
	}
	fmt.Fprintf(&user, "Parts:\n%s\n", in)
	raw, err := a.JSON(ctx, assistSystem, user.String(), "part_fields", assistSchema)
	if err != nil {
		return nil, err
	}
	got, err := decodeSuggestions(raw)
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

// decodeSuggestions reads the answer in the shape asked for, {"parts":[{id,
// fields:{...}, note}]}, and in the shapes models fall back to when an
// endpoint ignores the schema: a bare array, and fields written flat on the
// item ({id, prefix, value, ..., note}). Chatter around the JSON is dropped.
func decodeSuggestions(raw string) ([]Suggestion, error) {
	type item struct {
		ID     int64   `json:"id"`
		Fields *Fields `json:"fields"`
		Note   string  `json:"note"`
		flatFields
	}
	start := strings.IndexAny(raw, "[{")
	if start < 0 {
		return nil, fmt.Errorf("no JSON in the reply")
	}
	var items []item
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
			Parts []item `json:"parts"`
		}
		if err := json.Unmarshal([]byte(raw[start:end+1]), &resp); err != nil {
			return nil, err
		}
		items = resp.Parts
	}
	out := make([]Suggestion, 0, len(items))
	for _, it := range items {
		f := Fields(it.flatFields)
		if it.Fields != nil {
			f = *it.Fields
		}
		out = append(out, Suggestion{ID: it.ID, Fields: f, Note: it.Note})
	}
	return out, nil
}

// flatFields is Fields embedded flat in an answer item; a distinct type so its
// json tags do not clash with the item's own "fields" key.
type flatFields Fields

func tidy(f Fields) Fields {
	t := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return Fields{Prefix: strings.ToUpper(t(f.Prefix)), Value: t(f.Value), Rating: t(f.Rating), MPN: t(f.MPN), Package: t(f.Package)}
}
