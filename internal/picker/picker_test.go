package picker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/toolbox"
)

func house(t *testing.T) *toolbox.Box {
	t.Helper()
	var servers []*toolbox.Server
	for name, tools := range fakes.HouseTools() {
		u := fakes.NewUpstream(tools)
		t.Cleanup(u.Close)
		servers = append(servers, &toolbox.Server{Name: name, Client: &mcp.HTTP{URL: u.URL}})
	}
	b := toolbox.New(servers)
	b.Refresh(context.Background())
	if n := len(b.All()); n < 90 {
		t.Fatalf("toolbox has %d tools, want about 100", n)
	}
	return b
}

func TestPicker_WordsFindTheTool(t *testing.T) {
	p := &Picker{Box: house(t)}
	for ask, want := range map[string]string{
		"read the logs of plex":              "titan__read_logs",
		"how hot are the GPUs":               "argos__gpu_usage",
		"turn the kitchen lights off":        "ha__lights_off",
		"run a throwaway job in a container": "workshop__run_job",
	} {
		got := p.Pick(context.Background(), Ask{Want: ask})
		if len(got.Tools) == 0 || got.Tools[0] != want || got.By != "words" {
			t.Errorf("%q: got %v by %s, want %s first", ask, got.Tools, got.By, want)
		}
		if len(got.Tools) > 3 {
			t.Errorf("%q: handed %d tools, max is 3", ask, len(got.Tools))
		}
	}
}

func TestPicker_NothingFits(t *testing.T) {
	p := &Picker{Box: house(t)}
	got := p.Pick(context.Background(), Ask{Want: "order a pizza"})
	if len(got.Tools) != 0 || got.By != "none" {
		t.Fatalf("got %v by %s, want nothing", got.Tools, got.By)
	}
}

func TestPicker_ModelChoosesFromShortList(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	p := &Picker{Box: house(t), Model: &Model{URL: m.URL, Name: "fake"}}
	got := p.Pick(context.Background(), Ask{Want: "restart the service", On: "plex", Recent: []string{"read the logs"}, Held: []string{"titan__read_logs"}})
	if got.By != "model" || !slices.Contains(got.Tools, "titan__restart_service") {
		t.Fatalf("got %v by %s", got.Tools, got.By)
	}
	if m.Count() != 1 {
		t.Fatalf("model asked %d times", m.Count())
	}
	for _, s := range []string{"Earlier asks in this chat: read the logs", "It already holds: titan__read_logs", "On: plex"} {
		if !strings.Contains(m.Last, s) {
			t.Errorf("prompt is missing %q:\n%s", s, m.Last)
		}
	}
}

// The model can't hand over a tool that's not on the short list, nor
// one the caller may not have, nor more than Max.
func TestPicker_ModelStaysInsideTheWall(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	box := house(t)
	p := &Picker{Box: box, Model: &Model{URL: m.URL, Name: "fake"}, Full: -1}

	m.Answer = `{"tools": ["ha__lock_door", "made_up_tool"]}`
	got := p.Pick(context.Background(), Ask{Want: "read the logs"})
	if got.By != "words" || got.Tools[0] != "titan__read_logs" {
		t.Fatalf("off-list pick: got %v by %s, want fall back to words", got.Tools, got.By)
	}

	p.Full = 0 // the model sees the whole (allowed) toolbox
	m.Answer = `{"tools": ["made_up_tool"]}`
	if got := p.Pick(context.Background(), Ask{Want: "read the logs"}); got.By != "words" {
		t.Fatalf("made-up pick: got %v by %s", got.Tools, got.By)
	}
	m.Answer = `{"tools": ["titan__read_logs"]}`
	noTitan := func(n string) bool { return !toolbox.Match([]string{"titan__*"}, n) }
	got = p.Pick(context.Background(), Ask{Want: "read the logs", Allowed: noTitan})
	for _, n := range got.Tools {
		if !noTitan(n) {
			t.Fatalf("handed %s, which the caller may not have", n)
		}
	}
	if strings.Contains(m.Last, "titan__") {
		t.Fatal("the model was shown tools the caller may not have")
	}

	m.Answer = `{"tools": ["titan__read_logs", "titan__service_status", "titan__check_http", "titan__uptime_report"]}`
	got = p.Pick(context.Background(), Ask{Want: "service logs status uptime check", Max: 2})
	if len(got.Tools) != 2 {
		t.Fatalf("handed %d tools, asked for at most 2", len(got.Tools))
	}

	m.Answer = `{"tools": [], "note": "none fit"}`
	got = p.Pick(context.Background(), Ask{Want: "read the logs"})
	if len(got.Tools) != 0 || len(got.Near) == 0 {
		t.Fatalf("model said none: got %v near %v", got.Tools, got.Near)
	}
}

func TestPicker_ModelDownFallsBackToWords(t *testing.T) {
	m := fakes.NewModel()
	m.Close()
	p := &Picker{Box: house(t), Model: &Model{URL: m.URL, Name: "fake"}}
	got := p.Pick(context.Background(), Ask{Want: "read the logs"})
	if got.By != "words" || got.Tools[0] != "titan__read_logs" {
		t.Fatalf("got %v by %s", got.Tools, got.By)
	}
}

// Memory learns that "why is plex down" means read_logs here, though
// the words don't say so, and once it knows well, it skips the model.
func TestPicker_MemoryLearnsAndAnswersFast(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	mem, _ := memory.Open("")
	p := &Picker{Box: house(t), Mem: mem, Model: &Model{URL: m.URL, Name: "fake"}, FastAt: 3}
	ask := Ask{Want: "why did plex go down"}
	before := p.Pick(context.Background(), ask)
	for _, n := range before.Tools {
		if n == "titan__read_logs" {
			t.Fatalf("read_logs picked before any learning: %v", before.Tools)
		}
	}
	words := Unique(Words(ask.Want))
	for i := 0; i < 4; i++ {
		mem.Called("titan__read_logs", words, true, false)
	}
	asked := m.Count()
	after := p.Pick(context.Background(), ask)
	if after.By != "memory" || after.Tools[0] != "titan__read_logs" {
		t.Fatalf("after learning: got %v by %s", after.Tools, after.By)
	}
	if m.Count() != asked {
		t.Fatalf("model was asked though memory knew")
	}
}

// A tool handed over and never used sinks for those words.
func TestPicker_UnusedSinks(t *testing.T) {
	mem, _ := memory.Open("")
	p := &Picker{Box: house(t), Mem: mem}
	ask := Ask{Want: "list"}
	first := p.Rank(context.Background(), ask)[0].Name
	for i := 0; i < 5; i++ {
		mem.Given([]string{first})
		mem.Unused(first, Words("list"))
	}
	if again := p.Rank(context.Background(), ask)[0].Name; again == first {
		t.Fatalf("%s still first after being handed and never used 5 times", first)
	}
}

func TestPicker_EmbeddingsHelpMeaning(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	p := &Picker{Box: house(t), Embed: &Model{URL: m.URL, Name: "fake-embed"}}
	r := p.Rank(context.Background(), Ask{Want: "snapshot camera"})
	if len(r) == 0 || r[0].Name != "ha__camera_snapshot" || r[0].Mean <= 0 {
		t.Fatalf("got %+v", r[:min(3, len(r))])
	}
}
