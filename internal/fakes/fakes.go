// Package fakes has a fake MCP server and a fake decision model for
// tests and the demo.
package fakes

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"

	"github.com/wizard815/getmytools/internal/mcp"
)

// Upstream is a fake MCP server over streamable HTTP. It answers tool
// calls with "<tool> ran with <args>" and remembers them.
type Upstream struct {
	*httptest.Server
	Tools []mcp.Tool
	Token string // required bearer, if set
	SSE   bool   // answer as an event stream

	mu    sync.Mutex
	Calls []string
}

// NewUpstream starts a fake server with these tools (name: description).
func NewUpstream(tools map[string]string) *Upstream {
	u := &Upstream{}
	for name, desc := range tools {
		u.Tools = append(u.Tools, mcp.Tool{Name: name, Description: desc,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)})
	}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	return u
}

// Called gives the calls so far.
func (u *Upstream) Called() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.Calls...)
}

func (u *Upstream) serve(rw http.ResponseWriter, r *http.Request) {
	if u.Token != "" && r.Header.Get("Authorization") != "Bearer "+u.Token {
		http.Error(rw, "unauthorized", 401)
		return
	}
	if r.Method == http.MethodDelete {
		rw.WriteHeader(204)
		return
	}
	var req mcp.Req
	json.NewDecoder(r.Body).Decode(&req)
	if len(req.ID) == 0 {
		rw.WriteHeader(202)
		return
	}
	var res any
	switch req.Method {
	case "initialize":
		rw.Header().Set("Mcp-Session-Id", "fake-session")
		res = map[string]any{"protocolVersion": mcp.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake"}}
	case "tools/list":
		res = map[string]any{"tools": u.Tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		json.Unmarshal(req.Params, &p)
		u.mu.Lock()
		u.Calls = append(u.Calls, p.Name)
		u.mu.Unlock()
		res = mcp.TextResult(fmt.Sprintf("%s ran with %s", p.Name, p.Arguments), p.Name == "broken")
	default:
		res = nil
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	if u.SSE {
		rw.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(rw, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: %s\n\n", b)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.Write(b)
}

// Model is a fake OpenAI-compatible server. Chat picks, from the tools
// listed in the prompt, those whose name holds a word of the ask (or
// Answer, if set). Embeddings are hashed bags of words.
type Model struct {
	*httptest.Server
	Answer string // fixed chat answer, if set

	mu    sync.Mutex
	Chats int
	Last  string // last user prompt
}

// NewModel starts a fake model.
func NewModel() *Model {
	m := &Model{}
	m.Server = httptest.NewServer(http.HandlerFunc(m.serve))
	return m
}

// Count gives how many chats were asked.
func (m *Model) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Chats
}

var listRE = regexp.MustCompile(`(?m)^- ([A-Za-z0-9_\-]+): `)

func (m *Model) serve(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/embeddings") {
		var b struct {
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		var data []map[string]any
		for i, t := range b.Input {
			data = append(data, map[string]any{"index": i, "embedding": bag(t)})
		}
		json.NewEncoder(rw).Encode(map[string]any{"data": data})
		return
	}
	var b struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	json.NewDecoder(r.Body).Decode(&b)
	user := b.Messages[len(b.Messages)-1].Content
	var all strings.Builder
	for _, msg := range b.Messages {
		all.WriteString(msg.Content + "\n")
	}
	m.mu.Lock()
	m.Chats++
	m.Last = all.String()
	answer := m.Answer
	m.mu.Unlock()
	if answer == "" {
		ask, _, _ := strings.Cut(strings.TrimPrefix(user, "Ask: "), "\n")
		var picked []string
		for _, mm := range listRE.FindAllStringSubmatch(all.String(), -1) {
			name := mm[1]
			_, short, _ := strings.Cut(name, "__")
			for _, w := range strings.Fields(strings.ToLower(ask)) {
				if len(w) > 3 && strings.Contains(short, w) {
					picked = append(picked, name)
					break
				}
			}
			if len(picked) == 2 {
				break
			}
		}
		pb, _ := json.Marshal(picked)
		answer = fmt.Sprintf("<think>hmm</think>```json\n{\"tools\": %s, \"note\": \"fake pick\"}\n```", pb)
	}
	json.NewEncoder(rw).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": answer}}}})
}

func bag(t string) []float64 {
	v := make([]float64, 64)
	for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return !(r >= 'a' && r <= 'z') }) {
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%64]++
	}
	return v
}

// HouseTools is a made-up toolbox of about a hundred tools across six
// servers, like Wizard's house stack.
func HouseTools() map[string]map[string]string {
	box := map[string]map[string]string{
		"titan": {
			"read_logs":       "Read the recent log lines of a service or container.",
			"service_status":  "Show whether a service is up, its uptime and last check.",
			"restart_service": "Restart a listed service (needs the owner's Yes).",
			"list_services":   "List every service on the status board.",
			"house_history":   "Look up what happened in the house before.",
			"uptime_report":   "Uptime percentages for the last week.",
			"post_notice":     "Post a notice on the status board.",
			"check_http":      "Check that a web address answers.",
			"list_containers": "List the Docker containers that were found.",
			"container_stats": "CPU and memory of a container.",
		},
		"shell": {
			"bash":       "Run a bash command and get its output.",
			"read_file":  "Read a text file.",
			"write_file": "Write a text file.",
			"edit_file":  "Replace text in a file.",
			"list_dir":   "List a folder.",
			"grep":       "Search files for a pattern.",
		},
		"argos": {
			"list_models":     "List the models Argos serves.",
			"load_model":      "Load a model onto the GPUs.",
			"unload_model":    "Unload a model from the GPUs.",
			"gpu_usage":       "VRAM, temperature and busy percent of each GPU.",
			"schedule_status": "Queue length and what is running on the scheduler.",
			"chat":            "Ask a model a question.",
			"embed_text":      "Embed text with an embedding model.",
			"benchmark":       "Run a speed benchmark of a model.",
			"callers_log":     "Which apps called which models.",
			"switch_serving":  "Turn model serving on or off.",
		},
		"ha": {
			"lights_on":         "Turn lights on in a room.",
			"lights_off":        "Turn lights off in a room.",
			"thermostat_set":    "Set the thermostat temperature.",
			"sensor_read":       "Read a sensor's value (temperature, humidity, door).",
			"scene_run":         "Run a Home Assistant scene.",
			"lock_door":         "Lock a door lock.",
			"camera_snapshot":   "Take a snapshot from a camera.",
			"automation_list":   "List automations and whether they are on.",
			"automation_toggle": "Turn an automation on or off.",
			"energy_today":      "Energy use today.",
		},
		"workshop": {
			"run_job":         "Run a throwaway job in a fresh container and get the log.",
			"get_run":         "A run's state and log end.",
			"list_runs":       "Your recent runs.",
			"start_workspace": "Start a workspace container that stays up.",
			"workspace_exec":  "Run a command in a workspace.",
			"cancel_run":      "Stop a job.",
			"list_tests":      "The named tests.",
			"search_history":  "Search past runs.",
		},
		"radio": {
			"post":       "Post news into a room.",
			"read_room":  "Read the latest posts in a room.",
			"ask_desk":   "Ask another assistant a question with a mention.",
			"list_rooms": "List the rooms you can read.",
			"hand_over":  "Hand work over to another assistant.",
		},
	}
	// Filler so the box holds about a hundred tools.
	for i := 0; i < 50; i++ {
		box["misc"] = mergeOne(box["misc"], fmt.Sprintf("widget_%02d", i), fmt.Sprintf("Widget helper number %d for odd jobs.", i))
	}
	return box
}

func mergeOne(m map[string]string, k, v string) map[string]string {
	if m == nil {
		m = map[string]string{}
	}
	m[k] = v
	return m
}

// NewUpstreamWith starts a fake server with ready-made tools.
func NewUpstreamWith(tools []mcp.Tool) *Upstream {
	u := &Upstream{Tools: tools}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	return u
}
