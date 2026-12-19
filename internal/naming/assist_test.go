package naming

import (
	"maps"
	"testing"
)

// TestDecodeSuggestions: the shape asked for, and what models send instead.
func TestDecodeSuggestions(t *testing.T) {
	want := Values{"prefix": "R", "value": "0Ω", "package": "0402"}
	fields := []string{"prefix", "value", "package"}
	for name, raw := range map[string]string{
		"as asked":      `{"parts":[{"id":35,"fields":{"prefix":"R","value":"0Ω","rating":"","mpn":"","package":"0402"},"note":"n"}]}`,
		"bare flat":     "[\n {\"id\":35,\"prefix\":\"R\",\"value\":\"0Ω\",\"rating\":\"\",\"mpn\":\"\",\"package\":\"0402\",\"note\":\"n\"}\n]",
		"fenced flat":   "```json\n[{\"id\":35,\"prefix\":\"R\",\"value\":\"0Ω\",\"package\":\"0402\",\"note\":\"n\"}]\n```",
		"parts flat":    `Sure: {"parts":[{"id":35,"prefix":"R","value":"0Ω","package":"0402","note":"n"}]} done`,
		"bare as asked": `[{"id":35,"fields":{"prefix":"R","value":"0Ω","package":"0402"},"note":"n"}]`,
	} {
		got, err := decodeSuggestions(raw, fields)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got) != 1 || got[0].ID != 35 || !maps.Equal(got[0].Fields, want) || got[0].Note != "n" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, err := decodeSuggestions("I can't help with that.", fields); err == nil {
		t.Error("prose accepted as an answer")
	}
}
