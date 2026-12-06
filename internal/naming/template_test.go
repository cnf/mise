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
