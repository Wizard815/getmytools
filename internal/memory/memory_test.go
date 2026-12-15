package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemory_SavesLoadsAndLogs(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.Given([]string{"titan__read_logs", "ha__lights_off"})
	m.Called("titan__read_logs", []string{"plex", "down"}, true, false)
	m.Unused("ha__lights_off", []string{"plex"})
	m.SessionDone("titan", []string{"titan__read_logs", "shell__bash"})
	m.Log(Event{Kind: "give", Caller: "titan", Tools: []string{"titan__read_logs"}})
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	h := m2.Hint([]string{"plex"}, []string{"shell__bash"})
	if h.Words["titan__read_logs"] != 1 || h.Words["ha__lights_off"] != 0 {
		t.Fatalf("words after reload: %v", h.Words)
	}
	if h.Pals["titan__read_logs"] != 1 {
		t.Fatalf("pals after reload: %v", h.Pals)
	}
	if kit := m2.Starter("titan", 1, 0.5); len(kit) != 2 {
		t.Fatalf("starter kit: %v", kit)
	}
	if kit := m2.Starter("titan", 2, 0.5); len(kit) != 0 {
		t.Fatalf("starter kit before enough sessions: %v", kit)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "picks.jsonl"))
	if !strings.Contains(string(log), `"kind":"give"`) {
		t.Fatalf("picks log: %s", log)
	}
	m2.Forget("titan__read_logs")
	if r := m2.Report(); len(r.Tools) != 1 || r.Tools[0].Tool != "ha__lights_off" {
		t.Fatalf("after forget: %+v", r.Tools)
	}
}

func TestMemory_NilForgets(t *testing.T) {
	var m *Store
	m.Given([]string{"x"})
	m.Called("x", nil, true, false)
	if len(m.Hint([]string{"a"}, nil).Words) != 0 || m.Starter("a", 0, 0) != nil {
		t.Fatal("nil memory remembered something")
	}
}
