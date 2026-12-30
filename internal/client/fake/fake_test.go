package fake

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// TestLogsAppliesLogTail: the fake bounds a read like the runtimes do: tail 0
// is the default tail, and a huge tail is the maximum; the newest lines stay.
func TestLogsAppliesLogTail(t *testing.T) {
	b := New(nil, nil)
	var lines []model.LogLine
	for i := 0; i < 1500; i++ {
		lines = append(lines, model.LogLine{Stream: "stdout", Text: fmt.Sprint(i)})
	}
	b.LogLines = map[string][]model.LogLine{"c": lines}
	for _, tc := range []struct{ tail, want int }{{0, runtime.DefaultLogTail}, {5000, runtime.MaxLogTail}, {5, 5}} {
		got, err := b.Logs(context.Background(), "app", "c", tc.tail)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != tc.want || got[len(got)-1].Text != "1499" {
			t.Errorf("tail %d: %d lines ending %q, want %d ending \"1499\"", tc.tail, len(got), got[len(got)-1].Text, tc.want)
		}
	}
}

// TestHasAppAnswersWithoutASnapshot: a name check reads Apps directly, so it
// is not counted as a snapshot read, and an error the backend is set to fail
// with reaches the caller.
func TestHasAppAnswersWithoutASnapshot(t *testing.T) {
	b := New(nil, []model.AppStatus{{App: "blog"}})
	if ok, err := b.HasApp(context.Background(), "blog"); !ok || err != nil {
		t.Fatalf("HasApp(blog) = %v, %v", ok, err)
	}
	if ok, _ := b.HasApp(context.Background(), "nope"); ok {
		t.Fatal("HasApp(nope) = true")
	}
	if b.SnapshotCalls != 0 {
		t.Fatalf("snapshot reads = %d, want 0", b.SnapshotCalls)
	}
	b.Err = errors.New("down")
	if _, err := b.HasApp(context.Background(), "blog"); err == nil {
		t.Fatal("HasApp with Err set = nil error")
	}
}

// TestSetAppInterval: SetApp's interval shows in the app's status, "0" as none.
func TestSetAppInterval(t *testing.T) {
	b := New(nil, []model.AppStatus{{App: "web"}})
	for _, tc := range []struct{ set, want string }{{"15m", "15m"}, {"0", ""}} {
		if err := b.SetApp(context.Background(), "web", model.AppSettings{Interval: &tc.set}); err != nil {
			t.Fatal(err)
		}
		snap, err := b.Snapshot(context.Background())
		if err != nil || snap.Apps[0].Interval != tc.want {
			t.Errorf("set %q: %q, %v; want %q", tc.set, snap.Apps[0].Interval, err, tc.want)
		}
	}
}
