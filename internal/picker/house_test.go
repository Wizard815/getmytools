package picker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/toolbox"
)

func TestPicker_ParseChoiceTakesTheLastObject(t *testing.T) {
	got, note, err := parseChoice(`<|channel|>analysis {"x":1} thinking... <|message|>{"tools": ["a__b"], "spare": ["a__c"], "note": "ok"}`)
	if err != nil || !slices.Equal(got, []string{"a__b", "a__c"}) || note != "ok" {
		t.Fatalf("got %v %q %v", got, note, err)
	}
	if got, _, err := parseChoice(`{"tools": []}`); err != nil || len(got) != 0 {
		t.Fatalf("empty pick: got %v %v", got, err)
	}
	if _, _, err := parseChoice("no tool fits that"); err == nil {
		t.Fatal("plain words parsed as JSON")
	}
}

func entries(names ...string) []*toolbox.Entry {
	var out []*toolbox.Entry
	for _, n := range names {
		s, o, _ := strings.Cut(n, toolbox.Sep)
		out = append(out, &toolbox.Entry{Name: n, Server: s, Orig: o})
	}
	return out
}

func TestPicker_RepairFixesNearNames(t *testing.T) {
	list := entries("unraid__get_disk_info", "unraid__list_disks", "auto__auto_fleet", "orb__wiki_read", "faith__wiki_read")
	for in, want := range map[string]string{
		"unraid__get_disk_info": "unraid__get_disk_info",
		"unraid__disk_info":     "unraid__get_disk_info", // missing a word
		"unraid__auto_fleet":    "auto__auto_fleet",      // wrong app
		"auto_fleet":            "auto__auto_fleet",      // no app
	} {
		if got, ok := repair(in, list); !ok || got != want {
			t.Errorf("repair(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"wiki_read", "disks", "unraid__nothing"} { // two matches, too short, none
		if got, ok := repair(in, list); ok {
			t.Errorf("repair(%q) = %q, want no match", in, got)
		}
	}
}

func TestPicker_NamesInFindsExactNamesInOrder(t *testing.T) {
	list := entries("a__one", "a__two", "b__three")
	if got := namesIn("I would use b__three, then a__one.", list); !slices.Equal(got, []string{"b__three", "a__one"}) {
		t.Fatalf("got %v", got)
	}
}

func TestPicker_PlainNoMeansNothing(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	m.Answer = "None of these tools can order food."
	p := &Picker{Box: house(t), Model: &Model{URL: m.URL, Name: "fake"}}
	got := p.Pick(context.Background(), Ask{Want: "order a pizza"})
	if len(got.Tools) != 0 || got.By != "model" {
		t.Fatalf("got %v by %s, want nothing by model", got.Tools, got.By)
	}
}

func TestPicker_OffListNameIsRepairedNotHanded(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	m.Answer = `{"tools": ["titan__logs_read", "made__up"]}`
	p := &Picker{Box: house(t), Model: &Model{URL: m.URL, Name: "fake"}}
	got := p.Pick(context.Background(), Ask{Want: "read the logs of plex"})
	for _, n := range got.Tools {
		if _, ok := p.Box.Get(n); !ok {
			t.Fatalf("handed %q, which is not in the toolbox", n)
		}
	}
}

func TestPicker_AboutLinesGroupTheToolbox(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	u := fakes.NewUpstream(fakes.HouseTools()["titan"])
	defer u.Close()
	b := toolbox.New([]*toolbox.Server{{Name: "titan", About: "the family status board", Client: &mcp.HTTP{URL: u.URL}}})
	b.Refresh(context.Background())
	p := &Picker{Box: b, Model: &Model{URL: m.URL, Name: "fake"}, Notes: "codebox is the main Studio box"}
	p.Pick(context.Background(), Ask{Want: "read the logs of plex"})
	for _, want := range []string{"## titan: the family status board", "codebox is the main Studio box"} {
		if !strings.Contains(m.Last, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func TestPicker_SecondLookStaysInsideTheWall(t *testing.T) {
	m := fakes.NewModel()
	defer m.Close()
	p := &Picker{Box: house(t), Model: &Model{URL: m.URL, Name: "fake"}, Check: true}
	a := Ask{Want: "show the service status of plex", Allowed: func(n string) bool { return strings.HasPrefix(n, "titan__") }}
	got := p.Pick(context.Background(), a)
	if m.Count() < 2 {
		t.Fatalf("second look never asked the model (%d chats)", m.Count())
	}
	for _, n := range got.Tools {
		if !strings.HasPrefix(n, "titan__") {
			t.Fatalf("second look handed %q outside the allow list", n)
		}
	}
}

func TestPicker_RetriesWhenBusy(t *testing.T) {
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			rw.WriteHeader(http.StatusTooManyRequests)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		rw.Write([]byte(`{"choices":[{"message":{"content":"{\"tools\":[]}"}}]}`))
	}))
	defer s.Close()
	m := &Model{URL: s.URL, Name: "fake"}
	if _, err := m.Chat(context.Background(), "sys", "user"); err != nil || n.Load() != 2 {
		t.Fatalf("err %v after %d tries, want a retry that works", err, n.Load())
	}
}
