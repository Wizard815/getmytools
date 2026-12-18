// Package toolbox holds every tool from every upstream server: the full
// shelf the picker hands tools from. Names are "<server>__<tool>".
package toolbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/getmytools/internal/mcp"
)

// Sep joins a server name and a tool name.
const Sep = "__"

// Server is one upstream whose tools go on the shelf.
type Server struct {
	Name   string
	Client mcp.Upstream
	// Hide lists tool-name patterns (path.Match) never put on the shelf.
	Hide []string
	// About says in one line what this server is for and what it covers
	// ("the Unraid server RaidLab only"). The decision model reads it.
	About string
}

// Entry is one tool on the shelf.
type Entry struct {
	Name   string // server__tool, what callers see
	Server string
	Orig   string // the upstream's own name
	Tool   mcp.Tool
}

// Box is the full shelf.
type Box struct {
	servers map[string]*Server
	order   []string

	mu      sync.RWMutex
	tools   map[string]*Entry
	errs    map[string]string
	updated time.Time
}

// New makes a box for these servers. Call Refresh to fill it.
func New(servers []*Server) *Box {
	b := &Box{servers: map[string]*Server{}, tools: map[string]*Entry{}, errs: map[string]string{}}
	for _, s := range servers {
		b.servers[s.Name] = s
		b.order = append(b.order, s.Name)
	}
	return b
}

// Refresh asks every server for its tools. A server that fails keeps the
// tools it had last time.
func (b *Box) Refresh(ctx context.Context) {
	type got struct {
		name  string
		tools []mcp.Tool
		err   error
	}
	ch := make(chan got, len(b.order))
	for _, name := range b.order {
		s := b.servers[name]
		go func() {
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			t, err := s.Client.List(c)
			ch <- got{s.Name, t, err}
		}()
	}
	results := map[string]got{}
	for range b.order {
		g := <-ch
		results[g.name] = g
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, name := range b.order {
		g := results[name]
		if g.err != nil {
			b.errs[name] = g.err.Error()
			log.Printf("toolbox: %s: %v (keeping its old tools)", name, g.err)
			continue
		}
		delete(b.errs, name)
		for k, e := range b.tools {
			if e.Server == name {
				delete(b.tools, k)
			}
		}
		for _, t := range g.tools {
			if hidden(b.servers[name].Hide, t.Name) {
				continue
			}
			full := name + Sep + t.Name
			t2 := t
			t2.Name = full
			b.tools[full] = &Entry{Name: full, Server: name, Orig: t.Name, Tool: t2}
		}
	}
	b.updated = time.Now()
}

func hidden(pats []string, name string) bool {
	for _, p := range pats {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// Get finds a tool by its shelf name.
func (b *Box) Get(name string) (*Entry, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	e, ok := b.tools[name]
	return e, ok
}

// All gives every tool, sorted by name.
func (b *Box) All() []*Entry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]*Entry, 0, len(b.tools))
	for _, e := range b.tools {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Shelf is one server's line in the shelf summary.
type Shelf struct {
	Server string `json:"server"`
	About  string `json:"about,omitempty"`
	Tools  int    `json:"tools"`
	Error  string `json:"error,omitempty"`
}

// Shelves sums up the box per server.
func (b *Box) Shelves() []Shelf {
	b.mu.RLock()
	defer b.mu.RUnlock()
	n := map[string]int{}
	for _, e := range b.tools {
		n[e.Server]++
	}
	out := []Shelf{}
	for _, name := range b.order {
		out = append(out, Shelf{Server: name, About: b.servers[name].About, Tools: n[name], Error: b.errs[name]})
	}
	return out
}

// Call runs a tool on its server.
func (b *Box) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	e, ok := b.Get(name)
	if !ok {
		return nil, fmt.Errorf("no tool %q in the toolbox", name)
	}
	s := b.servers[e.Server]
	return s.Client.Call(ctx, e.Orig, args)
}

// Close closes every upstream.
func (b *Box) Close() {
	for _, s := range b.servers {
		s.Client.Close()
	}
}

// Match tells whether a shelf name matches any of the patterns. A pattern
// is a path.Match glob ("radio__*", "*__read_log", "*").
func Match(pats []string, name string) bool {
	for _, p := range pats {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}
