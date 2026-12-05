package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSON(t *testing.T) {
	var got map[string]any
	var auth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"choices":[{"message":{"content":"`+"```json\\n{\\\"ok\\\":true}\\n```"+`"}}]}`)
	}))
	defer ts.Close()

	if New("", "m", "") != nil || New(ts.URL, "", "") != nil {
		t.Error("New without url or model should be off")
	}
	// no scheme: "127.0.0.1:port/v1" must still work
	c := New(strings.TrimPrefix(ts.URL, "http://")+"/v1/", "small", "k")
	if !strings.HasPrefix(c.URL, "http://") {
		t.Errorf("scheme not added: %q", c.URL)
	}
	out, err := c.JSON(context.Background(), "sys", "user", "x", map[string]any{"type": "object"})
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"ok":true}` {
		t.Errorf("answer %q", out)
	}
	if got["model"] != "small" || auth != "Bearer k" {
		t.Errorf("request model %v auth %q", got["model"], auth)
	}
	rf, _ := got["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Errorf("response_format %v", rf)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model not found", 404)
	}))
	defer bad.Close()
	if _, err := New(bad.URL, "m", "").JSON(context.Background(), "", "", "x", nil); err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("error not passed through: %v", err)
	}
}
