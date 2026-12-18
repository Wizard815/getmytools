package picker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Model is an OpenAI-compatible chat model (Argos by default) used as the
// decision model.
type Model struct {
	URL      string // base, e.g. http://argos:8080/v1
	Name     string
	Key      string
	Priority string // X-Argos-Priority: low or high; empty = not sent
	// Effort is sent as reasoning_effort for thinking models (low keeps a
	// pick quick); empty = not sent.
	Effort string
	Client *http.Client
}

func (m *Model) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 60 * time.Second}
}

// post sends one request; a busy server (429, 502-504) is tried again
// up to three times, waiting a little longer each time.
func (m *Model) post(ctx context.Context, path string, body any, out any) error {
	var err error
	for try := 0; try < 4; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(time.Duration(try*try) * 700 * time.Millisecond):
			}
		}
		var busy bool
		busy, err = m.post1(ctx, path, body, out)
		if !busy {
			return err
		}
	}
	return err
}

func (m *Model) post1(ctx context.Context, path string, body any, out any) (bool, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.URL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.Key != "" {
		req.Header.Set("Authorization", "Bearer "+m.Key)
	}
	if m.Priority != "" {
		req.Header.Set("X-Argos-Priority", m.Priority)
	}
	resp, err := m.client().Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		busy := resp.StatusCode == 429 || resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504
		return busy, fmt.Errorf("model %s: %s %s", m.Name, resp.Status, strings.TrimSpace(string(msg)))
	}
	return false, json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

// Chat sends a system and user message and gives back the answer text.
func (m *Model) Chat(ctx context.Context, system, user string) (string, error) {
	return m.ChatT(ctx, system, user, 0)
}

// ChatT is Chat at a temperature.
func (m *Model) ChatT(ctx context.Context, system, user string, temp float64) (string, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	body := map[string]any{
		"model":       m.Name,
		"temperature": temp,
		"max_tokens":  1500, // room for a thinking model's thoughts
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	}
	if m.Effort != "" {
		body["reasoning_effort"] = m.Effort
	}
	err := m.post(ctx, "/chat/completions", body, &out)
	if err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("model %s gave no answer", m.Name)
	}
	return out.Choices[0].Message.Content, nil
}

// Embed gives one vector per text.
func (m *Model) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := m.post(ctx, "/embeddings", map[string]any{"model": m.Name, "input": texts}, &out); err != nil {
		return nil, err
	}
	vecs := make([][]float64, len(texts))
	for i, d := range out.Data {
		idx := d.Index
		if idx < 0 || idx >= len(texts) {
			idx = i
		}
		if idx < len(vecs) {
			vecs[idx] = norm(d.Embedding)
		}
	}
	for i, v := range vecs {
		if v == nil {
			return nil, fmt.Errorf("embedding %d missing", i)
		}
	}
	return vecs, nil
}

func norm(v []float64) []float64 {
	var s float64
	for _, x := range v {
		s += x * x
	}
	if s == 0 {
		return v
	}
	s = math.Sqrt(s)
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x / s
	}
	return out
}

func dot(a, b []float64) float64 {
	if len(a) != len(b) {
		return 0
	}
	var s float64
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

var thinkRE = regexp.MustCompile(`(?s)<think>.*?</think>`)

// parseChoice reads {"tools": [...], "note": "..."} out of a model answer,
// even when it is wrapped in a code fence, follows a think block, or comes
// after stray chat-template tokens: the last object that parses wins.
func parseChoice(text string) ([]string, string, error) {
	text = thinkRE.ReplaceAllString(text, "")
	type choice struct {
		Tools []string `json:"tools"`
		Spare []string `json:"spare"`
		Note  string   `json:"note"`
	}
	for end := strings.LastIndex(text, "}"); end >= 0; end = strings.LastIndex(text[:end], "}") {
		for start := strings.LastIndex(text[:end], "{"); start >= 0; start = strings.LastIndex(text[:start], "{") {
			var c choice
			if json.Unmarshal([]byte(text[start:end+1]), &c) == nil && (c.Tools != nil || strings.Contains(text[start:end+1], `"tools"`)) {
				return append(c.Tools, c.Spare...), c.Note, nil
			}
		}
	}
	return nil, "", fmt.Errorf("no JSON in the answer")
}
