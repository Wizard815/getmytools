package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// When run as a helper, the test binary is a tiny stdio MCP server.
func TestMain(m *testing.M) {
	if os.Getenv("GMT_TEST_STDIO_SERVER") == "1" {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			var r Req
			json.Unmarshal(sc.Bytes(), &r)
			if len(r.ID) == 0 {
				continue
			}
			var res any
			switch r.Method {
			case "initialize":
				// Ask the client something first: it must answer and go on.
				fmt.Println(`{"jsonrpc":"2.0","id":"s1","method":"roots/list"}`)
				res = map[string]any{"protocolVersion": ProtocolVersion}
			case "tools/list":
				res = map[string]any{"tools": []Tool{{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}}}
			case "tools/call":
				res = TextResult("echo "+os.Getenv("SECRET_FOR_CHILD")+" "+string(r.Params), false)
			}
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": r.ID, "result": res})
			fmt.Println(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
			fmt.Println(string(b))
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestMCP_StdioClient(t *testing.T) {
	s := &Stdio{Command: []string{os.Args[0]}, Env: []string{"GMT_TEST_STDIO_SERVER=1", "SECRET_FOR_CHILD=abc"}}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, err := s.List(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("list: %v %v", tools, err)
	}
	res, err := s.Call(ctx, "echo", json.RawMessage(`{"x":1}`))
	if err != nil || !strings.Contains(string(res), "echo abc") {
		t.Fatalf("call: %s %v", res, err)
	}
}
