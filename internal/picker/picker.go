// Package picker is the decision model: the helper who holds the whole
// toolbox and hands the working model only the tools an ask needs.
//
// It ranks every allowed tool by the ask's words (BM25), by meaning
// (embeddings, if set), and by what memory learned, then lets a small
// model choose from the best few. Whatever the model says, only tools
// from that short list, and at most Max of them, are handed over.
package picker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/toolbox"
)

// Picker hands tools over.
type Picker struct {
	Box   *toolbox.Box
	Mem   *memory.Store
	Model *Model // the decision model; nil = words and memory only
	Embed *Model // embedding model; nil = words only
	// Max tools per ask (default 3), Short how many make the short list
	// the model chooses from (default 12).
	Max, Short int
	// Full: when the caller may use at most this many tools, the model
	// sees all of them (one line each), not just the short list. This is
	// the "middle man holds all hundred" mode. 0 = 150; -1 = never.
	Full int
	// FastAt is the learned weight at which memory alone answers a
	// well-known ask without asking the model (0 = never).
	FastAt float64

	emu  sync.Mutex
	vecs map[string]vec // tool name -> doc vector
}

type vec struct {
	hash string
	v    []float64
}

// Ask is one request for tools.
type Ask struct {
	Want    string // what the model wants to do
	On      string // on what (optional)
	Allowed func(name string) bool
	Held    []string // tools the chat holds now
	Recent  []string // earlier asks in this chat, oldest first
	Max     int
}

// Pick is the answer.
type Pick struct {
	Tools []string `json:"tools"`
	By    string   `json:"by"`             // model, words, memory, none
	Note  string   `json:"note,omitempty"` // the model's reason, or why nothing
	Near  []string `json:"near,omitempty"` // close tools when nothing was handed
	Words []string `json:"-"`
}

// Scored is one ranked tool.
type Scored struct {
	Name  string  `json:"name"`
	Score float64 `json:"score"`
	Text  float64 `json:"text"`
	Mean  float64 `json:"meaning"`
	Mem   float64 `json:"memory"`
}

func (p *Picker) max(a Ask) int {
	n := a.Max
	if n <= 0 || (p.Max > 0 && n > p.Max) {
		n = p.Max
	}
	if n <= 0 {
		n = 3
	}
	return n
}

func (p *Picker) full() int {
	switch {
	case p.Full < 0:
		return 0
	case p.Full == 0:
		return 150
	}
	return p.Full
}

func (p *Picker) allowed(a Ask) []*toolbox.Entry {
	var out []*toolbox.Entry
	for _, e := range p.Box.All() {
		if a.Allowed == nil || a.Allowed(e.Name) {
			out = append(out, e)
		}
	}
	return out
}

func (p *Picker) short() int {
	if p.Short > 0 {
		return p.Short
	}
	return 12
}

// doc is the text a tool is searched by.
func doc(e *toolbox.Entry) string {
	var b strings.Builder
	b.WriteString(e.Server + " " + e.Orig + " " + e.Orig + " " + e.Tool.Title + " " + e.Tool.Description)
	for k := range props(e.Tool.InputSchema) {
		b.WriteString(" " + k)
	}
	return b.String()
}

// Rank scores every allowed tool for an ask, best first. Tools with no
// match at all (only popularity) are left out.
func (p *Picker) Rank(ctx context.Context, a Ask) []Scored {
	words := Unique(Words(a.Want + " " + a.On))
	tools := p.allowed(a)
	if len(tools) == 0 {
		return nil
	}
	// BM25 over the tools' text.
	docs := make([][]string, len(tools))
	df := map[string]int{}
	var total float64
	for i, e := range tools {
		docs[i] = Words(doc(e))
		total += float64(len(docs[i]))
		seen := map[string]bool{}
		for _, w := range docs[i] {
			if !seen[w] {
				seen[w] = true
				df[w]++
			}
		}
	}
	avg := total / float64(len(tools))
	n := float64(len(tools))
	const k1, bb = 1.2, 0.75
	mem := p.Mem.Hint(words, a.Held)
	mean := p.meaning(ctx, a, tools)
	var out []Scored
	for i, e := range tools {
		tf := map[string]int{}
		for _, w := range docs[i] {
			tf[w]++
		}
		var text float64
		for _, w := range words {
			f := float64(tf[w])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[w])+0.5)/(float64(df[w])+0.5))
			text += idf * f * (k1 + 1) / (f + k1*(1-bb+bb*float64(len(docs[i]))/avg))
		}
		learned := 2 * math.Log1p(mem.Words[e.Name])
		pals := 0.5 * math.Log1p(mem.Pals[e.Name])
		m := 0.0
		if mean != nil {
			m = mean[e.Name]
		}
		if text == 0 && learned == 0 && m < 0.3 {
			continue
		}
		s := Scored{Name: e.Name, Text: text, Mean: m, Mem: learned}
		s.Score = text + 4*m + learned + pals + 0.2*mem.Pop[e.Name] - 1.5*mem.Waste[e.Name]
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// meaning gives cosine similarity of the ask to each tool, or nil.
func (p *Picker) meaning(ctx context.Context, a Ask, tools []*toolbox.Entry) map[string]float64 {
	if p.Embed == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	p.emu.Lock()
	if p.vecs == nil {
		p.vecs = map[string]vec{}
	}
	var need []*toolbox.Entry
	var texts []string
	for _, e := range tools {
		d := doc(e)
		h := sha256.Sum256([]byte(d))
		hs := hex.EncodeToString(h[:8])
		if v, ok := p.vecs[e.Name]; !ok || v.hash != hs {
			need = append(need, e)
			texts = append(texts, d)
		}
	}
	p.emu.Unlock()
	for i := 0; i < len(need); i += 64 {
		j := min(i+64, len(need))
		vs, err := p.Embed.Embed(ctx, texts[i:j])
		if err != nil {
			log.Printf("picker: embeddings: %v (words only)", err)
			return nil
		}
		p.emu.Lock()
		for k, e := range need[i:j] {
			h := sha256.Sum256([]byte(texts[i+k]))
			p.vecs[e.Name] = vec{hex.EncodeToString(h[:8]), vs[k]}
		}
		p.emu.Unlock()
	}
	q, err := p.Embed.Embed(ctx, []string{strings.TrimSpace(a.Want + " " + a.On)})
	if err != nil {
		log.Printf("picker: embeddings: %v (words only)", err)
		return nil
	}
	out := map[string]float64{}
	p.emu.Lock()
	for _, e := range tools {
		out[e.Name] = dot(q[0], p.vecs[e.Name].v)
	}
	p.emu.Unlock()
	return out
}

// Pick chooses the tools for an ask.
func (p *Picker) Pick(ctx context.Context, a Ask) Pick {
	words := Unique(Words(a.Want + " " + a.On))
	max := p.max(a)
	ranked := p.Rank(ctx, a)
	short := ranked
	if len(short) > p.short() {
		short = short[:p.short()]
	}
	// Memory knows this ask well: no need to ask the model.
	if len(short) > 0 && p.FastAt > 0 && short[0].Mem >= 2*math.Log1p(p.FastAt) {
		var got []string
		for _, s := range short {
			if s.Mem >= 2*math.Log1p(p.FastAt) && s.Mem >= short[0].Mem/2 && len(got) < max {
				got = append(got, s.Name)
			}
		}
		return Pick{Tools: got, By: "memory", Note: "asked like this before", Words: words}
	}
	if p.Model != nil {
		var list []*toolbox.Entry
		all := p.allowed(a)
		if len(all) <= p.full() {
			list = all // the middle man sees the whole toolbox
		} else {
			for _, s := range short {
				if e, ok := p.Box.Get(s.Name); ok {
					list = append(list, e)
				}
			}
		}
		if len(list) > 0 {
			got, note, err := p.ask(ctx, a, list, short, max)
			if err == nil {
				if len(got) == 0 {
					return Pick{By: "model", Note: orStr(note, "none of the tools fits"), Near: names(short, 5), Words: words}
				}
				return Pick{Tools: got, By: "model", Note: note, Words: words}
			}
			log.Printf("picker: model: %v (picking by words)", err)
		}
	}
	if len(short) == 0 {
		return Pick{By: "none", Note: "nothing in the toolbox matches that ask", Words: words}
	}
	// Words and memory only: the best, plus any close behind it.
	var got []string
	for _, s := range short {
		if len(got) < max && s.Score >= 0.6*short[0].Score {
			got = append(got, s.Name)
		}
	}
	return Pick{Tools: got, By: "words", Words: words}
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func names(s []Scored, n int) []string {
	var out []string
	for i := 0; i < len(s) && i < n; i++ {
		out = append(out, s[i].Name)
	}
	return out
}

const rules = `You are the tool helper for a working AI. It holds only a few tools and asks you for the one it needs, like someone under a car asking a kid for the right socket wrench. You hold the toolbox below.
Pick the fewest tools (at most %d) that let it do what it asked. Prefer one tool. Add a second only when the job clearly needs both (for example find, then act).
Think about what the ask means, not only its words: "make the room dark" means lights off; "how hot are the cards" means GPU temperature.
Pick only exact names from the toolbox. If nothing fits, pick none.
Answer with JSON only: {"tools": ["name"], "note": "a few words on why"}

Toolbox:
`

// ask lets the decision model choose from list. The toolbox goes in the
// system message in name order, so a server's prompt cache keeps it from
// one ask to the next; the ask and the hints go last.
func (p *Picker) ask(ctx context.Context, a Ask, list []*toolbox.Entry, short []Scored, max int) ([]string, string, error) {
	sorted := append([]*toolbox.Entry(nil), list...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var sys strings.Builder
	fmt.Fprintf(&sys, rules, max)
	ok := map[string]string{}
	for _, e := range sorted {
		ok[strings.ToLower(e.Name)] = e.Name
		var ps []string
		for k := range props(e.Tool.InputSchema) {
			ps = append(ps, k)
		}
		sort.Strings(ps)
		fmt.Fprintf(&sys, "- %s: %s", e.Name, firstLine(e.Tool.Description, 160))
		if len(ps) > 0 {
			fmt.Fprintf(&sys, " (takes %s)", strings.Join(ps, ", "))
		}
		sys.WriteString("\n")
	}
	var u strings.Builder
	fmt.Fprintf(&u, "Ask: %s\n", strings.TrimSpace(a.Want))
	if a.On != "" {
		fmt.Fprintf(&u, "On: %s\n", strings.TrimSpace(a.On))
	}
	if len(a.Recent) > 0 {
		r := a.Recent
		if len(r) > 4 {
			r = r[len(r)-4:]
		}
		fmt.Fprintf(&u, "Earlier asks in this chat: %s\n", strings.Join(r, " | "))
	}
	if len(a.Held) > 0 {
		fmt.Fprintf(&u, "It already holds: %s\n", strings.Join(a.Held, ", "))
	}
	var learned, matched []string
	for _, s := range short {
		if _, in := ok[strings.ToLower(s.Name)]; !in {
			continue
		}
		if s.Mem > 0 && len(learned) < 3 {
			learned = append(learned, s.Name)
		}
		if len(matched) < 5 {
			matched = append(matched, s.Name)
		}
	}
	if len(learned) > 0 {
		fmt.Fprintf(&u, "Used before for asks like this: %s\n", strings.Join(learned, ", "))
	}
	if len(matched) > 0 && len(sorted) > len(matched) {
		fmt.Fprintf(&u, "Closest by words (may be wrong): %s\n", strings.Join(matched, ", "))
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	text, err := p.Model.Chat(ctx, sys.String(), u.String())
	if err != nil {
		return nil, "", err
	}
	picked, note, err := parseChoice(text)
	if err != nil {
		return nil, "", fmt.Errorf("answer %q: %w", firstLine(text, 120), err)
	}
	// The wall: only names from the list, no repeats, at most max.
	var got []string
	seen := map[string]bool{}
	for _, n := range picked {
		real, found := ok[strings.ToLower(strings.TrimSpace(n))]
		if !found || seen[real] {
			continue
		}
		seen[real] = true
		got = append(got, real)
		if len(got) == max {
			break
		}
	}
	if len(got) == 0 && len(picked) > 0 {
		return nil, "", fmt.Errorf("model picked only tools off the list: %v", picked)
	}
	return got, firstLine(note, 200), nil
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n"); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	return s
}
