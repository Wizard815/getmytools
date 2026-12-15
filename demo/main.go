// The demo puts about a hundred made-up house tools on the shelf and
// runs twenty plain-words asks through the picker, then runs them again
// after one round of learning. With GMT_MODEL_URL and GMT_MODEL set it
// also tries the decision model; with GMT_EMBED_MODEL, embeddings.
//
//	go run ./demo
//	GMT_MODEL_URL=http://argos:8080/v1 GMT_MODEL=getmytools-picker go run ./demo
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/toolbox"
)

type ask struct {
	want  string
	ok    []string // any of these is a right pick
	again string   // the same need in other words, for round two
}

var asks = []ask{
	{"why did plex stop working", []string{"titan__read_logs", "titan__service_status"}, "plex keeps crashing, what's wrong"},
	{"is sonarr up", []string{"titan__service_status", "titan__check_http"}, "is radarr running right now"},
	{"how hot are the cards", []string{"argos__gpu_usage"}, "are the MI50s running hot"},
	{"make the living room dark", []string{"ha__lights_off", "ha__scene_run"}, "kill the lights in the den"},
	{"is it cold in the bedroom", []string{"ha__sensor_read"}, "what's the humidity in the basement"},
	{"warm the house up to 72", []string{"ha__thermostat_set"}, "cool the house down to 68"},
	{"who is at the front door", []string{"ha__camera_snapshot"}, "show me the driveway"},
	{"secure the house for the night", []string{"ha__lock_door", "ha__scene_run"}, "lock up the back door"},
	{"how much power did we use", []string{"ha__energy_today"}, "what did the house burn in kWh today"},
	{"free up VRAM", []string{"argos__unload_model"}, "get that model off the GPUs"},
	{"what models can I use", []string{"argos__list_models"}, "which LLMs are available"},
	{"test my code in a clean box", []string{"workshop__run_job", "workshop__start_workspace"}, "try this script somewhere safe"},
	{"tell FAITH the backup finished", []string{"radio__post", "radio__ask_desk", "radio__hand_over"}, "let the others know the update is done"},
	{"what was said in the office room", []string{"radio__read_room"}, "catch me up on the basement room"},
	{"find where the config mentions port 8080", []string{"shell__grep", "shell__bash"}, "which files mention ARGOS_URL"},
	{"what happened last time the array filled up", []string{"titan__house_history"}, "has the UPS tripped before"},
	{"which apps are hammering the models", []string{"argos__callers_log", "argos__schedule_status"}, "who is using Argos the most"},
	{"how fast is gemma on these GPUs", []string{"argos__benchmark"}, "tokens per second for qwen"},
	{"check the wiki page loads", []string{"titan__check_http"}, "is the website reachable"},
	{"turn off the morning routine automation", []string{"ha__automation_toggle"}, "pause the porch light automation"},
}

func main() {
	var servers []*toolbox.Server
	for name, tools := range fakes.HouseTools() {
		u := fakes.NewUpstream(tools)
		defer u.Close()
		servers = append(servers, &toolbox.Server{Name: name, Client: &mcp.HTTP{URL: u.URL}})
	}
	box := toolbox.New(servers)
	box.Refresh(context.Background())
	fmt.Printf("toolbox: %d tools on %d shelves\n\n", len(box.All()), len(box.Shelves()))

	var model, embed *picker.Model
	if u, m := os.Getenv("GMT_MODEL_URL"), os.Getenv("GMT_MODEL"); u != "" && m != "" {
		model = &picker.Model{URL: u, Name: m, Key: os.Getenv("GMT_MODEL_KEY")}
	}
	if m := os.Getenv("GMT_EMBED_MODEL"); m != "" {
		u := os.Getenv("GMT_EMBED_URL")
		if u == "" {
			u = os.Getenv("GMT_MODEL_URL")
		}
		embed = &picker.Model{URL: u, Name: m, Key: os.Getenv("GMT_MODEL_KEY")}
	}
	type mode struct {
		name         string
		model, embed *picker.Model
	}
	type mode2 struct {
		mode
		full int
	}
	modes := []mode2{{mode{"words", nil, nil}, 0}}
	if embed != nil {
		modes = append(modes, mode2{mode{"words+meaning", nil, embed}, 0})
	}
	if model != nil {
		modes = append(modes, mode2{mode{"model, short list only", model, nil}, -1})
		modes = append(modes, mode2{mode{"model sees the whole toolbox", model, nil}, 0})
		if embed != nil {
			modes = append(modes, mode2{mode{"model sees the whole toolbox + meaning", model, embed}, 0})
		}
	}
	for _, md := range modes {
		mem, _ := memory.Open("")
		p := &picker.Picker{Box: box, Mem: mem, Model: md.model, Embed: md.embed, FastAt: 2, Full: md.full}
		fmt.Printf("== %s\n", md.name)
		round(p, mem, "first time (nothing learned)", true, false)
		round(p, mem, "same asks again (after one round of use)", false, false)
		round(p, mem, "same needs, new words", false, true)
		fmt.Println()
	}
}

// round runs every ask. When teach is on, the working model then "uses"
// the right tool and gives back the rest, so memory learns.
func round(p *picker.Picker, mem *memory.Store, label string, teach, again bool) {
	hits, handed := 0, 0
	var took time.Duration
	var misses []string
	for _, a := range asks {
		t0 := time.Now()
		want := a.want
		if again {
			want = a.again
		}
		got := p.Pick(context.Background(), picker.Ask{Want: want})
		took += time.Since(t0)
		handed += len(got.Tools)
		hit := ""
		for _, n := range got.Tools {
			for _, ok := range a.ok {
				if n == ok {
					hit = n
				}
			}
		}
		if hit != "" {
			hits++
		} else {
			misses = append(misses, fmt.Sprintf("  miss: %q got %v (%s)", want, got.Tools, got.By))
		}
		if teach {
			mem.Given(got.Tools)
			for _, n := range got.Tools {
				if n != hit {
					mem.Unused(n, got.Words)
				}
			}
			mem.Called(a.ok[0], got.Words, true, false)
		}
	}
	fmt.Printf("%s: %d/%d right, %.1f tools per ask, %s per ask\n", label, hits, len(asks), float64(handed)/float64(len(asks)), (took / time.Duration(len(asks))).Round(time.Millisecond))
	if len(misses) > 0 {
		fmt.Println(strings.Join(misses, "\n"))
	}
}
