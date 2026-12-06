// Package naming derives a part's readable name from what a KiCad board says
// about it (reference designators, value, footprint) and renders it through a
// per-kind template. It only proposes; nothing here writes a part.
package naming

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/cnf/mise/internal/value"
)

// Fields are the facts a name is built from. Empty fields drop out of the
// rendered name.
type Fields struct {
	Prefix  string `json:"prefix"`  // designator letters: R, C, D, LED, TP, SW, J, U, F
	Value   string `json:"value"`   // canonical value with unit: "2.7kΩ", "100nF"
	Rating  string `json:"rating"`  // a voltage rating written next to the value: "50V"
	MPN     string `json:"mpn"`     // a part number given as the value: "AP2112K-3.3"
	Package string `json:"package"` // short package: "0805", "SOT-23-5", "Keystone 5015"
}

// DefaultTemplate is the electronic-part name until the user edits it.
const DefaultTemplate = "{prefix} {mpn} {value} {rating} {package}"

// valueUnits: prefixes whose value field is a real component value, and the
// unit it is in when the schematic leaves it off ("1k" on a resistor is Ω).
var valueUnits = map[string]string{"R": "Ω", "C": "F", "L": "H", "F": "A"}

var refLetters = regexp.MustCompile(`^[A-Za-z]+`)

// holder matches footprints of parts that hold another part (fuse holders,
// battery holders, sockets). The board's value ("Fuse 5A") is what goes in
// it, not a rating of the holder, so a holder gets no value; its footprint
// ("Fuseholder Blade Mini Keystone 3568") is what identifies it.
var holder = regexp.MustCompile(`(?i)holder|socket`)

// Extract reads a board's refs, value and footprint into Fields. A value that
// is neither a component value nor a part number is a schematic label (GND,
// Boot, UART, 3V3) and is dropped: it names a net or a function on the board,
// not the part.
func Extract(refs []string, rawValue, footprint string) Fields {
	var f Fields
	if len(refs) > 0 {
		f.Prefix = strings.ToUpper(refLetters.FindString(refs[0]))
	}
	if strings.HasPrefix(footprint, "LED_") {
		f.Prefix = "LED" // KiCad numbers LEDs as D; read as a diode they mislead
	}

	if unit, isValued := valueUnits[f.Prefix]; isValued && !holder.MatchString(footprint) {
		// whole text first ("100 nF" is one value), else word by word
		// ("100μF 50V" is a value and a rating, "Fuse 5A" a label and a value)
		words := []string{rawValue}
		if _, ok := value.Parse(rawValue); !ok {
			words = strings.Fields(rawValue)
		}
		for _, w := range words {
			v, ok := value.Parse(w)
			if !ok {
				continue
			}
			if v.Unit == "V" && f.Prefix != "F" {
				f.Rating = value.Format(v, "")
			} else if f.Value == "" {
				f.Value = value.Format(v, unit)
			}
		}
	} else if looksLikePartNumber(rawValue) {
		f.MPN = strings.TrimSpace(rawValue)
	}

	f.Package = shortPackage(footprint)
	// a part number already identifies a non-standard package; repeating the
	// footprint ("TSR2-2450N Converter DCDC TRACO ...") only adds noise.
	if f.MPN != "" && !standardPackage.MatchString(footprint) && !metricPackage.MatchString(footprint) {
		f.Package = ""
	}
	return f
}

// Label is the board's value when it is a schematic label rather than anything
// Extract could use (GND, Boot, UART, 3V3): it says what the part does on this
// board, so it belongs on the assembly line, not in the part's name. Empty when
// the value went into a field. A holder's value ("Fuse 5A") is kept too: it
// says what goes in the holder.
func Label(refs []string, rawValue, footprint string) string {
	raw := strings.TrimSpace(rawValue)
	if raw == "" || raw == footprint {
		return ""
	}
	f := Extract(refs, rawValue, footprint)
	if f.Value != "" || f.Rating != "" || f.MPN != "" {
		return ""
	}
	return raw
}

// looksLikePartNumber separates "AP2112K-3.3", "WS2812B-2020" from labels such
// as "3V3", "12-24V", "I^{2}C", "Servo": at least five characters, two letters
// and two digits, no spaces or KiCad markup.
func looksLikePartNumber(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 5 || strings.ContainsAny(s, " {}^") {
		return false
	}
	letters, digits := 0, 0
	for _, r := range s {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsDigit(r):
			digits++
		}
	}
	return letters >= 2 && digits >= 2
}

var (
	// R_0805_2012Metric_Pad1.20x1.40mm_HandSolder → 0805
	metricPackage = regexp.MustCompile(`^[A-Za-z]+_(\d{4})_\d{4}Metric`)
	// SOT-23-5, VSSOP-10_3x3mm, D_SOD-128, ..._PLCC4_2.0x2.0mm. Not \b: "_" is
	// a word character, so "D_SOD-128" has no boundary before "SOD".
	standardPackage = regexp.MustCompile(`(?:^|_)((?:SOT|SOD|SOIC|SSOP|TSSOP|MSOP|VSSOP|QFN|DFN|TQFP|LQFP|TO)-\d+(?:-\d+)?|PLCC\d+)(?:_|$)`)
	// tokens that describe the pad layout or mounting, not the part
	noiseToken = regexp.MustCompile(`^(?:SurfaceMount|Vertical|Horizontal|HandSolder|SMD|THT|Miniature|Pin1Left|Pin1Right|P[\d.]+mm|Pad.*|\d+Metric|[\d.]+x[\d.]+mm)$`)
	// KiCad library prefixes that only repeat what the designator says
	libToken = map[string]bool{"TestPoint": true, "SW": true}
	// a switch's contact form (1P1T, SPST, NO, NC): true of nearly every
	// tactile button, so it only lengthens the name; search still finds it
	// in the footprint
	switchContacts = regexp.MustCompile(`^(?:\dP\dT|[SD]P[SD]T|NO|NC)$`)
)

// shortPackage reduces a KiCad footprint to what tells parts apart: the size
// code for chip parts, the standard package for ICs, otherwise the footprint
// with pad-layout and mounting tokens removed.
func shortPackage(fp string) string {
	if m := metricPackage.FindStringSubmatch(fp); m != nil {
		return m[1]
	}
	if m := standardPackage.FindStringSubmatch(fp); m != nil {
		return m[1]
	}
	var keep []string
	isSwitch := strings.HasPrefix(fp, "SW_")
	for i, tok := range strings.Split(fp, "_") {
		if tok == "" || noiseToken.MatchString(tok) || (i == 0 && libToken[tok]) ||
			(isSwitch && switchContacts.MatchString(tok)) {
			continue
		}
		keep = append(keep, tok)
	}
	return strings.Join(keep, " ")
}

// placeholder is a {field}; field names are letters, digits, _ and -
// ("{width-height}").
var placeholder = regexp.MustCompile(`\{([\w-]+)\}`)

// Render fills a template's {placeholders} from rule fields; see RenderValues.
func Render(tmpl string, f Fields) string { return RenderValues(tmpl, f.Values()) }

// RenderValues fills a template's {placeholders} from v. Unknown placeholders
// and empty fields render as nothing, and the leftover spaces collapse. A field
// that only repeats another (a bespoke footprint named after the part:
// "ESP32-S3-WROOM-1" beside "ESP32-S3-WROOM-1U-N16R8") is left out; the
// longer one stays. Only the first line of tmpl is the format; the rest are
// hints (see ParseTemplate).
func RenderValues(tmpl string, v Values) string {
	tmpl, _, _ = strings.Cut(tmpl, "\n")
	v = dedupe(v)
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		return strings.TrimSpace(v[m[1:len(m)-1]])
	})
	return strings.Join(strings.Fields(out), " ")
}

// dedupe empties the shorter of any two of mpn, value and package where one
// contains the other, ignoring case and separators. The assistant does not
// always keep a part number in mpn, so all three are compared. Templates
// without those fields are unaffected.
func dedupe(in Values) Values {
	v := Values{}
	for k, x := range in {
		v[k] = x
	}
	keys := []string{"mpn", "value", "package"}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			a, b := keys[i], keys[j]
			if !repeats(v[a], v[b]) {
				continue
			}
			if len(squash(v[a])) >= len(squash(v[b])) {
				v[b] = ""
			} else {
				v[a] = ""
			}
		}
	}
	return v
}

// WithRecordMPN prefers the part record's MPN when it is a more specific
// version of the one read from the board: the schematic value says
// "ESP32-S3-WROOM-1", the record (from the board's MPN field or Part-DB)
// says "ESP32-S3-WROOM-1U-N16R8". An unrelated record MPN is left alone, so
// names of parts whose rules found no MPN (resistors) do not change.
func WithRecordMPN(f Fields, recordMPN string) Fields {
	recordMPN = strings.TrimSpace(recordMPN)
	if f.MPN != "" && recordMPN != "" && len(squash(recordMPN)) > len(squash(f.MPN)) &&
		strings.Contains(squash(recordMPN), squash(f.MPN)) {
		f.MPN = recordMPN
	}
	return f
}

// repeats reports whether one of a, b contains the other once case and
// separators are ignored.
func repeats(a, b string) bool {
	na, nb := squash(a), squash(b)
	if na == "" || nb == "" {
		return false
	}
	return strings.Contains(na, nb) || strings.Contains(nb, na)
}

func squash(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '_', '.', '/':
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}
