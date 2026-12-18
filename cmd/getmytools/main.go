// getmytools is the helper between a working model and a big toolbox:
// it holds every tool from every MCP server and hands the model only
// the few an ask needs, learning over time which ones those are.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wizard815/getmytools/internal/memory"
	"github.com/wizard815/getmytools/internal/picker"
	"github.com/wizard815/getmytools/internal/server"
	"github.com/wizard815/getmytools/internal/toolbox"
)

const usage = `getmytools: hands a model only the tools it asks for.

  getmytools serve          MCP at /mcp, API at /api, page at /
  getmytools stdio          MCP on stdin/stdout (for a harness that starts it)
  getmytools pick "ask"     show what an ask would get (hands nothing over)
  getmytools list           list the toolbox

Settings are GMT_* environment variables; see README.md.`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "getmytools:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		fmt.Println(usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cmd == "stdio" {
		log.SetOutput(os.Stderr) // stdout is the MCP pipe
	}
	ups, err := loadServers(cfg.ServersFile)
	if err != nil {
		return err
	}
	box := toolbox.New(ups)
	defer box.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	box.Refresh(ctx)

	dataDir := cfg.Data
	if cmd == "pick" || cmd == "list" {
		dataDir = "" // look only: leave memory alone
	}
	var mem *memory.Store
	if cmd != "list" {
		if mem, err = memory.Open(dataDir); err != nil {
			return fmt.Errorf("memory in %s: %w", dataDir, err)
		}
		defer mem.Close()
	}
	pk := &picker.Picker{Box: box, Mem: mem, Model: cfg.Model, Embed: cfg.Embed, Max: cfg.Max, Short: cfg.Short, Full: cfg.Full, FastAt: cfg.Fast, Check: cfg.Check, Notes: cfg.Notes}
	sv := &server.Server{Box: box, Picker: pk, Mem: mem, Callers: cfg.Callers, Always: cfg.Always,
		MaxHeld: cfg.Held, WarmMin: cfg.WarmMin, WarmShare: cfg.WarmShare, Idle: cfg.Idle}
	sv.Init()

	switch cmd {
	case "list":
		for _, s := range box.Shelves() {
			fmt.Printf("%s: %d tools %s\n", s.Server, s.Tools, s.Error)
		}
		for _, e := range box.All() {
			fmt.Printf("  %s  %s\n", e.Name, firstLine(e.Tool.Description))
		}
		return nil
	case "pick":
		want := strings.Join(args, " ")
		if want == "" {
			return errors.New(`say the ask: getmytools pick "read the plex logs"`)
		}
		p := pk.Pick(ctx, picker.Ask{Want: want})
		b, _ := json.MarshalIndent(p, "", "  ")
		fmt.Println(string(b))
		return nil
	case "stdio":
		go refresh(ctx, box, cfg.Refresh)
		done := make(chan struct{})
		go func() { sv.Run(ctx); close(done) }()
		err := sv.ServeStdio(ctx, cfg.StdioCaller, os.Stdin, os.Stdout)
		stop()
		<-done
		return err
	case "serve":
		if len(cfg.Callers) == 0 {
			return errors.New("no callers: set GMT_KEY_<NAME> (and GMT_ALLOW_<NAME>) for each harness")
		}
		go refresh(ctx, box, cfg.Refresh)
		done := make(chan struct{})
		go func() { sv.Run(ctx); close(done) }()
		srv := &http.Server{Addr: cfg.Addr, Handler: sv.Handler(), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv.Shutdown(c)
		}()
		model := "off (words and memory only)"
		if cfg.Model != nil {
			model = cfg.Model.Name
		}
		log.Printf("getmytools on %s: %d tools on %d shelves, decision model %s", cfg.Addr, len(box.All()), len(box.Shelves()), model)
		err := srv.ListenAndServe()
		stop()
		<-done // sessions ended, memory saved
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}

func refresh(ctx context.Context, box *toolbox.Box, every time.Duration) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			box.Refresh(ctx)
		}
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 90 {
		s = s[:90] + "…"
	}
	return s
}
