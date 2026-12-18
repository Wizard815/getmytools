// eval runs a file of asks against a toolbox file and grades the picks.
// The house toolbox (demo/house/tools.json) is the real tool list of
// Wizard's stack, taken from the code of each app on 2026-12-18.
//
//	go run ./demo/eval -asks demo/house/dev.txt -model google/gemma-3-12b-it
//
// Model calls go to GMT_MODEL_URL (key GMT_MODEL_KEY); -embed adds
// embeddings from the same place.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/toolbox"
)

type ask struct {
	Want string   `json:"want"`
	OK   []string `json:"ok"` // empty = nothing should be handed
}

type result struct {
	ask
	Got  []string `json:"got"`
	By   string   `json:"by"`
	Note string   `json:"note,omitempty"`
	Hit  bool     `json:"hit"`
	Took float64  `json:"seconds"`
}

func loadAsks(path string) ([]ask, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []ask
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		i := strings.LastIndex(l, "|")
		a := ask{Want: strings.TrimSpace(l[:i])}
		for _, t := range strings.Fields(l[i+1:]) {
			if t != "-" {
				a.OK = append(a.OK, t)
			}
		}
		out = append(out, a)
	}
	return out, nil
}

func loadBox(path string, about map[string]string) (*toolbox.Box, func(), error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var house map[string]map[string]struct {
		Description string   `json:"description"`
		Props       []string `json:"props"`
	}
	if err := json.Unmarshal(b, &house); err != nil {
		return nil, nil, err
	}
	var servers []*toolbox.Server
	var ups []*fakes.Upstream
	for shelf, tools := range house {
		var ts []mcp.Tool
		for name, t := range tools {
			props := map[string]any{}
			for _, p := range t.Props {
				props[p] = map[string]string{"type": "string"}
			}
			schema, _ := json.Marshal(map[string]any{"type": "object", "properties": props})
			ts = append(ts, mcp.Tool{Name: name, Description: t.Description, InputSchema: schema})
		}
		u := fakes.NewUpstreamWith(ts)
		ups = append(ups, u)
		servers = append(servers, &toolbox.Server{Name: shelf, About: about[shelf], Client: &mcp.HTTP{URL: u.URL}})
	}
	box := toolbox.New(servers)
	box.Refresh(context.Background())
	return box, func() {
		for _, u := range ups {
			u.Close()
		}
	}, nil
}

func main() {
	asksPath := flag.String("asks", "demo/house/dev.txt", "asks file: want | ok tools")
	toolsPath := flag.String("tools", "demo/house/tools.json", "toolbox file")
	shelvesPath := flag.String("about", "demo/house/shelves.json", "one line per app (empty = none)")
	check := flag.Bool("check", false, "second look at the pick")
	wide := flag.Int("wide", 0, "second look also sees this many best-by-search tools from any app")
	spare := flag.Bool("spare", false, "ask the model for a spare tool too")
	effort := flag.String("effort", "", "reasoning_effort for thinking models")
	model := flag.String("model", "", "decision model (empty = words only)")
	embed := flag.String("embed", "", "embedding model")
	full := flag.Int("full", 1000, "model sees the whole toolbox up to this many tools (-1 = never)")
	short := flag.Int("short", 12, "short list size when the whole toolbox isn't shown")
	max := flag.Int("max", 3, "most tools per ask")
	par := flag.Int("par", 6, "asks at once")
	repeat := flag.Int("repeat", 1, "run every ask this many times")
	recall := flag.Int("recall", 0, "only print how often the right tool is in the top K of the search")
	out := flag.String("out", "", "write every result here (JSON)")
	flag.Parse()

	asks, err := loadAsks(*asksPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	about := map[string]string{}
	if *shelvesPath != "" {
		if b, err := os.ReadFile(*shelvesPath); err == nil {
			json.Unmarshal(b, &about)
		}
	}
	box, stop, err := loadBox(*toolsPath, about)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer stop()
	p := &picker.Picker{Box: box, Max: *max, Full: *full, Short: *short, Spare: *spare, Check: *check, CheckWide: *wide}
	url, key := os.Getenv("GMT_MODEL_URL"), os.Getenv("GMT_MODEL_KEY")
	if *model != "" {
		p.Model = &picker.Model{URL: url, Name: *model, Key: key, Effort: *effort}
	}
	if *embed != "" {
		p.Embed = &picker.Model{URL: url, Name: *embed, Key: key}
		p.Rank(context.Background(), picker.Ask{Want: "warm up"}) // embed the toolbox once
	}

	if *recall > 0 {
		for _, k := range []int{5, 10, 20, 30, 50} {
			hit, n := 0, 0
			for _, a := range asks {
				if len(a.OK) == 0 {
					continue
				}
				n++
				r := p.Rank(context.Background(), picker.Ask{Want: a.Want})
				for i := 0; i < k && i < len(r); i++ {
					if contains(a.OK, r[i].Name) {
						hit++
						break
					}
				}
			}
			fmt.Printf("recall@%d: %d/%d\n", k, hit, n)
		}
		return
	}
	var jobs []ask
	for i := 0; i < *repeat; i++ {
		jobs = append(jobs, asks...)
	}
	results := make([]result, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, *par)
	t0 := time.Now()
	for i, a := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			s := time.Now()
			got := p.Pick(context.Background(), picker.Ask{Want: a.Want})
			r := result{ask: a, Got: got.Tools, By: got.By, Note: got.Note, Took: time.Since(s).Seconds()}
			if len(a.OK) == 0 {
				r.Hit = len(got.Tools) == 0
			} else {
				for _, g := range got.Tools {
					for _, o := range a.OK {
						if g == o {
							r.Hit = true
						}
					}
				}
			}
			results[i] = r
		}()
	}
	wg.Wait()
	hits, handed, fell := 0, 0, 0
	var secs []float64
	var misses []string
	for _, r := range results {
		handed += len(r.Got)
		secs = append(secs, r.Took)
		if r.By == "words" && p.Model != nil {
			fell++
		}
		if r.Hit {
			hits++
		} else {
			misses = append(misses, fmt.Sprintf("  miss: %-60q got %v (%s) want %v", r.Want, r.Got, r.By, r.OK))
		}
	}
	sort.Float64s(secs)
	sort.Strings(misses)
	name := *model
	if name == "" {
		name = "words only"
	}
	fmt.Printf("%s | %d tools | full=%d short=%d spare=%v check=%v wide=%d embed=%q about=%v\n", name, len(box.All()), *full, *short, *spare, *check, *wide, *embed, len(about) > 0)
	fmt.Printf("  %d/%d right (%.1f%%), %.2f tools per ask, median %.1fs, slowest %.1fs, model fell back to words %d times, wall %s\n",
		hits, len(results), 100*float64(hits)/float64(len(results)), float64(handed)/float64(len(results)),
		secs[len(secs)/2], secs[len(secs)-1], fell, time.Since(t0).Round(time.Second))
	fmt.Println(strings.Join(misses, "\n"))
	if *out != "" {
		b, _ := json.MarshalIndent(results, "", " ")
		os.WriteFile(*out, b, 0o644)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
