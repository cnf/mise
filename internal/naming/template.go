package naming

import (
	"regexp"
	"sort"
	"strings"
)

// Values are a part's naming fields by placeholder name. Which names exist is
// decided by the template, not by code: a kind's template "{thread}x{length}
// {head}" makes thread, length and head that kind's fields.
type Values map[string]string

// Template is a kind's naming template as the user wrote it: the first line is
// the name format, every following "field: hint" line says what a field holds.
// The hints are what the assistant reads, so a new kind of part needs a
// template and nothing else.
type Template struct {
	Format string
	Hints  map[string]string
}

var hintLine = regexp.MustCompile(`^\s*([\w-]+)\s*:\s*(.*\S)\s*$`)

// ParseTemplate splits stored template text into its format and hints. Lines
// after the first that are not "field: hint" are ignored.
func ParseTemplate(text string) Template {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	t := Template{Format: strings.TrimSpace(lines[0]), Hints: map[string]string{}}
	for _, l := range lines[1:] {
		if m := hintLine.FindStringSubmatch(l); m != nil {
			t.Hints[m[1]] = m[2]
		}
	}
	return t
}

// Fields lists the template's placeholders in the order they first appear.
func (t Template) Fields() []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(t.Format, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// Hint is what the field holds: the template's own hint, else the built-in
// one for the electronic fields, else nothing.
func (t Template) Hint(field string) string {
	if h := t.Hints[field]; h != "" {
		return h
	}
	return defaultHints[field]
}

// Render fills the format from v.
//
// With no field filled there is nothing to name the part by: Render returns
// "" rather than the template's bare literal text (the "x" of
// "{thread}x{length}").
func (t Template) Render(v Values) string {
	for _, f := range t.Fields() {
		if strings.TrimSpace(v[f]) != "" {
			return RenderValues(t.Format, v)
		}
	}
	return ""
}

// defaultHints describe the fields of the electronic default template, so a
// stored one-line template (written before hints existed) still tells the
// assistant what each field means.
var defaultHints = map[string]string{
	"prefix":  `schematic designator letters (R, C, L, D, LED, U, Q, J, SW, F, TP, Y, ...)`,
	"value":   `component value with SI prefix and unit, no space: "2.7kΩ", "100nF", "10µH", "5A"; empty for parts without a value`,
	"rating":  `a voltage or power rating the source states ("50V"); empty otherwise, never invented`,
	"mpn":     `the manufacturer part number when the source gives one; empty otherwise, never invented`,
	"package": `the short physical package a buyer would recognise: "0805", "SOT-23-5", "Keystone 5015", "Push CK KMR2", "JST PH 4-pin", "USB-C"; no pad geometry, pitch or mounting words`,
}

// Values turns rule fields into Values under the electronic field names.
func (f Fields) Values() Values {
	return Values{"prefix": f.Prefix, "value": f.Value, "rating": f.Rating, "mpn": f.MPN, "package": f.Package}
}

// Merge layers sources: later ones win, but only where they say something.
// The order callers use is rules, then the assistant, then what the user
// typed for the part.
func Merge(layers ...Values) Values {
	out := Values{}
	for _, l := range layers {
		for k, v := range l {
			if v = strings.TrimSpace(v); v != "" {
				out[k] = v
			}
		}
	}
	return out
}

// Problems are the parts of the template that do nothing, said plainly so
// the editor can show them: a hint for a field the name does not use, a
// "{...}" that is not a field (it stays in the name as typed), and lines
// after the first that are not "field: hint".
func (t Template) Problems(text string) []string {
	var out []string
	used := map[string]bool{}
	for _, f := range t.Fields() {
		used[f] = true
	}
	_, gp := splitGroups(t.Format)
	out = append(out, gp...)
	for _, m := range braced.FindAllString(t.Format, -1) {
		if !placeholder.MatchString(m) {
			out = append(out, m+" is not a field (names are letters, digits, _ and -); it stays in the name as typed")
		}
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		m := hintLine.FindStringSubmatch(l)
		switch {
		case m == nil:
			out = append(out, "ignored line (not \"field: hint\"): "+strings.TrimSpace(l))
		case !used[m[1]]:
			out = append(out, "hint for "+m[1]+", but the name has no {"+m[1]+"}")
		}
	}
	return out
}

var braced = regexp.MustCompile(`\{[^{}]*\}`)

// Missing lists the template's fields that v leaves empty, so a name that is
// short a fact shows it instead of quietly dropping it.
func (t Template) Missing(v Values) []string {
	var out []string
	for _, f := range t.Fields() {
		if strings.TrimSpace(v[f]) == "" {
			out = append(out, f)
		}
	}
	return out
}

// Inferred lists the fields of v whose value the source text does not
// contain: what the assistant guessed rather than read. The check ignores
// case and separators, and a number with a unit ("100mm") counts as found
// when its number is. It is deliberately simple; a rephrased value is
// flagged too, which is the safe direction.
func Inferred(v Values, sources ...string) []string {
	src := squash(strings.Join(sources, " "))
	var out []string
	for k, val := range v {
		s := squash(val)
		if s == "" || strings.Contains(src, s) {
			continue
		}
		if n := leadingNumber.FindString(s); n != "" && n != s && strings.Contains(src, n) {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var leadingNumber = regexp.MustCompile(`^[0-9]+(?:[.,][0-9]+)?`)
