package naming

import (
	"context"
	"strings"
	"testing"
)

type cannedAsker struct {
	answer       string
	system, user string
}

func (c *cannedAsker) JSON(_ context.Context, system, user, _ string, _ any) (string, error) {
	c.system, c.user = system, user
	return c.answer, nil
}

func TestSuggestTemplate(t *testing.T) {
	a := &cannedAsker{answer: "Here you go:\n```json\n" + `{"format":"{size} <{length}mm> <[{note}]>",
		"fields":[{"name":"size","hint":"profile, e.g. 2020"},{"name":"length","hint":" length in  mm "},
		{"name":"colour","hint":"not in the format"},{"name":"bad name","hint":"x"},{"name":"size","hint":"dup"}],
		"note":"left out the slot width"}` + "\n```"}
	parts := []SuggestInput{{Name: "2020-Base", Description: "2020 200mm"}, {Name: "2020-beam", Description: "160 cross beam tapped"}}
	got, err := SuggestTemplate(context.Background(), a, "extrusion", parts, map[string]string{"fastener": "{thread}<x{length}>\nthread: e.g. M3"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{size} <{length}mm> <[{note}]>\nsize: profile, e.g. 2020\nlength: length in mm"
	if got.Text != want || got.Note != "left out the slot width" {
		t.Errorf("got %q / %q", got.Text, got.Note)
	}
	for _, s := range []string{"Kind: extrusion", "160 cross beam tapped", "- fastener:\n    {thread}<x{length}>\n    thread: e.g. M3"} {
		if !strings.Contains(a.user, s) {
			t.Errorf("prompt lacks %q:\n%s", s, a.user)
		}
	}
	if _, err := SuggestTemplate(context.Background(), a, "x", nil, nil); err == nil {
		t.Error("no parts should be an error, not a call")
	}
	a.answer = `{"format":"just text","fields":[],"note":""}`
	if _, err := SuggestTemplate(context.Background(), a, "x", parts, nil); err == nil {
		t.Error("a format with no field accepted")
	}
}
