package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/getmytools/internal/mcp"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/server"
	"github.com/wizard815/getmytools/internal/toolbox"
)

// serverConf is one upstream in the servers file. Secrets never go in
// the file: token_env and headers_env name environment variables.
type serverConf struct {
	Name       string            `json:"name"`
	URL        string            `json:"url,omitempty"`
	Command    []string          `json:"command,omitempty"`
	TokenEnv   string            `json:"token_env,omitempty"`
	HeadersEnv map[string]string `json:"headers_env,omitempty"` // header -> env var
	Env        map[string]string `json:"env_from,omitempty"`    // child var -> our env var (stdio)
	Hide       []string          `json:"hide,omitempty"`
	About      string            `json:"about,omitempty"` // one line for the decision model: what this server is for
}

type fileConf struct {
	Servers []serverConf `json:"servers"`
}

type config struct {
	Addr, Data, ServersFile string
	Model, Embed            *picker.Model
	Max, Short, Held, Full  int
	Fast                    float64
	Check                   bool
	Notes                   string
	Always                  []string
	WarmMin                 int
	WarmShare               float64
	Idle, Refresh           time.Duration
	Callers                 []*server.Caller
	StdioCaller             *server.Caller
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) (int, error) {
	v := env(k, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a number", k, v)
	}
	return n, nil
}

func envFloat(k string, def float64) (float64, error) {
	v := env(k, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a number", k, v)
	}
	return n, nil
}

func envDur(k string, def time.Duration) (time.Duration, error) {
	v := env(k, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a duration like 2h", k, v)
	}
	return d, nil
}

func list(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func off(v string) bool {
	switch strings.ToLower(v) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

func loadConfig() (*config, error) {
	c := &config{
		Addr:        env("GMT_ADDR", ":8185"),
		Data:        env("GMT_DATA", "/data"),
		ServersFile: env("GMT_SERVERS", "/data/servers.json"),
		Always:      list(env("GMT_ALWAYS", "")),
	}
	var err error
	if c.Max, err = envInt("GMT_MAX", 3); err != nil {
		return nil, err
	}
	if c.Short, err = envInt("GMT_SHORT", 12); err != nil {
		return nil, err
	}
	if c.Full, err = envInt("GMT_FULL", 400); err != nil {
		return nil, err
	}
	if c.Full == 0 {
		c.Full = -1 // 0 in env = never show the whole toolbox
	}
	if c.Held, err = envInt("GMT_HELD", 12); err != nil {
		return nil, err
	}
	if c.Fast, err = envFloat("GMT_FAST", 4); err != nil {
		return nil, err
	}
	if c.WarmMin, err = envInt("GMT_KIT_AFTER", 5); err != nil {
		return nil, err
	}
	if c.WarmShare, err = envFloat("GMT_KIT_SHARE", 0.5); err != nil {
		return nil, err
	}
	if off(env("GMT_KIT", "on")) {
		c.WarmMin = 0
	}
	if c.Idle, err = envDur("GMT_IDLE", 2*time.Hour); err != nil {
		return nil, err
	}
	if c.Refresh, err = envDur("GMT_REFRESH", 10*time.Minute); err != nil {
		return nil, err
	}
	c.Check = !off(env("GMT_CHECK", "on"))
	c.Notes = env("GMT_NOTES", "")
	calls := !off(env("GMT_MODEL_CALLS", "on"))
	url := env("GMT_MODEL_URL", "")
	if calls && url != "" && env("GMT_MODEL", "") != "" {
		c.Model = &picker.Model{URL: url, Name: env("GMT_MODEL", ""), Key: env("GMT_MODEL_KEY", ""), Priority: env("GMT_MODEL_PRIORITY", "high"), Effort: env("GMT_MODEL_EFFORT", "")}
	}
	if calls && env("GMT_EMBED_MODEL", "") != "" {
		eu := env("GMT_EMBED_URL", url)
		if eu == "" {
			return nil, fmt.Errorf("GMT_EMBED_MODEL is set but neither GMT_EMBED_URL nor GMT_MODEL_URL is")
		}
		c.Embed = &picker.Model{URL: eu, Name: env("GMT_EMBED_MODEL", ""), Key: env("GMT_EMBED_KEY", env("GMT_MODEL_KEY", "")), Priority: env("GMT_MODEL_PRIORITY", "high")}
	}
	admins := map[string]bool{}
	for _, a := range list(env("GMT_ADMIN", "")) {
		admins[strings.ToLower(a)] = true
	}
	var names []string
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if name, ok := strings.CutPrefix(k, "GMT_KEY_"); ok && strings.TrimSpace(v) != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		key := strings.TrimSpace(os.Getenv("GMT_KEY_" + name))
		if len(key) < 16 {
			return nil, fmt.Errorf("GMT_KEY_%s is shorter than 16 characters; use a long random key", name)
		}
		lname := strings.ToLower(name)
		cl := &server.Caller{Name: lname, Allow: list(env("GMT_ALLOW_"+name, "*")), Admin: admins[lname]}
		cl.SetKey(key)
		c.Callers = append(c.Callers, cl)
	}
	sname := strings.ToLower(env("GMT_CALLER", "local"))
	c.StdioCaller = &server.Caller{Name: sname, Allow: list(env("GMT_ALLOW_"+strings.ToUpper(sname), "*")), Admin: true}
	return c, nil
}

func loadServers(path string) ([]*toolbox.Server, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("servers file %s: %w (see servers.example.json)", path, err)
	}
	var fc fileConf
	if err := json.Unmarshal(b, &fc); err != nil {
		return nil, fmt.Errorf("servers file %s: %w", path, err)
	}
	seen := map[string]bool{}
	var out []*toolbox.Server
	for _, s := range fc.Servers {
		if s.Name == "" || strings.Contains(s.Name, toolbox.Sep) || strings.ContainsAny(s.Name, " /.") {
			return nil, fmt.Errorf("server name %q: use letters, digits, - or _ (no double underscore)", s.Name)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("server %q is listed twice", s.Name)
		}
		seen[s.Name] = true
		var up mcp.Upstream
		switch {
		case s.URL != "" && len(s.Command) == 0:
			h := map[string]string{}
			if s.TokenEnv != "" {
				t := os.Getenv(s.TokenEnv)
				if t == "" {
					return nil, fmt.Errorf("server %s: %s is empty", s.Name, s.TokenEnv)
				}
				h["Authorization"] = "Bearer " + t
			}
			for hdr, ev := range s.HeadersEnv {
				h[hdr] = os.Getenv(ev)
			}
			up = &mcp.HTTP{URL: s.URL, Headers: h}
		case len(s.Command) > 0 && s.URL == "":
			var extra []string
			for k, ev := range s.Env {
				extra = append(extra, k+"="+os.Getenv(ev))
			}
			up = &mcp.Stdio{Command: s.Command, Env: extra}
		default:
			return nil, fmt.Errorf("server %s: give url or command, not both", s.Name)
		}
		out = append(out, &toolbox.Server{Name: s.Name, Client: up, Hide: s.Hide, About: s.About})
	}
	return out, nil
}
