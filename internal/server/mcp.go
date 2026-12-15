package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wizard815/getmytools/internal/mcp"
)

var listChanged = map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"}

const instructions = `You start with only a few tools on purpose. When you need to do something your tools can't, call get_tool and say what you want to do (and on what). A helper hands you the right tools from the whole toolbox. Give tools back with put_back when you are done.`

type answer struct {
	resp    *mcp.Resp
	changed bool
}

func result(id json.RawMessage, v any) *mcp.Resp {
	b, _ := json.Marshal(v)
	return &mcp.Resp{JSONRPC: "2.0", ID: id, Result: b}
}

func rpcError(id json.RawMessage, code int, msg string) *mcp.Resp {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return &mcp.Resp{JSONRPC: "2.0", ID: id, Error: &mcp.Err{Code: code, Message: msg}}
}

// handle answers one JSON-RPC message for a session. Notifications get
// no answer (nil).
func (sv *Server) handle(ctx context.Context, s *session, r mcp.Req) answer {
	if len(r.ID) == 0 { // a notification
		return answer{}
	}
	switch r.Method {
	case "initialize":
		return answer{resp: result(r.ID, map[string]any{
			"protocolVersion": mcp.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "getmytools", "version": "0.1"},
			"instructions":    instructions,
		})}
	case "ping":
		return answer{resp: result(r.ID, map[string]any{})}
	case "tools/list":
		return answer{resp: result(r.ID, map[string]any{"tools": sv.Visible(s)})}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(r.Params, &p) != nil {
			return answer{resp: rpcError(r.ID, -32602, "bad params")}
		}
		res, changed := sv.callTool(ctx, s, p.Name, p.Arguments)
		return answer{resp: res(r.ID), changed: changed}
	}
	return answer{resp: rpcError(r.ID, -32601, "method not found: "+r.Method)}
}

func (sv *Server) callTool(ctx context.Context, s *session, name string, args json.RawMessage) (func(json.RawMessage) *mcp.Resp, bool) {
	text := func(t string, isErr bool) func(json.RawMessage) *mcp.Resp {
		return func(id json.RawMessage) *mcp.Resp { return result(id, mcp.TextResult(t, isErr)) }
	}
	switch name {
	case toolGet:
		var a struct {
			Want string `json:"want"`
			On   string `json:"on"`
			Max  int    `json:"max"`
		}
		json.Unmarshal(args, &a)
		if strings.TrimSpace(a.Want) == "" {
			return text("Say what you want to do in want.", true), false
		}
		r := sv.Get(ctx, s, a.Want, a.On, a.Max)
		return text(getText(r), false), r.changed
	case toolUse:
		var a struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		json.Unmarshal(args, &a)
		if a.Name == toolGet || a.Name == toolUse || a.Name == toolBack {
			return text("Call "+a.Name+" directly.", true), false
		}
		return sv.callHeld(ctx, s, a.Name, a.Arguments), false
	case toolBack:
		var a struct {
			Names []string `json:"names"`
		}
		json.Unmarshal(args, &a)
		back, changed := sv.PutBack(s, a.Names)
		if len(back) == 0 {
			return text("Nothing to give back.", false), false
		}
		return text("Given back: "+strings.Join(back, ", ")+".", false), changed
	}
	return sv.callHeld(ctx, s, name, args), false
}

func (sv *Server) callHeld(ctx context.Context, s *session, name string, args json.RawMessage) func(json.RawMessage) *mcp.Resp {
	res, err, ok := sv.Call(ctx, s, name, args)
	return func(id json.RawMessage) *mcp.Resp {
		if !ok {
			return result(id, mcp.TextResult(errNotHeld(name), true))
		}
		if err != nil {
			return result(id, mcp.TextResult(name+" failed: "+err.Error(), true))
		}
		return &mcp.Resp{JSONRPC: "2.0", ID: id, Result: res}
	}
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if k, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(k)
	}
	return ""
}

// ServeMCP is the streamable-HTTP endpoint. Answers are JSON, or a short
// event stream (list_changed, then the answer) when the tool list changed
// and the client takes streams.
func (sv *Server) ServeMCP(rw http.ResponseWriter, r *http.Request) {
	c := sv.Auth(bearer(r))
	if c == nil {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		if s := sv.session(r.Header.Get("Mcp-Session-Id")); s != nil && s.caller == c {
			sv.endSession(s.id)
		}
		rw.WriteHeader(http.StatusNoContent)
		return
	default:
		rw.Header().Set("Allow", "POST, DELETE")
		http.Error(rw, "POST only; getmytools keeps no server stream", http.StatusMethodNotAllowed)
		return
	}
	var req mcp.Req
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 16<<20)).Decode(&req); err != nil {
		writeJSON(rw, 400, rpcError(nil, -32700, "parse error (batches are not taken)"))
		return
	}
	sid := r.Header.Get("Mcp-Session-Id")
	var s *session
	if req.Method == "initialize" {
		s = sv.newSession(c, "")
	} else if sid != "" {
		s = sv.session(sid)
		if s == nil || s.caller != c {
			http.Error(rw, "unknown session; initialize again", http.StatusNotFound)
			return
		}
	} else {
		// A client without sessions: one standing session per caller.
		id := "caller:" + c.Name
		if s = sv.session(id); s == nil {
			s = sv.newSession(c, id)
		}
	}
	if !strings.HasPrefix(s.id, "caller:") {
		rw.Header().Set("Mcp-Session-Id", s.id)
	}
	a := sv.handle(r.Context(), s, req)
	if a.resp == nil {
		rw.WriteHeader(http.StatusAccepted)
		return
	}
	if a.changed && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.Header().Set("Cache-Control", "no-cache")
		rw.WriteHeader(200)
		for _, m := range []any{listChanged, a.resp} {
			b, _ := json.Marshal(m)
			rw.Write([]byte("event: message\ndata: "))
			rw.Write(b)
			rw.Write([]byte("\n\n"))
		}
		return
	}
	writeJSON(rw, 200, a.resp)
}

func writeJSON(rw http.ResponseWriter, code int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(code)
	json.NewEncoder(rw).Encode(v)
}
