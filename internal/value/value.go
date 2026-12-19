// Package value parses component values as written on schematics ("2.7kΩ",
// "5.1KΩ", "2mOhm", "100 nF", "0.1µF", "4k7") into a number and a unit, so two
// spellings of the same value compare equal.
package value

import (
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Value is a parsed component value. Unit is the SI symbol ("Ω", "F", "H",
// "V", "A", "Hz") or "" when the text carried none (a bare "0" or "1k").
type Value struct {
	Num  float64
	Unit string
}

var prefixes = map[byte]float64{
	'p': 1e-12, 'n': 1e-9, 'u': 1e-6, 'm': 1e-3,
	'k': 1e3, 'K': 1e3, 'M': 1e6, 'G': 1e9,
}

// units maps a lower-cased spelling to its symbol. "r" is the resistor
// convention ("100R"); normalize has already folded every ohm/omega to "Ω",
// whose lower case is "ω".
var units = map[string]string{
	"ohms": "Ω", "ohm": "Ω", "ω": "Ω", "r": "Ω",
	"f": "F", "h": "H", "v": "V", "a": "A", "hz": "Hz",
}

// Parse reads s as a value. ok is false for anything that is not a number with
// an optional SI prefix and unit: labels ("GND", "Boot"), part numbers
// ("AP2112K-3.3"), "?Ω", and rail names like "3V3".
func Parse(s string) (Value, bool) {
	s = normalize(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	if i == 0 {
		return Value{}, false
	}
	numText, rest := s[:i], s[i:]

	mult := 1.0
	if rest != "" && !isUnit(rest) {
		if m, ok := prefixes[rest[0]]; ok {
			mult, rest = m, rest[1:]
			// RKM code ("4k7"): digits after the prefix are the fraction
			if d := leadingDigits(rest); d != "" {
				if strings.Contains(numText, ".") {
					return Value{}, false
				}
				numText, rest = numText+"."+d, rest[len(d):]
			}
		} else if rest[0] == 'R' || rest[0] == 'r' {
			// "4R7" is RKM for 4.7Ω
			if d := leadingDigits(rest[1:]); d != "" && !strings.Contains(numText, ".") {
				numText, rest = numText+"."+d, "Ω"+rest[1+len(d):]
			}
		}
	}

	n, err := strconv.ParseFloat(numText, 64)
	if err != nil {
		return Value{}, false
	}
	unit := ""
	if rest != "" {
		u, ok := units[strings.ToLower(rest)]
		if !ok {
			return Value{}, false
		}
		unit = u
	}
	return Value{Num: round(n * mult), Unit: unit}, true
}

// isUnit reports whether rest is a whole unit spelling with no prefix, so "1F"
// and "100R" keep their unit while "2mOhm" still reads as milli + ohm.
func isUnit(rest string) bool {
	_, ok := units[strings.ToLower(rest)]
	return ok
}

func leadingDigits(s string) string {
	j := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	return s[:j]
}

// normalize folds spellings that differ only in encoding or whitespace: both
// micro signs, the ohm sign and capital omega, and spaces inside the value.
func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case unicode.IsSpace(r):
		case r == '\u00b5' || r == '\u03bc': // micro sign, Greek mu
			b.WriteByte('u')
		case r == '\u2126' || r == '\u03a9': // ohm sign, Greek capital omega
			b.WriteString("Ω")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// round trims float noise from the multiply (0.1 * 1e-6 is not exactly 1e-7)
// to 12 significant digits, so equal values produce equal keys.
func round(f float64) float64 {
	if f == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 12, 64), 64)
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return f
	}
	return v
}

// Key is the canonical form of a value for matching. A value that parses
// becomes its number alone: the unit is left out on purpose, because schematics
// write "1k" and "1kΩ" for the same resistor and the footprint already tells a
// resistor from a capacitor. Anything else (a label such as "GND", a part
// number) is its own text, whitespace-folded and case-folded.
func Key(s string) string {
	if v, ok := Parse(s); ok {
		return strconv.FormatFloat(v.Num, 'g', -1, 64)
	}
	return strings.ToLower(normalize(s))
}

var formatPrefixes = []struct {
	mult float64
	sym  string
}{{1e9, "G"}, {1e6, "M"}, {1e3, "k"}, {1, ""}, {1e-3, "m"}, {1e-6, "µ"}, {1e-9, "n"}, {1e-12, "p"}}

// Format writes v the one canonical way: an SI prefix that puts the number in
// [1, 1000), no space, the micro sign (U+00B5), and unit when v has none of
// its own. 1e-7 F → "100nF", 2700 → "2.7kΩ", 0 → "0Ω".
func Format(v Value, unit string) string {
	if v.Unit != "" {
		unit = v.Unit
	}
	n, sym := v.Num, ""
	if a := math.Abs(n); a != 0 {
		for _, p := range formatPrefixes {
			if a >= p.mult*0.9999999 {
				n, sym = round(n/p.mult), p.sym
				break
			}
		}
		if sym == "" && math.Abs(n) < 1 { // below pico: leave as is
			n = v.Num
		}
	}
	return strconv.FormatFloat(n, 'f', -1, 64) + sym + unit
}
