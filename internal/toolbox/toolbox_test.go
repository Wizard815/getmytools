package toolbox

import (
	"context"
	"testing"

	"github.com/wizard815/getmytools/internal/fakes"
	"github.com/wizard815/getmytools/internal/mcp"
)

func TestToolbox_NamesHideTokenAndStreams(t *testing.T) {
	a := fakes.NewUpstream(map[string]string{"read_logs": "logs", "delete_all": "danger"})
	a.Token, a.SSE = "tok", true
	defer a.Close()
	down := fakes.NewUpstream(map[string]string{"x": "y"})
	down.Close()
	b := New([]*Server{
		{Name: "titan", Client: &mcp.HTTP{URL: a.URL, Headers: map[string]string{"Authorization": "Bearer tok"}}, Hide: []string{"delete_*"}},
		{Name: "gone", Client: &mcp.HTTP{URL: down.URL}},
	})
	b.Refresh(context.Background())
	all := b.All()
	if len(all) != 1 || all[0].Name != "titan__read_logs" || all[0].Tool.Name != "titan__read_logs" {
		t.Fatalf("tools: %+v", all)
	}
	sh := b.Shelves()
	if sh[1].Server != "gone" || sh[1].Error == "" {
		t.Fatalf("shelves: %+v", sh)
	}
	res, err := b.Call(context.Background(), "titan__read_logs", nil)
	if err != nil || len(a.Called()) != 1 || a.Called()[0] != "read_logs" {
		t.Fatalf("call: %s %v %v", res, err, a.Called())
	}
	if _, err := b.Call(context.Background(), "titan__delete_all", nil); err == nil {
		t.Fatal("a hidden tool ran")
	}
}
