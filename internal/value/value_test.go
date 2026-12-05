package value

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		num  float64
		unit string
	}{
		{"2.7kΩ", 2700, "Ω"},
		{"5.1KΩ", 5100, "Ω"},
		{"2mOhm", 0.002, "Ω"},
		{"1k", 1000, ""},
		{"0", 0, ""},
		{"33Ω", 33, "Ω"},
		{"33\u2126", 33, "Ω"}, // ohm sign
		{"100 nF", 1e-7, "F"},
		{"0.1µF", 1e-7, "F"},      // micro sign
		{"0.1\u03bcF", 1e-7, "F"}, // Greek mu
		{"100uF", 1e-4, "F"},
		{"100pf", 1e-10, "F"},
		{"0.1nF", 1e-10, "F"},
		{"4k7", 4700, ""},
		{"4R7", 4.7, "Ω"},
		{"100R", 100, "Ω"},
		{"1M", 1e6, ""},
		{"10mA", 0.01, "A"},
		{"1F", 1, "F"},
		{"50V", 50, "V"},
	}
	for _, c := range cases {
		v, ok := Parse(c.in)
		if !ok {
			t.Errorf("Parse(%q) failed", c.in)
			continue
		}
		if v.Num != c.num || v.Unit != c.unit {
			t.Errorf("Parse(%q) = %v %q, want %v %q", c.in, v.Num, v.Unit, c.num, c.unit)
		}
	}
}

func TestParseRejectsLabels(t *testing.T) {
	for _, s := range []string{"", "GND", "Boot", "+3V3", "3V3", "?Ω", "AP2112K-3.3",
		"I^{2}C", "100μF 50V", "Fuse 5A", "1.2.3", "4.7k7"} {
		if v, ok := Parse(s); ok {
			t.Errorf("Parse(%q) = %+v, want no value", s, v)
		}
	}
}

func TestKeyFoldsSpellings(t *testing.T) {
	same := [][]string{
		{"100pF", "0.1nF", "100 pf"},
		{"1k", "1kΩ", "1K", "1000", "1kOhm"},
		{"0.1µF", "0.1\u03bcF", "100nF", "100 nF"},
		{"GND", "gnd", " GND "},
	}
	for _, group := range same {
		want := Key(group[0])
		for _, s := range group[1:] {
			if got := Key(s); got != want {
				t.Errorf("Key(%q) = %q, Key(%q) = %q — should match", s, got, group[0], want)
			}
		}
	}
	if Key("1k") == Key("10k") {
		t.Error("1k and 10k share a key")
	}
}

func TestFormat(t *testing.T) {
	cases := []struct{ in, unit, want string }{
		{"100 nF", "F", "100nF"},
		{"0.1µF", "F", "100nF"},
		{"100pf", "F", "100pF"},
		{"100μF", "F", "100µF"},
		{"2.7kΩ", "Ω", "2.7kΩ"},
		{"5.1KΩ", "Ω", "5.1kΩ"},
		{"1k", "Ω", "1kΩ"},
		{"0", "Ω", "0Ω"},
		{"2mOhm", "Ω", "2mΩ"},
		{"4k7", "Ω", "4.7kΩ"},
		{"1M", "Ω", "1MΩ"},
		{"5A", "A", "5A"},
		{"50V", "", "50V"},
	}
	for _, c := range cases {
		v, ok := Parse(c.in)
		if !ok {
			t.Fatalf("Parse(%q) failed", c.in)
		}
		if got := Format(v, c.unit); got != c.want {
			t.Errorf("Format(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
