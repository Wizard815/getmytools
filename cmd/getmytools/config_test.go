package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfig_KeysAndServers(t *testing.T) {
	t.Setenv("GMT_KEY_TITAN", "short")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "16") {
		t.Fatalf("short key taken: %v", err)
	}
	t.Setenv("GMT_KEY_TITAN", "titan-key-0123456789")
	t.Setenv("GMT_ALLOW_TITAN", "titan__*, shell__bash")
	t.Setenv("GMT_ADMIN", "titan")
	t.Setenv("GMT_MODEL_URL", "http://argos/v1")
	t.Setenv("GMT_MODEL", "getmytools-picker")
	t.Setenv("GMT_MODEL_CALLS", "off")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Callers) != 1 || c.Callers[0].Name != "titan" || len(c.Callers[0].Allow) != 2 || !c.Callers[0].Admin {
		t.Fatalf("callers: %+v", c.Callers[0])
	}
	if c.Model != nil {
		t.Fatal("model set though model calls are off")
	}

	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "s.json")
		os.WriteFile(p, []byte(s), 0o600)
		return p
	}
	if _, err := loadServers(write(`{"servers":[{"name":"radio","url":"http://r/mcp","token_env":"NOPE_EMPTY"}]}`)); err == nil {
		t.Fatal("empty token env taken")
	}
	if _, err := loadServers(write(`{"servers":[{"name":"a__b","url":"http://r/mcp"}]}`)); err == nil {
		t.Fatal("name with __ taken")
	}
	if _, err := loadServers(write(`{"servers":[{"name":"a","url":"http://r/mcp","command":["x"]}]}`)); err == nil {
		t.Fatal("url and command both taken")
	}
	t.Setenv("RADIO_KEY", "k")
	s, err := loadServers(write(`{"servers":[{"name":"radio","url":"http://r/mcp","token_env":"RADIO_KEY"},{"name":"fs","command":["mcp-fs"]}]}`))
	if err != nil || len(s) != 2 {
		t.Fatalf("servers: %v %v", s, err)
	}
}
