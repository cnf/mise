package naming

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// TemplateSuggestion is the assistant's proposal for a kind's template, as
// text the editor can show (format line, then "field: hint" lines), plus a
// short note. It is only ever a proposal: the user edits and saves it.
type TemplateSuggestion struct {
	Text string
	Note string
}

// SuggestInput is what the assistant sees of one part when proposing a
// template: the part as the user recorded it.
type SuggestInput struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	MPN          string `json:"mpn,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Notes        string `json:"notes,omitempty"`
}

// maxSuggestParts bounds the prompt; more parts add little to what a kind's
// names have in common.
const maxSuggestParts = 40

const suggestSystem = `You design the naming template for one kind of part in a parts library. The library renders every part's name from its kind's template, and an assistant later reads each part's text into the template's fields, guided by a hint per field.
Template syntax:
- {field} is a fact about the part. Field names: lower case letters, digits, "_" or "-".
- Text outside {} is printed as is; text in <...> is printed only when a field inside it has a value: "{thread}<x{length}>", "<[{comment}]>".
Design the template from the parts you are given:
- Pick the facts that tell these parts apart and that a person looks for when picking one (size, length, thread, colour, rating, model...). Skip facts all of them share and facts none of them state.
- Order them the way the names you are given tend to, most identifying first. Keep the name short: usually 2 to 5 fields.
- Put separators that only make sense next to a field ("x", "mm", brackets) inside a <group> with that field, so a missing value leaves no stray characters.
- Write a hint for every field: what goes in it, its unit, and 1-2 example values taken from these parts, in the spelling to use.
- Follow the style of the user's other templates when given.
- note: one short sentence on what you left out or were unsure of, or "".

Answer with JSON only, exactly this shape:
{"format":"{size} <{length}mm>","fields":[{"name":"size","hint":"profile size, e.g. 2020"}],"note":""}`

var suggestSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"format": map[string]any{"type": "string"},
		"fields": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
					"hint": map[string]any{"type": "string"},
				},
				"required":             []string{"name", "hint"},
				"additionalProperties": false,
			},
		},
		"note": map[string]any{"type": "string"},
	},
	"required":             []string{"format", "fields", "note"},
	"additionalProperties": false,
}

// SuggestTemplate asks the assistant for a template for kind from its parts
// (at most maxSuggestParts, those with the most text first). others are the
// user's templates for other kinds, shown as style examples.
func SuggestTemplate(ctx context.Context, a Asker, kind string, parts []SuggestInput, others map[string]string) (TemplateSuggestion, error) {
	if len(parts) == 0 {
		return TemplateSuggestion{}, fmt.Errorf("no %s parts to go by", kind)
	}
	parts = append([]SuggestInput(nil), parts...)
	size := func(p SuggestInput) int {
		return len(p.Name) + len(p.Description) + len(p.MPN) + len(p.Manufacturer) + len(p.Notes)
	}
	sort.SliceStable(parts, func(i, j int) bool { return size(parts[i]) > size(parts[j]) })
	if len(parts) > maxSuggestParts {
		parts = parts[:maxSuggestParts]
	}
	in, err := json.Marshal(parts)
	if err != nil {
		return TemplateSuggestion{}, err
	}
	var user strings.Builder
	fmt.Fprintf(&user, "Kind: %s\n", kind)
	if len(others) > 0 {
		kinds := make([]string, 0, len(others))
		for k := range others {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		user.WriteString("The user's templates for other kinds:\n")
		for _, k := range kinds {
			fmt.Fprintf(&user, "- %s:\n%s\n", k, indent(others[k]))
		}
	}
	fmt.Fprintf(&user, "Parts:\n%s\n", in)
	raw, err := a.JSON(ctx, suggestSystem, user.String(), "name_template", suggestSchema)
	if err != nil {
		return TemplateSuggestion{}, err
	}
	s, err := decodeTemplateSuggestion(raw)
	if err != nil {
		return TemplateSuggestion{}, fmt.Errorf("assistant answer is not the expected JSON (%v): %.120q", err, raw)
	}
	return s, nil
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

var fieldName = regexp.MustCompile(`^[\w-]+$`)

// decodeTemplateSuggestion turns the answer into template text. Chatter
// around the JSON is dropped; hints for fields the format does not use, or
// with names the syntax does not allow, are left out (the format is what
// counts); fields in the format without a hint are kept without one.
func decodeTemplateSuggestion(raw string) (TemplateSuggestion, error) {
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end < start {
		return TemplateSuggestion{}, fmt.Errorf("no JSON object in the reply")
	}
	var ans struct {
		Format string `json:"format"`
		Fields []struct {
			Name string `json:"name"`
			Hint string `json:"hint"`
		} `json:"fields"`
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &ans); err != nil {
		return TemplateSuggestion{}, err
	}
	format := strings.Join(strings.Fields(strings.ReplaceAll(ans.Format, "\n", " ")), " ")
	t := ParseTemplate(format)
	if len(t.Fields()) == 0 {
		return TemplateSuggestion{}, fmt.Errorf("the suggested format %q has no {field}", ans.Format)
	}
	used := map[string]bool{}
	for _, f := range t.Fields() {
		used[f] = true
	}
	lines := []string{format}
	seen := map[string]bool{}
	for _, f := range ans.Fields {
		name := strings.TrimSpace(f.Name)
		hint := strings.Join(strings.Fields(f.Hint), " ")
		if !fieldName.MatchString(name) || !used[name] || seen[name] || hint == "" {
			continue
		}
		seen[name] = true
		lines = append(lines, name+": "+hint)
	}
	return TemplateSuggestion{Text: strings.Join(lines, "\n"), Note: strings.TrimSpace(ans.Note)}, nil
}
