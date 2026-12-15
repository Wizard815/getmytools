// Package server is getmytools' front: an MCP server (HTTP and stdio)
// that shows the working model three helper tools plus what it holds, and
// a small JSON API for harnesses that are not MCP clients.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/toolbox"
)

// Caller is one harness with its own key and allow list.
type Caller struct {
	Name  string
	Allow []string // shelf-name patterns; empty = nothing
	Admin bool     // may wipe memory
	key   [32]byte
}

// SetKey keeps only the key's hash.
func (c *Caller) SetKey(k string) { c.key = sha256.Sum256([]byte(k)) }

func (c *Caller) allowed(name string) bool { return toolbox.Match(c.Allow, name) }

// Server holds sessions and answers MCP.
type Server struct {
	Box    *toolbox.Box
	Picker *picker.Picker
	Mem    *memory.Store

	Callers []*Caller
	// Always lists tools every session holds from the start (patterns).
	Always []string
	// MaxHeld caps the tools a session holds (not counting Always); the
	// one used longest ago goes back first.
	MaxHeld int
	// WarmMin and WarmShare: after WarmMin sessions, tools a caller used in
	// at least WarmShare of them come in the starter kit. 0 = no kit.
	WarmMin   int
	WarmShare float64
	Idle      time.Duration

	mu       sync.Mutex
	smu      sync.Mutex // guards the inside of sessions
	sessions map[string]*session
}

// Init readies the server.
func (sv *Server) Init() {
	sv.sessions = map[string]*session{}
}

// Run sweeps idle sessions and saves memory until ctx ends.
func (sv *Server) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sv.mu.Lock()
			var ids []string
			for id := range sv.sessions {
				ids = append(ids, id)
			}
			sv.mu.Unlock()
			for _, id := range ids {
				sv.endSession(id)
			}
			sv.Mem.Save()
			return
		case <-t.C:
			sv.sweep()
			sv.Mem.Save()
		}
	}
}

// Auth finds the caller for a key.
func (sv *Server) Auth(key string) *Caller {
	if key == "" {
		return nil
	}
	h := sha256.Sum256([]byte(key))
	var found *Caller
	for _, c := range sv.Callers {
		if subtle.ConstantTimeCompare(h[:], c.key[:]) == 1 {
			found = c
		}
	}
	return found
}

func (sv *Server) always(c *Caller, name string) bool {
	return toolbox.Match(sv.Always, name) && c.allowed(name)
}

// The helper tools.
const (
	toolGet  = "get_tool"
	toolUse  = "use_tool"
	toolBack = "put_back"
)

func (sv *Server) metaTools() []mcp.Tool {
	var shelves []string
	for _, s := range sv.Box.Shelves() {
		if s.Tools > 0 {
			shelves = append(shelves, fmt.Sprintf("%s (%d)", s.Server, s.Tools))
		}
	}
	shelf := ""
	if len(shelves) > 0 {
		shelf = " The toolbox has: " + strings.Join(shelves, ", ") + "."
	}
	return []mcp.Tool{
		{Name: toolGet, Description: "You hold only a few tools. When you need one you don't have, ask here: say what you want to do and on what. A helper hands you the fitting tools (usually one to three) from the whole toolbox; they show up in your tool list, and use_tool can always call them." + shelf,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"want":{"type":"string","description":"what you want to do, in plain words (\"read the last errors\", \"restart a container\")"},"on":{"type":"string","description":"what it is on, if it matters (\"plex\", \"the Unraid box\")"},"max":{"type":"integer","description":"most tools to get (default 3)"}},"required":["want"]}`),
			Annotations: map[string]any{"readOnlyHint": true}},
		{Name: toolUse, Description: "Call a tool you were handed by name, with its arguments. Use this when a handed tool does not show in your tool list.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"arguments":{"type":"object"}},"required":["name"]}`)},
		{Name: toolBack, Description: "Give back tools you are done with, to keep your hands free.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"names":{"type":"array","items":{"type":"string"}}},"required":["names"]}`),
			Annotations: map[string]any{"readOnlyHint": true}},
	}
}

// Visible is what a session's tool list shows.
func (sv *Server) Visible(s *session) []mcp.Tool {
	out := sv.metaTools()
	seen := map[string]bool{}
	for _, e := range sv.Box.All() {
		if sv.always(s.caller, e.Name) {
			out = append(out, e.Tool)
			seen[e.Name] = true
		}
	}
	sv.smu.Lock()
	names := s.heldNames()
	sv.smu.Unlock()
	for _, n := range names {
		if seen[n] || !s.caller.allowed(n) {
			continue
		}
		if e, ok := sv.Box.Get(n); ok {
			out = append(out, e.Tool)
		}
	}
	return out
}

// Given is a handed tool as the API shows it.
type Given struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// GetResult is the answer to get_tool.
type GetResult struct {
	Session string   `json:"session"`
	Tools   []Given  `json:"tools"`
	Already []string `json:"already,omitempty"` // asked-for tools the chat holds already
	By      string   `json:"by"`
	Note    string   `json:"note,omitempty"`
	Near    []string `json:"near,omitempty"`
	changed bool
}

// Get runs one ask for tools in a session.
func (sv *Server) Get(ctx context.Context, s *session, want, on string, max int) GetResult {
	want, on = clip(want, 500), clip(on, 200)
	sv.smu.Lock()
	heldNow := s.heldNames()
	recent := append([]string(nil), s.asks...)
	sv.smu.Unlock()
	for _, e := range sv.Box.All() {
		if sv.always(s.caller, e.Name) {
			heldNow = append(heldNow, e.Name)
		}
	}
	p := sv.Picker.Pick(ctx, picker.Ask{Want: want, On: on, Allowed: s.caller.allowed, Held: heldNow, Recent: recent, Max: max})
	ask := strings.TrimSpace(want + " " + on)
	sv.Mem.Log(memory.Event{Kind: "ask", Caller: s.caller.Name, Session: s.id, Ask: ask, Tools: p.Tools, By: p.By, Note: p.Note})

	res := GetResult{Session: s.id, By: p.By, Note: p.Note, Near: p.Near}
	sv.smu.Lock()
	defer sv.smu.Unlock()
	s.asks = append(s.asks, clip(ask, 160))
	if len(s.asks) > 20 {
		s.asks = s.asks[len(s.asks)-20:]
	}
	now := time.Now()
	var fresh []string
	for _, n := range p.Tools {
		e, ok := sv.Box.Get(n)
		if !ok || !s.caller.allowed(n) { // the wall, again
			continue
		}
		if h := s.held[n]; h != nil || sv.always(s.caller, n) {
			res.Already = append(res.Already, n)
			if h != nil {
				h.last = now
			}
		} else {
			s.held[n] = &held{ask: ask, words: p.Words, at: now, last: now}
			fresh = append(fresh, n)
			res.changed = true
		}
		res.Tools = append(res.Tools, Given{Name: n, Description: e.Tool.Description, InputSchema: e.Tool.InputSchema})
	}
	sv.Mem.Given(fresh)
	if len(fresh) > 0 {
		sv.Mem.Log(memory.Event{Kind: "give", Caller: s.caller.Name, Session: s.id, Ask: ask, Tools: fresh, By: p.By})
	}
	// Too much in hand: the one used longest ago goes back.
	for sv.MaxHeld > 0 && len(s.held) > sv.MaxHeld {
		var oldest string
		var at time.Time
		for n, h := range s.held {
			if contains(fresh, n) {
				continue
			}
			if oldest == "" || h.last.Before(at) {
				oldest, at = n, h.last
			}
		}
		if oldest == "" {
			break
		}
		sv.drop(s, oldest)
		res.changed = true
	}
	return res
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > n {
		return string([]rune(s)[:n])
	}
	return s
}

// errNotHeld is the answer for a tool the session does not hold.
func errNotHeld(name string) string {
	return fmt.Sprintf("You don't hold %q. Ask get_tool for it first (say what you want to do).", name)
}

// Call runs a held tool. The caller's allow list is checked again here.
func (sv *Server) Call(ctx context.Context, s *session, name string, args json.RawMessage) (json.RawMessage, error, bool) {
	sv.smu.Lock()
	h := s.held[name]
	ok := (h != nil || sv.always(s.caller, name)) && s.caller.allowed(name)
	sv.smu.Unlock()
	if !ok {
		return nil, nil, false
	}
	res, err := sv.Box.Call(ctx, name, args)
	failed := err != nil || isErrResult(res)
	sv.smu.Lock()
	first := !s.used[name]
	s.used[name] = true
	var words []string
	if h != nil {
		h.calls++
		h.last = time.Now()
		words = h.words
	}
	sv.smu.Unlock()
	sv.Mem.Called(name, words, first, failed)
	if first {
		sv.Mem.Log(memory.Event{Kind: "use", Caller: s.caller.Name, Session: s.id, Tools: []string{name}})
	}
	return res, err, true
}

func isErrResult(raw json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
	}
	json.Unmarshal(raw, &r)
	return r.IsError
}

// PutBack gives tools back.
func (sv *Server) PutBack(s *session, names []string) (back []string, changed bool) {
	sv.smu.Lock()
	defer sv.smu.Unlock()
	for _, n := range names {
		if s.held[n] != nil {
			sv.drop(s, n)
			back = append(back, n)
			changed = true
		}
	}
	sort.Strings(back)
	return back, changed
}

// getText is get_tool's answer for the model.
func getText(r GetResult) string {
	var b strings.Builder
	if len(r.Tools) == 0 {
		b.WriteString("No tool in the toolbox fits that.")
		if r.Note != "" {
			b.WriteString(" (" + r.Note + ")")
		}
		if len(r.Near) > 0 {
			b.WriteString(" Close ones: " + strings.Join(r.Near, ", ") + ". Ask again with other words if one of them is what you meant.")
		}
		return b.String()
	}
	var ns []string
	for _, t := range r.Tools {
		ns = append(ns, t.Name)
	}
	fmt.Fprintf(&b, "Here you go: %s.", strings.Join(ns, ", "))
	if r.Note != "" {
		fmt.Fprintf(&b, " (%s)", r.Note)
	}
	b.WriteString(" They are in your tool list now. If they don't show there, call them with use_tool {\"name\": ..., \"arguments\": {...}}.\n")
	for _, t := range r.Tools {
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage("{}")
		}
		fmt.Fprintf(&b, "\n%s: %s\narguments: %s\n", t.Name, clip(t.Description, 600), compact(schema))
	}
	return b.String()
}

func compact(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
