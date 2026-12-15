package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/wizard815/getmytools/internal/mcp"
)

// ServeStdio speaks MCP on one pipe pair for one caller (a harness that
// starts getmytools as a command). One process is one session.
func (sv *Server) ServeStdio(ctx context.Context, c *Caller, in io.Reader, out io.Writer) error {
	s := sv.newSession(c, "")
	defer sv.endSession(s.id)
	var wmu sync.Mutex
	write := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		out.Write(append(b, '\n'))
		wmu.Unlock()
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for sc.Scan() {
		var req mcp.Req
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			write(rpcError(nil, -32700, "parse error"))
			continue
		}
		if req.Method == "" { // an answer to something we never ask
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := sv.handle(ctx, s, req)
			if a.changed {
				write(listChanged)
			}
			if a.resp != nil {
				write(a.resp)
			}
		}()
	}
	return sc.Err()
}
