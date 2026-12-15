// Package memory is the picker's global memory: which tools get used,
// which words led to them, which go together, and which get handed over
// and never touched. It is one JSON file, plus a picks log (JSON lines)
// that a later fine-tune can learn from.
package memory

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ToolStat counts one tool.
type ToolStat struct {
	Given    int       `json:"given"`  // times handed over
	Used     int       `json:"used"`   // handed and then used at least once
	Unused   int       `json:"unused"` // handed and never used
	Calls    int       `json:"calls"`  // every call
	Failed   int       `json:"failed"` // calls that came back as errors
	LastUsed time.Time `json:"last_used,omitempty"`
}

// CallerStat counts one caller's sessions.
type CallerStat struct {
	Sessions     int            `json:"sessions"`
	ToolSessions map[string]int `json:"tool_sessions"` // sessions in which the tool was used
}

type data struct {
	Version int                           `json:"version"`
	Tools   map[string]*ToolStat          `json:"tools"`
	Words   map[string]map[string]float64 `json:"words"` // word -> tool -> weight
	Pairs   map[string]map[string]int     `json:"pairs"` // tool -> tool -> sessions used together
	Callers map[string]*CallerStat        `json:"callers"`
}

// Store is the global memory. A nil *Store is a memory that forgets
// everything, so the picker works without one.
type Store struct {
	path, logPath string

	mu    sync.Mutex
	d     data
	dirty bool
	logF  *os.File
}

// Learning weights.
const (
	usedGain     = 1.0
	unusedLoss   = 0.5
	maxWordTools = 40 // tools kept per word
)

// Open loads (or starts) the memory in dir. An empty dir keeps it in RAM.
func Open(dir string) (*Store, error) {
	s := &Store{d: empty()}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s.path = filepath.Join(dir, "memory.json")
	s.logPath = filepath.Join(dir, "picks.jsonl")
	if b, err := os.ReadFile(s.path); err == nil {
		var d data
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, err
		}
		s.d = fill(d)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	s.logF = f
	return s, nil
}

func empty() data {
	return fill(data{})
}

func fill(d data) data {
	d.Version = 1
	if d.Tools == nil {
		d.Tools = map[string]*ToolStat{}
	}
	if d.Words == nil {
		d.Words = map[string]map[string]float64{}
	}
	if d.Pairs == nil {
		d.Pairs = map[string]map[string]int{}
	}
	if d.Callers == nil {
		d.Callers = map[string]*CallerStat{}
	}
	return d
}

func (s *Store) tool(name string) *ToolStat {
	t := s.d.Tools[name]
	if t == nil {
		t = &ToolStat{}
		s.d.Tools[name] = t
	}
	return t
}

func (s *Store) caller(name string) *CallerStat {
	c := s.d.Callers[name]
	if c == nil {
		c = &CallerStat{ToolSessions: map[string]int{}}
		s.d.Callers[name] = c
	}
	return c
}

// Event is one line of the picks log.
type Event struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"` // ask, give, use, unused, session
	Caller  string    `json:"caller"`
	Session string    `json:"session,omitempty"`
	Ask     string    `json:"ask,omitempty"`
	Tools   []string  `json:"tools,omitempty"`
	By      string    `json:"by,omitempty"` // model, words, memory
	Note    string    `json:"note,omitempty"`
}

// Log adds an event to the picks log.
func (s *Store) Log(e Event) {
	if s == nil || s.logF == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	b, _ := json.Marshal(e)
	s.mu.Lock()
	s.logF.Write(append(b, '\n'))
	s.mu.Unlock()
}

// Given notes that tools were handed over.
func (s *Store) Given(tools []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range tools {
		s.tool(t).Given++
	}
	s.dirty = true
}

// Called notes every call of a tool. first is the first call of a tool
// since it was handed over: then the words of the ask that brought it
// learn to point at it.
func (s *Store) Called(tool string, words []string, first, failed bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tool(tool)
	t.Calls++
	t.LastUsed = time.Now().UTC()
	if failed {
		t.Failed++
	}
	if first {
		t.Used++
		for _, w := range words {
			m := s.d.Words[w]
			if m == nil {
				m = map[string]float64{}
				s.d.Words[w] = m
			}
			m[tool] += usedGain
			trim(m)
		}
	}
	s.dirty = true
}

// Unused notes a tool handed over and given back without a single call:
// the words that asked for it point at it a bit less.
func (s *Store) Unused(tool string, words []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tool(tool).Unused++
	for _, w := range words {
		if m := s.d.Words[w]; m != nil {
			m[tool] -= unusedLoss
			if m[tool] <= 0 {
				delete(m, tool)
			}
			if len(m) == 0 {
				delete(s.d.Words, w)
			}
		}
	}
	s.dirty = true
}

func trim(m map[string]float64) {
	if len(m) <= maxWordTools {
		return
	}
	type kv struct {
		k string
		v float64
	}
	all := make([]kv, 0, len(m))
	for k, v := range m {
		all = append(all, kv{k, v})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].v > all[j].v })
	for _, x := range all[maxWordTools:] {
		delete(m, x.k)
	}
}

// SessionDone notes which tools one session of a caller used.
func (s *Store) SessionDone(caller string, used []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.caller(caller)
	c.Sessions++
	for i, a := range used {
		c.ToolSessions[a]++
		for _, b := range used[i+1:] {
			s.pair(a, b)
			s.pair(b, a)
		}
	}
	s.dirty = true
}

func (s *Store) pair(a, b string) {
	m := s.d.Pairs[a]
	if m == nil {
		m = map[string]int{}
		s.d.Pairs[a] = m
	}
	m[b]++
}

// Hints is what memory knows about an ask, per tool.
type Hints struct {
	Words map[string]float64 // learned word weight
	Pals  map[string]float64 // used together with tools held now
	Pop   map[string]float64 // how often it's used at all (log)
	Waste map[string]float64 // share of hand-overs never used
}

// Hint gathers memory for an ask's words and the tools a session holds.
func (s *Store) Hint(words []string, held []string) Hints {
	h := Hints{Words: map[string]float64{}, Pals: map[string]float64{}, Pop: map[string]float64{}, Waste: map[string]float64{}}
	if s == nil {
		return h
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range words {
		for t, v := range s.d.Words[w] {
			h.Words[t] += v
		}
	}
	for _, a := range held {
		for b, n := range s.d.Pairs[a] {
			h.Pals[b] += float64(n)
		}
	}
	for name, t := range s.d.Tools {
		h.Pop[name] = math.Log1p(float64(t.Used))
		if t.Given >= 3 {
			h.Waste[name] = float64(t.Unused) / float64(t.Given)
		}
	}
	return h
}

// Starter gives the tools a caller used in at least share of its
// sessions, once it has had min sessions: the kit it gets up front.
func (s *Store) Starter(caller string, min int, share float64) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.d.Callers[caller]
	if c == nil || c.Sessions < min {
		return nil
	}
	var out []string
	for t, n := range c.ToolSessions {
		if float64(n)/float64(c.Sessions) >= share {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if c.ToolSessions[out[i]] != c.ToolSessions[out[j]] {
			return c.ToolSessions[out[i]] > c.ToolSessions[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// ToolReport is one row of the memory report.
type ToolReport struct {
	Tool string `json:"tool"`
	ToolStat
	TopWords []string `json:"top_words,omitempty"`
}

// Report is what the memory knows, for people.
type Report struct {
	Tools   []ToolReport           `json:"tools"`
	Callers map[string]*CallerStat `json:"callers"`
}

// Report sums up the memory, most used first.
func (s *Store) Report() Report {
	r := Report{Callers: map[string]*CallerStat{}}
	if s == nil {
		return r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	words := map[string][]struct {
		w string
		v float64
	}{}
	for w, m := range s.d.Words {
		for t, v := range m {
			words[t] = append(words[t], struct {
				w string
				v float64
			}{w, v})
		}
	}
	for name, t := range s.d.Tools {
		row := ToolReport{Tool: name, ToolStat: *t}
		ws := words[name]
		sort.Slice(ws, func(i, j int) bool { return ws[i].v > ws[j].v || (ws[i].v == ws[j].v && ws[i].w < ws[j].w) })
		for i := 0; i < len(ws) && i < 6; i++ {
			row.TopWords = append(row.TopWords, ws[i].w)
		}
		r.Tools = append(r.Tools, row)
	}
	sort.Slice(r.Tools, func(i, j int) bool {
		a, b := r.Tools[i], r.Tools[j]
		if a.Calls != b.Calls {
			return a.Calls > b.Calls
		}
		return a.Tool < b.Tool
	})
	for k, v := range s.d.Callers {
		c := *v
		c.ToolSessions = map[string]int{}
		for t, n := range v.ToolSessions {
			c.ToolSessions[t] = n
		}
		r.Callers[k] = &c
	}
	return r
}

// Forget drops what memory knows about one tool (or everything for "*").
func (s *Store) Forget(tool string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tool == "*" {
		s.d = empty()
		s.dirty = true
		return
	}
	delete(s.d.Tools, tool)
	delete(s.d.Pairs, tool)
	for _, m := range s.d.Pairs {
		delete(m, tool)
	}
	for w, m := range s.d.Words {
		delete(m, tool)
		if len(m) == 0 {
			delete(s.d.Words, w)
		}
	}
	for _, c := range s.d.Callers {
		delete(c.ToolSessions, tool)
	}
	s.dirty = true
}

// Save writes the memory if it changed.
func (s *Store) Save() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(s.d)
	s.dirty = false
	s.mu.Unlock()
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Close saves and closes the log.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	err := s.Save()
	if s.logF != nil {
		s.logF.Close()
	}
	return err
}
