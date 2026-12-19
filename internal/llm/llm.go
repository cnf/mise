// Package llm is a minimal client for an OpenAI-compatible chat endpoint
// (Arbiter, llama.cpp, vLLM, OpenAI itself). It asks for JSON matching a
// schema and returns the raw JSON text; callers decode it.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to one model on one endpoint. URL is the API base, e.g.
// "http://host:port/v1"; "/chat/completions" is appended. Key is optional.
type Client struct {
	URL   string
	Model string
	Key   string
	HTTP  *http.Client
}

// New returns a client, or nil when url or model is empty (assistant off).
func New(url, model, key string) *Client {
	url, model = strings.TrimSpace(url), strings.TrimSpace(model)
	if url == "" || model == "" {
		return nil
	}
	// "host:port/v1" without a scheme makes Go read "host" as the
	// scheme and fail on the port; plain http is the common case on a LAN.
	if !strings.Contains(url, "://") {
		url = "http://" + url
	}
	return &Client{URL: strings.TrimRight(url, "/"), Model: model, Key: key,
		HTTP: &http.Client{Timeout: 3 * time.Minute}}
}

// JSON sends a system and user message and returns the model's answer, which
// the endpoint is asked to constrain to schema (a JSON Schema object). Code
// fences some models wrap around JSON are stripped.
//
// The reply is streamed: gateways (Arbiter among them) cap how long they wait
// for a whole non-streamed body, and a batch of parts takes longer than that.
// A streamed reply keeps tokens flowing, so only the client timeout applies.
func (c *Client) JSON(ctx context.Context, system, user, schemaName string, schema any) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model": c.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"stream":      true,
		"temperature": 0,
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": schemaName, "strict": true, "schema": schema},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	// one session per day, so a gateway UI groups mise's calls instead of
	// listing each batch on its own
	req.Header.Set("X-Session-Id", "mise_"+time.Now().Format("20060102"))
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", fmt.Errorf("assistant: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	content, err := readReply(resp.Body, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))
	if err != nil {
		return "", err
	}
	return stripFence(content), nil
}

// stripFence drops a ```json ... ``` wrapper wherever it sits in the reply.
func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 && !strings.ContainsAny(rest[:nl], "{[") {
			rest = rest[nl+1:] // the language tag line: "json", "JSON", ""
		}
		if j := strings.LastIndex(rest, "```"); j >= 0 {
			rest = rest[:j]
		}
		s = rest
	}
	return strings.TrimSpace(s)
}

// readReply collects the answer text from either a server-sent event stream
// (data: {...delta...} lines, ending in data: [DONE]) or, from endpoints that
// ignore "stream", one plain completion object.
func readReply(r io.Reader, sse bool) (string, error) {
	type choice struct {
		Delta   struct{ Content string } `json:"delta"`
		Message struct{ Content string } `json:"message"`
	}
	type chunk struct {
		Choices []choice `json:"choices"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if !sse {
		raw, err := io.ReadAll(io.LimitReader(r, 8<<20))
		if err != nil {
			return "", err
		}
		var c chunk
		if err := json.Unmarshal(raw, &c); err != nil {
			return "", fmt.Errorf("assistant: unreadable reply: %w", err)
		}
		if c.Error != nil {
			return "", fmt.Errorf("assistant: %s", c.Error.Message)
		}
		if len(c.Choices) == 0 {
			return "", fmt.Errorf("assistant: empty reply")
		}
		return c.Choices[0].Message.Content, nil
	}
	var out strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var c chunk
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			continue // keep-alive comments and odd lines are not fatal
		}
		if c.Error != nil {
			return "", fmt.Errorf("assistant: %s", c.Error.Message)
		}
		for _, ch := range c.Choices {
			out.WriteString(ch.Delta.Content)
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("assistant: reading the stream: %w", err)
	}
	if out.Len() == 0 {
		return "", fmt.Errorf("assistant: empty reply")
	}
	return out.String(), nil
}
