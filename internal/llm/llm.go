// Package llm is a minimal client for an OpenAI-compatible chat endpoint
// (LiteLLM, llama.cpp, vLLM, OpenAI itself). It asks for JSON matching a
// schema and returns the raw JSON text; callers decode it.
package llm

import (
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
// "http://litellm:4000/v1"; "/chat/completions" is appended. Key is optional.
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
	// "litellm:4000/v1" without a scheme makes Go read "litellm" as the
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
func (c *Client) JSON(ctx context.Context, system, user, schemaName string, schema any) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model": c.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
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
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("assistant: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("assistant: unreadable reply: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("assistant: empty reply")
	}
	return stripFence(out.Choices[0].Message.Content), nil
}

func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}
