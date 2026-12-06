package naming

import (
	"slices"
	"testing"
)

func TestParseTemplate(t *testing.T) {
	tm := ParseTemplate("{thread}x{length} {head}\r\nthread: metric thread, e.g. M3\nnot a hint line\nhead:  head style \n{thread} again")
	if tm.Format != "{thread}x{length} {head}" {
		t.Errorf("format %q", tm.Format)
	}
	if f := tm.Fields(); !slices.Equal(f, []string{"thread", "length", "head"}) {
		t.Errorf("fields %q", f)
	}
	if tm.Hint("thread") != "metric thread, e.g. M3" || tm.Hint("head") != "head style" || tm.Hint("length") != "" {
		t.Errorf("hints %q", tm.Hints)
	}
	// the electronic fields keep their built-in hints in an old one-line template
	if ParseTemplate(DefaultTemplate).Hint("package") == "" {
		t.Error("default template lost its package hint")
	}
}

func TestTemplateRender(t *testing.T) {
	tm := ParseTemplate("{thread}x{length} {head}")
	for _, c := range []struct {
		v    Values
		want string
	}{
		{Values{"thread": "M4", "length": "10", "head": "PanHead"}, "M4x10 PanHead"},
		{Values{"thread": "M3", "head": "Torx"}, "M3x Torx"},
		{Values{}, ""}, // nothing known: no name, not a bare "x"
		{Values{"other": "ignored"}, ""},
	} {
		if got := tm.Render(c.v); got != c.want {
			t.Errorf("%v → %q, want %q", c.v, got, c.want)
		}
	}
	if m := tm.Missing(Values{"thread": "M3", "head": " "}); !slices.Equal(m, []string{"length", "head"}) {
		t.Errorf("missing %q", m)
	}
}

func TestMergeLayers(t *testing.T) {
	got := Merge(Values{"a": "rule", "b": "rule"}, Values{"a": "assist", "b": " "}, Values{"a": "own"})
	if got["a"] != "own" || got["b"] != "rule" {
		t.Errorf("%v", got)
	}
}

func TestInferred(t *testing.T) {
	src := []string{"M4x10 Hex PanHead", "button head, 200mm long"}
	got := Inferred(Values{"thread": "m4", "length": "200", "len2": "200mm", "head": "Pan Head", "drive": "Torx", "empty": ""}, src...)
	if !slices.Equal(got, []string{"drive"}) {
		t.Errorf("inferred %q, want only drive", got)
	}
}

// TestTemplateDashedField: field names may contain "-" ({width-height}); its
// hint must reach the assistant like any other.
func TestTemplateDashedField(t *testing.T) {
	text := "{width-height}  {slotwidth} {tapped} {color} {length}\n" +
		"width-height: width and height of the extrusion in mm, eg 2020, 4080 etc\n" +
		"length: total length of the extrusion, in mm eg 120mm, 2000mm etc\n" +
		"slotwidth: the width of the t-slot in mm, eg 6mm, 8mm, etc\n" +
		"tapped: if one or both ends are tapped, and in what thread.\n" +
		"color: anodization color"
	tm := ParseTemplate(text)
	if f := tm.Fields(); !slices.Equal(f, []string{"width-height", "slotwidth", "tapped", "color", "length"}) {
		t.Errorf("fields %q", f)
	}
	if tm.Hint("width-height") == "" {
		t.Error("width-height hint lost")
	}
	if p := tm.Problems(text); len(p) != 0 {
		t.Errorf("problems in a good template: %q", p)
	}
	if got := tm.Render(Values{"width-height": "2020", "length": "200mm"}); got != "2020 200mm" {
		t.Errorf("render %q", got)
	}
	bad := "{size} {a b}\nsize: x\ncolour: y\njust words"
	if p := ParseTemplate(bad).Problems(bad); len(p) != 3 {
		t.Errorf("want 3 problems, got %q", p)
	}
}
