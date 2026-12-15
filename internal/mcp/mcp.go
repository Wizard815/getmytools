// Package mcp holds the MCP wire types and the two upstream clients
// getmytools uses to reach the tools it holds: streamable HTTP and stdio.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ProtocolVersion is the MCP revision getmytools speaks.
const ProtocolVersion = "2025-06-18"

// Tool is one MCP tool as tools/list gives it.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
}

// Req is a JSON-RPC request or notification.
type Req struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Err is a JSON-RPC error.
type Err struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Err) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// Resp is a JSON-RPC response.
type Resp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Err            `json:"error,omitempty"`
}

// Upstream is a server whose tools getmytools holds.
type Upstream interface {
	List(ctx context.Context) ([]Tool, error)
	Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)
	Close() error
}

// TextResult is a tools/call result with one text block.
func TextResult(text string, isErr bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isErr,
	}
}

func listAll(ctx context.Context, call func(context.Context, string, any) (json.RawMessage, error)) ([]Tool, error) {
	var out []Tool
	cursor := ""
	for page := 0; page < 50; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		out = append(out, res.Tools...)
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
	return out, nil
}

func initParams() map[string]any {
	return map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "getmytools", "version": "0.1"},
	}
}

// HTTP is a streamable-HTTP MCP client. Answers may come as JSON or as
// a short event stream.
type HTTP struct {
	URL     string
	Headers map[string]string
	Client  *http.Client

	mu      sync.Mutex
	session string
	ready   bool
	next    atomic.Int64
}

func (h *HTTP) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (h *HTTP) post(ctx context.Context, body any, wantID string) (json.RawMessage, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	for k, v := range h.Headers {
		req.Header.Set(k, v)
	}
	h.mu.Lock()
	if h.session != "" {
		req.Header.Set("Mcp-Session-Id", h.session)
	}
	h.mu.Unlock()
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		h.mu.Lock()
		h.session = sid
		h.mu.Unlock()
	}
	if resp.StatusCode == http.StatusNotFound && h.session != "" {
		return nil, errSessionGone
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, fmt.Errorf("%s: %s %s", h.URL, resp.Status, strings.TrimSpace(string(msg)))
	}
	if wantID == "" {
		return nil, nil
	}
	data := io.LimitReader(resp.Body, 64<<20)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(data)
		sc.Buffer(make([]byte, 64*1024), 64<<20)
		var buf strings.Builder
		flush := func() (json.RawMessage, bool, error) {
			s := buf.String()
			buf.Reset()
			if s == "" {
				return nil, false, nil
			}
			var r Resp
			if json.Unmarshal([]byte(s), &r) != nil || string(r.ID) != wantID {
				return nil, false, nil
			}
			if r.Error != nil {
				return nil, true, r.Error
			}
			return r.Result, true, nil
		}
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") {
				buf.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
				continue
			}
			if line == "" {
				if res, ok, err := flush(); ok {
					return res, err
				}
			}
		}
		if res, ok, err := flush(); ok {
			return res, err
		}
		return nil, fmt.Errorf("%s: stream ended without an answer", h.URL)
	}
	var r Resp
	if err := json.NewDecoder(data).Decode(&r); err != nil {
		return nil, fmt.Errorf("%s: %w", h.URL, err)
	}
	if r.Error != nil {
		return nil, r.Error
	}
	return r.Result, nil
}

var errSessionGone = errors.New("session gone")

func (h *HTTP) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := h.next.Add(1)
	idStr := fmt.Sprint(id)
	return h.post(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, idStr)
}

func (h *HTTP) ensure(ctx context.Context) error {
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if ready {
		return nil
	}
	if _, err := h.rpc(ctx, "initialize", initParams()); err != nil {
		return err
	}
	if _, err := h.post(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, ""); err != nil {
		return err
	}
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
	return nil
}

func (h *HTTP) do(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := h.ensure(ctx); err != nil {
		return nil, err
	}
	res, err := h.rpc(ctx, method, params)
	if errors.Is(err, errSessionGone) {
		h.mu.Lock()
		h.session, h.ready = "", false
		h.mu.Unlock()
		if err := h.ensure(ctx); err != nil {
			return nil, err
		}
		return h.rpc(ctx, method, params)
	}
	return res, err
}

// List gives every tool the server offers.
func (h *HTTP) List(ctx context.Context) ([]Tool, error) { return listAll(ctx, h.do) }

// Call runs one tool and gives back its raw result.
func (h *HTTP) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return h.do(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

// Close ends the upstream session.
func (h *HTTP) Close() error {
	h.mu.Lock()
	sid := h.session
	h.session, h.ready = "", false
	h.mu.Unlock()
	if sid == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete, h.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Mcp-Session-Id", sid)
	for k, v := range h.Headers {
		req.Header.Set(k, v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := h.client().Do(req.WithContext(ctx))
	if err == nil {
		resp.Body.Close()
	}
	return nil
}

// Stdio is an MCP client for a server started as a local command.
type Stdio struct {
	Command []string
	Env     []string // extra KEY=VALUE pairs

	mu      sync.Mutex
	cmd     *exec.Cmd
	in      io.WriteCloser
	pending map[string]chan Resp
	wmu     sync.Mutex
	next    atomic.Int64
	dead    chan struct{}
}

func (s *Stdio) start(ctx context.Context) error {
	s.mu.Lock()
	if s.cmd != nil {
		select {
		case <-s.dead:
			s.cmd = nil
		default:
			s.mu.Unlock()
			return nil
		}
	}
	if len(s.Command) == 0 {
		s.mu.Unlock()
		return errors.New("stdio server has no command")
	}
	cmd := exec.Command(s.Command[0], s.Command[1:]...)
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.Stderr = io.Discard
	in, err := cmd.StdinPipe()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if err := cmd.Start(); err != nil {
		s.mu.Unlock()
		return err
	}
	s.cmd, s.in = cmd, in
	s.pending = map[string]chan Resp{}
	s.dead = make(chan struct{})
	dead := s.dead
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64*1024), 64<<20)
		for sc.Scan() {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *Err            `json:"error"`
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if m.Method != "" {
				if len(m.ID) > 0 { // a request from the server: we offer nothing
					s.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": Err{-32601, "not supported"}})
				}
				continue
			}
			s.mu.Lock()
			ch := s.pending[string(m.ID)]
			delete(s.pending, string(m.ID))
			s.mu.Unlock()
			if ch != nil {
				ch <- Resp{ID: m.ID, Result: m.Result, Error: m.Error}
			}
		}
		cmd.Wait()
		close(dead)
	}()
	s.mu.Unlock()
	if _, err := s.rpc(ctx, "initialize", initParams()); err != nil {
		return err
	}
	return s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
}

func (s *Stdio) send(v any) error {
	b, _ := json.Marshal(v)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.in.Write(append(b, '\n'))
	return err
}

func (s *Stdio) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.next.Add(1)
	key := fmt.Sprint(id)
	ch := make(chan Resp, 1)
	s.mu.Lock()
	s.pending[key] = ch
	dead := s.dead
	s.mu.Unlock()
	if err := s.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.Error != nil {
			return nil, r.Error
		}
		return r.Result, nil
	case <-dead:
		return nil, fmt.Errorf("%s stopped", s.Command[0])
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *Stdio) do(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := s.start(ctx); err != nil {
		return nil, err
	}
	return s.rpc(ctx, method, params)
}

// List gives every tool the server offers.
func (s *Stdio) List(ctx context.Context) ([]Tool, error) { return listAll(ctx, s.do) }

// Call runs one tool.
func (s *Stdio) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	return s.do(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

// Close stops the command.
func (s *Stdio) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil {
		return nil
	}
	s.in.Close()
	if s.cmd.Process != nil {
		s.cmd.Process.Kill()
	}
	s.cmd = nil
	return nil
}
