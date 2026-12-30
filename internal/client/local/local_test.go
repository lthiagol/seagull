package local

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// TestWatchForwardsChangesUntilCancel: a controller change reaches the
// Watch channel, and cancelling the context closes it.
func TestWatchForwardsChangesUntilCancel(t *testing.T) {
	ctrl, err := app.New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := New(ctrl).Watch(ctx)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}

	ctrl.SetReconcilePaused("x", true) // records an event: a change
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("change not forwarded")
	}

	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("value after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch channel not closed after cancel")
	}
}

// TestSnapshotNamesTheNotifyChannels: the snapshot carries the channel names
// the controller has in effect, and not the ntfy server, topic or token.
func TestSnapshotNamesTheNotifyChannels(t *testing.T) {
	cfg := &config.Config{
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Notify: config.Notify{Ntfy: &config.Ntfy{Server: "https://ntfy.example", Topic: "topic-secret"}},
	}
	ctrl, err := app.New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap, err := New(ctrl).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Notify) != 1 || snap.Notify[0] != "ntfy" {
		t.Fatalf("notify = %v, want [ntfy]", snap.Notify)
	}
	if joined := strings.Join(snap.Notify, " "); strings.Contains(joined, "ntfy.example") || strings.Contains(joined, "topic-secret") {
		t.Fatalf("snapshot leaks the server or topic: %q", joined)
	}
}

// TestSnapshotCountsConfigAppsBeforeAnyPass: a config app counts in the first
// snapshot, before a pass has stored its status, and a config with none says 0.
func TestSnapshotCountsConfigAppsBeforeAnyPass(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "blog", Host: "mock"}},
	}
	ctrl, err := app.New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap, err := New(ctrl).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Apps) != 0 {
		t.Fatalf("apps = %d before a pass, want 0", len(snap.Apps))
	}
	if snap.ConfigApps == nil || *snap.ConfigApps != 1 {
		t.Fatalf("configApps = %v, want 1", snap.ConfigApps)
	}

	empty, err := app.New(&config.Config{Hosts: cfg.Hosts}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap, err = New(empty).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.ConfigApps == nil || *snap.ConfigApps != 0 {
		t.Fatalf("no apps: configApps = %v, want 0", snap.ConfigApps)
	}
}

// TestEventsFiltersByAppAndHost: the App filter takes one app, the Host
// filter the apps whose status is on that host (an app with no status is on
// no host), both together intersect, and Total counts the selected events.
func TestEventsFiltersByAppAndHost(t *testing.T) {
	ctrl, err := app.New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	st := ctrl.Store
	st.Set(&model.AppStatus{App: "a", Host: "h1"})
	st.Set(&model.AppStatus{App: "b", Host: "h2"})
	st.Set(&model.AppStatus{App: "c", Host: "h1"})
	at := time.Unix(1_700_000_000, 0)
	st.AppendEvent(model.Event{App: "a", Time: at, Summary: "a1"})
	st.AppendEvent(model.Event{App: "b", Time: at.Add(time.Second), Summary: "b1"})
	st.AppendEvent(model.Event{App: "c", Time: at.Add(2 * time.Second), Summary: "c1"})
	st.AppendEvent(model.Event{App: "gone", Time: at.Add(3 * time.Second), Summary: "g1"})
	st.AppendEvent(model.Event{App: "a", Time: at.Add(4 * time.Second), Summary: "a2"})

	cases := []struct {
		name  string
		q     client.EventQuery
		want  string
		total int
	}{
		{"all", client.EventQuery{}, "a2 g1 c1 b1 a1", 5},
		{"all limit 2", client.EventQuery{Limit: 2}, "a2 g1", 5},
		{"app", client.EventQuery{App: "a"}, "a2 a1", 2},
		{"host", client.EventQuery{Host: "h1"}, "a2 c1 a1", 3},
		{"app on host", client.EventQuery{App: "b", Host: "h1"}, "", 0},
		{"app with no status on host", client.EventQuery{App: "gone", Host: "h1"}, "", 0},
	}
	b := New(ctrl)
	for _, tc := range cases {
		evs, total, err := b.Events(context.Background(), tc.q)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, ev := range evs {
			got = append(got, ev.Summary)
		}
		if strings.Join(got, " ") != tc.want || total != tc.total {
			t.Fatalf("%s: got [%s] total %d, want [%s] total %d", tc.name, strings.Join(got, " "), total, tc.want, tc.total)
		}
	}
}

// TestHasAppKnowsConfigAndStore: a config app counts before its first pass has
// stored a status, and so does a name only the store holds.
func TestHasAppKnowsConfigAndStore(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "blog", Host: "mock"}},
	}
	ctrl, err := app.New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	be := New(ctrl)
	ctx := context.Background()
	ctrl.Store.Set(&model.AppStatus{App: "stored", Host: "mock"})
	for name, want := range map[string]bool{"blog": true, "stored": true, "nope": false} {
		ok, err := be.HasApp(ctx, name)
		if err != nil || ok != want {
			t.Fatalf("HasApp(%s) = %v, %v; want %v", name, ok, err, want)
		}
	}
}

// TestNewAppTakesCommands: the API takes a command for an app that has no
// status yet, and still answers 404 for a name nobody configured.
func TestNewAppTakesCommands(t *testing.T) {
	ctrl, err := app.New(&config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "blog", Host: "mock"}},
	}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := server.Handler(New(ctrl))
	post := func(name string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/apps/"+name+"/paused", strings.NewReader(`{"paused":true}`)))
		return w
	}
	if w := post("blog"); w.Code/100 != 2 || !ctrl.IsPaused("blog") {
		t.Errorf("pause a new app = %d %s, paused %v; want 2xx and paused", w.Code, w.Body, ctrl.IsPaused("blog"))
	}
	if w := post("nope"); w.Code != 404 {
		t.Errorf("pause an unknown app = %d, want 404", w.Code)
	}
}

// TestSettingsThroughLocal: the snapshot carries the interval in effect in its
// short form, and SetSettings reaches the controller.
func TestSettingsThroughLocal(t *testing.T) {
	ctrl, err := app.New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	b := New(ctrl)
	if snap, err := b.Snapshot(ctx); err != nil || snap.GitInterval != "30m" {
		t.Errorf("default: %q, %v", snap.GitInterval, err)
	}
	// No config file: the controller's answer comes through.
	every := "15m"
	if err := b.SetSettings(ctx, "any", model.Settings{Interval: &every}); !errors.Is(err, model.ErrNoConfigFile) {
		t.Errorf("set: %v", err)
	}
}
