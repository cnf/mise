package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJSON(t *testing.T) {
	var got map[string]any
	var auth, session string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		session = r.Header.Get("X-Session-Id")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, piece := range []string{"```json\\n{\\\"ok\\\"", ":true}", "\\n```"} {
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"`+piece+`"}}]}`+"\n\n")
		}
		io.WriteString(w, ": keep-alive\n\ndata: [DONE]\n\n")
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
	for in, want := range map[string]string{
		"```json\n{\"a\":1}\n```":                 `{"a":1}`,
		"Here you go:\n```JSON\n{\"a\":1}\n```\n": `{"a":1}`,
		"```{\"a\":1}```":                         `{"a":1}`,
		"{\"a\":1}":                               `{"a":1}`,
	} {
		if got := stripFence(in); got != want {
			t.Errorf("stripFence(%q) = %q", in, got)
		}
	}
	if got["model"] != "small" || auth != "Bearer k" || got["stream"] != true {
		t.Errorf("request model %v auth %q stream %v", got["model"], auth, got["stream"])
	}
	if session != "mise_"+time.Now().Format("20060102") {
		t.Errorf("X-Session-Id %q", session)
	}
	rf, _ := got["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Errorf("response_format %v", rf)
	}

	// an endpoint that ignores "stream" and answers in one piece
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":1}"}}]}`)
	}))
	defer plain.Close()
	if out, err := New(plain.URL, "m", "").JSON(context.Background(), "", "", "x", nil); err != nil || out != `{"ok":1}` {
		t.Errorf("plain reply: %q %v", out, err)
	}

	// an error sent inside the stream
	mid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"error":{"message":"upstream gave up"}}`+"\n\n")
	}))
	defer mid.Close()
	if _, err := New(mid.URL, "m", "").JSON(context.Background(), "", "", "x", nil); err == nil || !strings.Contains(err.Error(), "upstream gave up") {
		t.Errorf("stream error not passed through: %v", err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model not found", 404)
	}))
	defer bad.Close()
	if _, err := New(bad.URL, "m", "").JSON(context.Background(), "", "", "x", nil); err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("error not passed through: %v", err)
	}
}
