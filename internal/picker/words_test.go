package picker

import (
	"reflect"
	"testing"
)

func TestPicker_Words(t *testing.T) {
	got := Words("Read the container_logs for readLogs, restarting Plex boxes and the services")
	want := []string{"read", "container", "log", "read", "log", "restart", "plex", "box", "service"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %q, want %q", got, want)
	}
}
