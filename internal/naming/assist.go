package naming

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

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
- prefix: schematic designator letters (R, C, L, D, LED, U, Q, J, SW, F, TP, Y, ...). Keep the rules' prefix unless it is clearly wrong.
- value: component value with SI prefix and unit, no space: "2.7kΩ", "100nF", "10µH", "5A". Empty for parts without a value.
- rating: a voltage or power rating the board states ("50V"); empty otherwise. Never invent one.
- mpn: the manufacturer part number when the board or record gives one; empty otherwise. Never invent one.
- package: the short physical package a buyer would recognise: "0805", "SOT-23-5", "SOD-128", "Keystone 5015", "KMR2", "JST PH 4-pin", "XT30", "USB-C". Drop library prefixes, pad geometry, pitch, mounting and orientation words (HandSolder, SMD, THT, Vertical, P2.00mm, Pad1.2x1.4mm, 2012Metric).
Rules:
- Board values like GND, +5V, 3V3, Boot, RST, UART, I2C, SDA are net or function labels on the PCB. They say nothing about the part: never put them in any field.
- Footprint variants of one physical part (HandSolder vs plain, Vertical pads) must produce identical fields.
- Prefer the rule fields; change a field only when it is wrong or unreadable. Use only facts present in the input; when unsure, leave the field as the rules had it.
- note: one short sentence on what you changed and why, or "" when the rule fields were already right.`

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

// Ask sends parts to the assistant in batches and returns its suggestions,
// keyed by part id. Answers for ids that were not asked are dropped. A batch
// that fails stops the run; suggestions from earlier batches are returned
// with the error.
func Ask(ctx context.Context, a Asker, tmpl string, examples []string, parts []AskInput) (map[int64]Suggestion, error) {
	const batch = 10 // small enough that one answer stays well under a minute
	asked := map[int64]bool{}
	for _, p := range parts {
		asked[p.ID] = true
	}
	out := map[int64]Suggestion{}
	for start := 0; start < len(parts); start += batch {
		end := min(start+batch, len(parts))
		in, err := json.MarshalIndent(parts[start:end], "", " ")
		if err != nil {
			return out, err
		}
		var user strings.Builder
		fmt.Fprintf(&user, "Name template: %s\n", tmpl)
		if len(examples) > 0 {
			fmt.Fprintf(&user, "Names the user already accepted (match their style):\n- %s\n", strings.Join(examples, "\n- "))
		}
		fmt.Fprintf(&user, "Parts:\n%s\n", in)
		raw, err := a.JSON(ctx, assistSystem, user.String(), "part_fields", assistSchema)
		if err != nil {
			return out, err
		}
		var resp struct {
			Parts []Suggestion `json:"parts"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			return out, fmt.Errorf("assistant answer is not the expected JSON: %w", err)
		}
		for _, s := range resp.Parts {
			if asked[s.ID] {
				s.Fields = tidy(s.Fields)
				s.Note = strings.TrimSpace(s.Note)
				out[s.ID] = s
			}
		}
	}
	return out, nil
}

func tidy(f Fields) Fields {
	t := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return Fields{Prefix: strings.ToUpper(t(f.Prefix)), Value: t(f.Value), Rating: t(f.Rating), MPN: t(f.MPN), Package: t(f.Package)}
}
