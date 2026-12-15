package server

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"time"

	"github.com/wizard815/getmytools/internal/memory"
)

type held struct {
	ask   string
	words []string
	at    time.Time
	last  time.Time
	calls int
	kit   bool // handed at the start from memory, not asked for
}

type session struct {
	id     string
	caller *Caller
	held   map[string]*held
	asks   []string
	used   map[string]bool
	last   time.Time
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *session) heldNames() []string {
	out := make([]string, 0, len(s.held))
	for n := range s.held {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// newSession starts a session; the caller's starter kit comes along when
// memory knows it.
func (sv *Server) newSession(c *Caller, id string) *session {
	if id == "" {
		id = newID()
	}
	s := &session{id: id, caller: c, held: map[string]*held{}, used: map[string]bool{}, last: time.Now()}
	if sv.WarmMin > 0 {
		now := time.Now()
		for _, t := range sv.Mem.Starter(c.Name, sv.WarmMin, sv.WarmShare) {
			if len(s.held) >= sv.kitMax() {
				break
			}
			if _, ok := sv.Box.Get(t); ok && c.allowed(t) && !sv.always(c, t) {
				s.held[t] = &held{ask: "(starter kit)", at: now, last: now, kit: true}
			}
		}
		if len(s.held) > 0 {
			sv.Mem.Log(memory.Event{Kind: "kit", Caller: c.Name, Session: id, Tools: s.heldNames()})
		}
	}
	sv.mu.Lock()
	sv.sessions[id] = s
	sv.mu.Unlock()
	return s
}

func (sv *Server) kitMax() int {
	if sv.MaxHeld > 0 {
		return min(sv.MaxHeld/2, 6)
	}
	return 6
}

func (sv *Server) session(id string) *session {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	s := sv.sessions[id]
	if s != nil {
		s.last = time.Now()
	}
	return s
}

// drop takes a tool back. A tool never used teaches memory that the ask's
// words do not point at it.
func (sv *Server) drop(s *session, name string) {
	h := s.held[name]
	if h == nil {
		return
	}
	delete(s.held, name)
	if h.calls == 0 && !h.kit {
		sv.Mem.Unused(name, h.words)
		sv.Mem.Log(memory.Event{Kind: "unused", Caller: s.caller.Name, Session: s.id, Ask: h.ask, Tools: []string{name}})
	}
}

// endSession closes a session and tells memory what it used.
func (sv *Server) endSession(id string) {
	sv.mu.Lock()
	s := sv.sessions[id]
	delete(sv.sessions, id)
	sv.mu.Unlock()
	if s == nil {
		return
	}
	sv.smu.Lock()
	defer sv.smu.Unlock()
	for _, n := range s.heldNames() {
		sv.drop(s, n)
	}
	var used []string
	for n := range s.used {
		used = append(used, n)
	}
	sort.Strings(used)
	if len(used) > 0 || len(s.asks) > 0 {
		sv.Mem.SessionDone(s.caller.Name, used)
		sv.Mem.Log(memory.Event{Kind: "session", Caller: s.caller.Name, Session: s.id, Tools: used})
	}
}

// sweep ends sessions idle longer than Idle.
func (sv *Server) sweep() {
	cut := time.Now().Add(-sv.idle())
	var old []string
	sv.mu.Lock()
	for id, s := range sv.sessions {
		if s.last.Before(cut) {
			old = append(old, id)
		}
	}
	sv.mu.Unlock()
	for _, id := range old {
		sv.endSession(id)
	}
}

func (sv *Server) idle() time.Duration {
	if sv.Idle > 0 {
		return sv.Idle
	}
	return 2 * time.Hour
}
