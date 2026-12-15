package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/toolbox"
)

const titanKey = "titan-key-0123456789"
const studioKey = "studio-key-0123456789"

type rig struct {
	sv   *Server
	http *httptest.Server
	ups  map[string]*fakes.Upstream
	mem  *memory.Store
}

func newRig(t *testing.T, mutate func(*Server)) *rig {
	t.Helper()
	r := &rig{ups: map[string]*fakes.Upstream{}}
	var servers []*toolbox.Server
	for name, tools := range fakes.HouseTools() {
		u := fakes.NewUpstream(tools)
		t.Cleanup(u.Close)
		r.ups[name] = u
		servers = append(servers, &toolbox.Server{Name: name, Client: &mcp.HTTP{URL: u.URL}})
	}
	box := toolbox.New(servers)
	box.Refresh(context.Background())
	r.mem, _ = memory.Open(t.TempDir())
	titan := &Caller{Name: "titan", Allow: []string{"titan__*", "shell__bash", "argos__gpu_usage"}}
	titan.SetKey(titanKey)
	studio := &Caller{Name: "studio", Allow: []string{"*"}, Admin: true}
	studio.SetKey(studioKey)
	r.sv = &Server{Box: box, Mem: r.mem, Picker: &picker.Picker{Box: box, Mem: r.mem},
		Callers: []*Caller{titan, studio}, MaxHeld: 4}
	if mutate != nil {
		mutate(r.sv)
	}
	r.sv.Init()
	r.http = httptest.NewServer(r.sv.Handler())
	t.Cleanup(r.http.Close)
	return r
}

// mcpClient is a bare MCP client that keeps the session id and reads
// event streams.
type mcpClient struct {
	t       *testing.T
	url     string
	key     string
	session string
	notes   []string
	id      int
}

func (c *mcpClient) rpc(method string, params any) (json.RawMessage, *mcp.Err) {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	req, _ := http.NewRequest("POST", c.url+"/mcp", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		c.t.Fatalf("%s: %s %s", method, resp.Status, body)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.session = sid
	}
	var msgs [][]byte
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				msgs = append(msgs, []byte(d))
			}
		}
	} else {
		b, _ := io.ReadAll(resp.Body)
		msgs = [][]byte{b}
	}
	for _, m := range msgs {
		var r struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *mcp.Err        `json:"error"`
		}
		json.Unmarshal(m, &r)
		if r.Method != "" {
			c.notes = append(c.notes, r.Method)
			continue
		}
		return r.Result, r.Error
	}
	c.t.Fatalf("%s: no answer", method)
	return nil, nil
}

func (c *mcpClient) tools() []string {
	res, _ := c.rpc("tools/list", nil)
	var l struct {
		Tools []mcp.Tool `json:"tools"`
	}
	json.Unmarshal(res, &l)
	var out []string
	for _, t := range l.Tools {
		out = append(out, t.Name)
	}
	return out
}

func (c *mcpClient) call(name string, args any) (string, bool) {
	res, e := c.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	if e != nil {
		c.t.Fatalf("call %s: %v", name, e)
	}
	var r struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	json.Unmarshal(res, &r)
	if len(r.Content) == 0 {
		return "", r.IsError
	}
	return r.Content[0].Text, r.IsError
}

func has(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestServer_MCPHandsOverOnlyWhatIsAsked(t *testing.T) {
	r := newRig(t, nil)
	c := &mcpClient{t: t, url: r.http.URL, key: studioKey}
	if _, e := c.rpc("initialize", map[string]any{}); e != nil || c.session == "" {
		t.Fatalf("initialize: %v, session %q", e, c.session)
	}
	start := c.tools()
	if len(start) != 3 || !has(start, "get_tool") || !has(start, "use_tool") || !has(start, "put_back") {
		t.Fatalf("start tools = %v, want only the three helpers", start)
	}
	if _, isErr := c.call("titan__read_logs", map[string]any{"target": "plex"}); !isErr {
		t.Fatal("a tool not handed over ran")
	}
	text, isErr := c.call("get_tool", map[string]any{"want": "read the logs", "on": "plex"})
	if isErr || !strings.Contains(text, "titan__read_logs") || !strings.Contains(text, `"target"`) {
		t.Fatalf("get_tool: %s", text)
	}
	if !has(c.notes, "notifications/tools/list_changed") {
		t.Fatalf("no list_changed sent with the hand-over (notes %v)", c.notes)
	}
	now := c.tools()
	if !has(now, "titan__read_logs") || len(now) > 3+3 {
		t.Fatalf("tools after get_tool = %v", now)
	}
	if text, isErr := c.call("titan__read_logs", map[string]any{"target": "plex"}); isErr || !strings.Contains(text, `read_logs ran with {"target":"plex"}`) {
		t.Fatalf("calling the handed tool: %s", text)
	}
	if text, isErr := c.call("use_tool", map[string]any{"name": "titan__read_logs", "arguments": map[string]any{"target": "sonarr"}}); isErr || !strings.Contains(text, "sonarr") {
		t.Fatalf("use_tool: %s", text)
	}
	if got := r.ups["titan"].Called(); len(got) != 2 {
		t.Fatalf("upstream calls = %v", got)
	}
	if text, _ := c.call("put_back", map[string]any{"names": []string{"titan__read_logs"}}); !strings.Contains(text, "titan__read_logs") {
		t.Fatalf("put_back: %s", text)
	}
	if has(c.tools(), "titan__read_logs") {
		t.Fatal("still holds a tool it gave back")
	}
}

// T.I.T.A.N may only get titan tools, bash and gpu_usage, however it asks.
func TestServer_CallerAllowListIsTheWall(t *testing.T) {
	r := newRig(t, nil)
	c := &mcpClient{t: t, url: r.http.URL, key: titanKey}
	c.rpc("initialize", map[string]any{})
	text, _ := c.call("get_tool", map[string]any{"want": "turn the kitchen lights off"})
	if strings.Contains(text, "ha__") {
		t.Fatalf("titan was handed a Home Assistant tool: %s", text)
	}
	if _, isErr := c.call("use_tool", map[string]any{"name": "ha__lights_off"}); !isErr {
		t.Fatal("use_tool ran a tool off the allow list")
	}
	if len(r.ups["ha"].Called()) != 0 {
		t.Fatal("Home Assistant was called")
	}
	text, _ = c.call("get_tool", map[string]any{"want": "gpu usage"})
	if !strings.Contains(text, "argos__gpu_usage") {
		t.Fatalf("gpu_usage not handed: %s", text)
	}
}

func TestServer_AuthAndSessions(t *testing.T) {
	r := newRig(t, nil)
	resp, _ := http.Post(r.http.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if resp.StatusCode != 401 {
		t.Fatalf("no key: %s", resp.Status)
	}
	a := &mcpClient{t: t, url: r.http.URL, key: studioKey}
	a.rpc("initialize", map[string]any{})
	// Another caller can't use studio's session.
	req, _ := http.NewRequest("POST", r.http.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+titanKey)
	req.Header.Set("Mcp-Session-Id", a.session)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 404 {
		t.Fatalf("other caller's session: %s", resp.Status)
	}
}

func TestServer_HeldToolsAreCapped(t *testing.T) {
	r := newRig(t, nil) // MaxHeld 4
	c := &mcpClient{t: t, url: r.http.URL, key: studioKey}
	c.rpc("initialize", map[string]any{})
	for _, ask := range []string{"gpu usage", "lights off", "camera snapshot", "lock door", "thermostat set", "read room"} {
		c.call("get_tool", map[string]any{"want": ask, "max": 1})
	}
	if n := len(c.tools()) - 3; n > 4 {
		t.Fatalf("holds %d tools, cap is 4", n)
	}
	// The ones given back unused taught memory.
	rep := r.mem.Report()
	unused := 0
	for _, tr := range rep.Tools {
		unused += tr.Unused
	}
	if unused == 0 {
		t.Fatal("tools dropped unused were not noted")
	}
}

// After enough sessions, the tools a caller always uses come up front.
func TestServer_StarterKitAndAlways(t *testing.T) {
	r := newRig(t, func(s *Server) {
		s.WarmMin, s.WarmShare = 3, 0.5
		s.Always = []string{"shell__bash"}
	})
	for i := 0; i < 3; i++ {
		c := &mcpClient{t: t, url: r.http.URL, key: titanKey}
		c.rpc("initialize", map[string]any{})
		if !has(c.tools(), "shell__bash") {
			t.Fatal("always tool missing")
		}
		c.call("get_tool", map[string]any{"want": "read the logs"})
		c.call("titan__read_logs", map[string]any{"target": "plex"})
		c.call("shell__bash", map[string]any{})
		r.sv.endSession(c.session)
	}
	c := &mcpClient{t: t, url: r.http.URL, key: titanKey}
	c.rpc("initialize", map[string]any{})
	got := c.tools()
	if !has(got, "titan__read_logs") {
		t.Fatalf("no starter kit after 3 sessions: %v", got)
	}
	if n := strings.Count(strings.Join(got, ","), "shell__bash"); n != 1 {
		t.Fatalf("bash listed %d times", n)
	}
}

func TestServer_APIForNonMCPHarnesses(t *testing.T) {
	r := newRig(t, nil)
	post := func(path, key, body string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", r.http.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	code, m := post("/api/pick", studioKey, `{"want":"turn the lights off"}`)
	if code != 200 || m["session"] == "" {
		t.Fatalf("pick: %d %v", code, m)
	}
	sid := m["session"].(string)
	tools := m["tools"].([]any)
	name := tools[0].(map[string]any)["name"].(string)
	if !strings.HasPrefix(name, "ha__lights") {
		t.Fatalf("picked %s", name)
	}
	code, m = post("/api/call", studioKey, `{"session":"`+sid+`","name":"`+name+`","arguments":{"target":"kitchen"}}`)
	if code != 200 {
		t.Fatalf("call: %d %v", code, m)
	}
	if code, _ = post("/api/call", studioKey, `{"session":"`+sid+`","name":"ha__lock_door"}`); code != 403 {
		t.Fatalf("call of a tool not handed: %d", code)
	}
	if code, _ = post("/api/call", titanKey, `{"session":"`+sid+`","name":"`+name+`"}`); code != 404 {
		t.Fatalf("another caller used the session: %d", code)
	}
	if code, _ = post("/api/end", studioKey, `{"session":"`+sid+`"}`); code != 200 {
		t.Fatalf("end: %d", code)
	}
	// Memory view: titan sees only its own tools.
	req, _ := http.NewRequest("GET", r.http.URL+"/api/memory", nil)
	req.Header.Set("Authorization", "Bearer "+titanKey)
	resp, _ := http.DefaultClient.Do(req)
	var v MemoryView
	json.NewDecoder(resp.Body).Decode(&v)
	for _, tr := range v.Tools {
		if strings.HasPrefix(tr.Tool, "ha__") {
			t.Fatalf("titan sees memory of %s", tr.Tool)
		}
	}
	for _, n := range v.Never {
		if strings.HasPrefix(n, "ha__") {
			t.Fatalf("titan sees %s in the never list", n)
		}
	}
	if _, ok := v.Callers["studio"]; ok {
		t.Fatal("titan sees studio's sessions")
	}
	// Only an admin wipes memory.
	req, _ = http.NewRequest("DELETE", r.http.URL+"/api/memory?tool=*", nil)
	req.Header.Set("Authorization", "Bearer "+titanKey)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 403 {
		t.Fatalf("titan wiped memory: %s", resp.Status)
	}
}

func TestServer_Stdio(t *testing.T) {
	r := newRig(t, nil)
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_tool","arguments":{"want":"gpu usage"}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.sv.ServeStdio(ctx, &Caller{Name: "local", Allow: []string{"*"}}, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "notifications/tools/list_changed") || !strings.Contains(got, "argos__gpu_usage") {
		t.Fatalf("stdio out:\n%s", got)
	}
}
