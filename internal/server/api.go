package server

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/toolbox"
)

//go:embed page.html
var page []byte

// Handler gives every route.
func (sv *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", sv.ServeMCP)
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /{$}", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		rw.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'")
		rw.Write(page)
	})
	mux.HandleFunc("POST /api/pick", sv.auth(sv.apiPick))
	mux.HandleFunc("POST /api/call", sv.auth(sv.apiCall))
	mux.HandleFunc("POST /api/put_back", sv.auth(sv.apiPutBack))
	mux.HandleFunc("POST /api/end", sv.auth(sv.apiEnd))
	mux.HandleFunc("GET /api/rank", sv.auth(sv.apiRank))
	mux.HandleFunc("GET /api/memory", sv.auth(sv.apiMemory))
	mux.HandleFunc("DELETE /api/memory", sv.auth(sv.apiForget))
	return mux
}

func (sv *Server) auth(h func(http.ResponseWriter, *http.Request, *Caller)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		c := sv.Auth(bearer(r))
		if c == nil {
			writeJSON(rw, 401, map[string]string{"error": "unauthorized"})
			return
		}
		h(rw, r, c)
	}
}

func readBody(rw http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 16<<20)).Decode(v); err != nil {
		writeJSON(rw, 400, map[string]string{"error": "bad JSON: " + err.Error()})
		return false
	}
	return true
}

// apiSession finds the caller's session, or starts one when id is empty.
func (sv *Server) apiSession(rw http.ResponseWriter, c *Caller, id string, start bool) *session {
	if id == "" && start {
		return sv.newSession(c, "")
	}
	s := sv.session(id)
	if s == nil || s.caller != c {
		writeJSON(rw, 404, map[string]string{"error": "unknown session"})
		return nil
	}
	return s
}

func (sv *Server) apiPick(rw http.ResponseWriter, r *http.Request, c *Caller) {
	var b struct {
		Session string `json:"session"`
		Want    string `json:"want"`
		On      string `json:"on"`
		Max     int    `json:"max"`
	}
	if !readBody(rw, r, &b) {
		return
	}
	if strings.TrimSpace(b.Want) == "" {
		writeJSON(rw, 400, map[string]string{"error": "want is empty: say what you want to do"})
		return
	}
	s := sv.apiSession(rw, c, b.Session, true)
	if s == nil {
		return
	}
	res := sv.Get(r.Context(), s, b.Want, b.On, b.Max)
	if res.Tools == nil {
		res.Tools = []Given{}
	}
	writeJSON(rw, 200, res)
}

func (sv *Server) apiCall(rw http.ResponseWriter, r *http.Request, c *Caller) {
	var b struct {
		Session   string          `json:"session"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if !readBody(rw, r, &b) {
		return
	}
	s := sv.apiSession(rw, c, b.Session, false)
	if s == nil {
		return
	}
	res, err, ok := sv.Call(r.Context(), s, b.Name, b.Arguments)
	switch {
	case !ok:
		writeJSON(rw, 403, map[string]string{"error": errNotHeld(b.Name)})
	case err != nil:
		writeJSON(rw, 502, map[string]string{"error": err.Error()})
	default:
		rw.Header().Set("Content-Type", "application/json")
		rw.Write(res)
	}
}

func (sv *Server) apiPutBack(rw http.ResponseWriter, r *http.Request, c *Caller) {
	var b struct {
		Session string   `json:"session"`
		Names   []string `json:"names"`
	}
	if !readBody(rw, r, &b) {
		return
	}
	s := sv.apiSession(rw, c, b.Session, false)
	if s == nil {
		return
	}
	back, _ := sv.PutBack(s, b.Names)
	writeJSON(rw, 200, map[string]any{"back": back})
}

func (sv *Server) apiEnd(rw http.ResponseWriter, r *http.Request, c *Caller) {
	var b struct {
		Session string `json:"session"`
	}
	if !readBody(rw, r, &b) {
		return
	}
	if s := sv.apiSession(rw, c, b.Session, false); s != nil {
		sv.endSession(s.id)
		writeJSON(rw, 200, map[string]any{"ended": s.id})
	}
}

func (sv *Server) apiRank(rw http.ResponseWriter, r *http.Request, c *Caller) {
	want := r.URL.Query().Get("want")
	ranked := sv.Picker.Rank(r.Context(), picker.Ask{Want: want, On: r.URL.Query().Get("on"), Allowed: c.allowed})
	if len(ranked) > 25 {
		ranked = ranked[:25]
	}
	if ranked == nil {
		ranked = []picker.Scored{}
	}
	writeJSON(rw, 200, map[string]any{"want": want, "ranked": ranked})
}

// MemoryView is GET /api/memory: only tools the caller may see.
type MemoryView struct {
	Shelves []toolbox.Shelf              `json:"shelves"`
	Tools   []memory.ToolReport          `json:"tools"`
	Never   []string                     `json:"never_handed"`
	Callers map[string]memory.CallerStat `json:"callers"`
	Kit     []string                     `json:"your_starter_kit"`
	Always  []string                     `json:"always"`
}

func (sv *Server) apiMemory(rw http.ResponseWriter, r *http.Request, c *Caller) {
	rep := sv.Mem.Report()
	v := MemoryView{Shelves: sv.Box.Shelves(), Tools: []memory.ToolReport{}, Never: []string{}, Callers: map[string]memory.CallerStat{}, Always: []string{}}
	seen := map[string]bool{}
	for _, t := range rep.Tools {
		if c.allowed(t.Tool) {
			v.Tools = append(v.Tools, t)
			if t.Given > 0 {
				seen[t.Tool] = true
			}
		}
	}
	for _, e := range sv.Box.All() {
		if !c.allowed(e.Name) {
			continue
		}
		if sv.always(c, e.Name) {
			v.Always = append(v.Always, e.Name)
		} else if !seen[e.Name] {
			v.Never = append(v.Never, e.Name)
		}
	}
	for name, cs := range rep.Callers {
		if name != c.Name && !c.Admin {
			continue
		}
		mine := memory.CallerStat{Sessions: cs.Sessions, ToolSessions: map[string]int{}}
		for t, n := range cs.ToolSessions {
			if c.allowed(t) {
				mine.ToolSessions[t] = n
			}
		}
		v.Callers[name] = mine
	}
	if sv.WarmMin > 0 {
		v.Kit = sv.Mem.Starter(c.Name, sv.WarmMin, sv.WarmShare)
	}
	if v.Kit == nil {
		v.Kit = []string{}
	}
	sort.Strings(v.Never)
	writeJSON(rw, 200, v)
}

func (sv *Server) apiForget(rw http.ResponseWriter, r *http.Request, c *Caller) {
	if !c.Admin {
		writeJSON(rw, 403, map[string]string{"error": "only an admin caller (GMT_ADMIN) may wipe memory"})
		return
	}
	tool := r.URL.Query().Get("tool")
	if tool == "" {
		writeJSON(rw, 400, map[string]string{"error": "say ?tool=<name>, or ?tool=* for everything"})
		return
	}
	sv.Mem.Forget(tool)
	sv.Mem.Save()
	writeJSON(rw, 200, map[string]string{"forgot": tool})
}
