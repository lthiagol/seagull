package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// TestStatusesLeaveOutEnvValues: the snapshot carries no env (no client reads
// it), and the store's own status keeps the real values (the reconciler diffs
// against them, so a masked store would recreate every container).
func TestStatusesLeaveOutEnvValues(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Store.Set(&model.AppStatus{
		App:  "ev",
		Host: "mock",
		Desired: &model.ComposeProject{Services: map[string]model.Service{
			"web": {Image: "busybox", Env: map[string]string{"GREETING": "hi-from-secret", "EMPTY": ""}},
		}},
		Live: []model.Container{{Name: "ev-web-1", Service: "web",
			Env: map[string]string{"GREETING": "hi-from-secret", "PATH": "/usr/bin"}}},
	})

	sts := c.Statuses()
	if len(sts) != 1 || sts[0].Desired == nil || len(sts[0].Live) != 1 {
		t.Fatalf("Statuses = %+v", sts)
	}
	if sts[0].Desired.Services != nil {
		t.Errorf("desired services = %v, want none in the snapshot", sts[0].Desired.Services)
	}
	if sts[0].Live[0].Env != nil {
		t.Errorf("live env = %v, want none in the snapshot", sts[0].Live[0].Env)
	}

	st, ok := c.Store.Get("ev")
	if !ok {
		t.Fatal("store lost the status")
	}
	if got, want := st.Desired.Services["web"].Env, (map[string]string{"GREETING": "hi-from-secret", "EMPTY": ""}); !reflect.DeepEqual(got, want) {
		t.Errorf("store desired env = %v, want %v (masking leaked into the store)", got, want)
	}
	if got, want := st.Live[0].Env, (map[string]string{"GREETING": "hi-from-secret", "PATH": "/usr/bin"}); !reflect.DeepEqual(got, want) {
		t.Errorf("store live env = %v, want %v (masking leaked into the store)", got, want)
	}
}

// TestStatusesLeaveOutCommandEntrypointLabels: a secret in a service's command,
// entrypoint or label reaches no snapshot, desired or live, in any field of
// its JSON form: the snapshot leaves those fields out. The store keeps the
// real values.
func TestStatusesLeaveOutCommandEntrypointLabels(t *testing.T) {
	const secret = "hunter2"
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Store.Set(&model.AppStatus{
		App:  "ev",
		Host: "mock",
		Desired: &model.ComposeProject{Services: map[string]model.Service{
			"web": {
				Image:      "redis:7",
				Command:    []string{"redis-server", "--password", secret},
				Entrypoint: []string{"docker-entrypoint.sh", "--token=" + secret},
				Labels:     map[string]string{"com.example.role": "cache", "auth": secret},
			},
		}},
		Live: []model.Container{{Name: "ev-web-1", Service: "web", Image: "redis:7",
			Command:    []string{"redis-server", "--password", secret},
			Entrypoint: []string{"docker-entrypoint.sh", "--token=" + secret},
			Labels:     map[string]string{"com.example.role": "cache", "auth": secret}}},
	})

	sts := c.Statuses()
	if len(sts) != 1 || sts[0].Desired == nil || len(sts[0].Live) != 1 {
		t.Fatalf("Statuses = %+v", sts)
	}
	raw, err := json.Marshal(sts)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("snapshot leaks the secret: %s", raw)
	}

	if sts[0].Desired.Services != nil {
		t.Errorf("desired services = %v, want none in the snapshot", sts[0].Desired.Services)
	}
	if live := sts[0].Live[0]; live.Command != nil || live.Entrypoint != nil || live.Labels != nil {
		t.Errorf("live command/entrypoint/labels = %v %v %v, want none in the snapshot", live.Command, live.Entrypoint, live.Labels)
	}

	st, ok := c.Store.Get("ev")
	if !ok {
		t.Fatal("store lost the status")
	}
	if got := st.Desired.Services["web"].Command; got[2] != secret {
		t.Errorf("store desired command = %v, want the real value (masking leaked into the store)", got)
	}
	if got := st.Live[0].Labels["auth"]; got != secret {
		t.Errorf("store live label = %q, want the real value (masking leaked into the store)", got)
	}
}

// TestStatusesEqualPerRead: the snapshot copies a read carries are the same as
// building them from each status on every read (the reference is snapshotProject
// and snapshotLive themselves), for statuses with and without a project,
// containers, commands and labels.
func TestStatusesEqualPerRead(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	full := &model.AppStatus{
		App:  "ev",
		Host: "mock",
		Desired: &model.ComposeProject{Name: "ev", Services: map[string]model.Service{
			"web": {Image: "redis:7", Env: map[string]string{"TOKEN": "s3cret", "EMPTY": ""},
				Command: []string{"redis-server", "--password", "s3cret"}, Labels: map[string]string{"auth": "s3cret"}},
			"db": {Image: "postgres:16", Entrypoint: []string{"docker-entrypoint.sh", "--token=s3cret"}},
		}},
		Live: []model.Container{
			{Name: "ev-web-1", Service: "web", Env: map[string]string{"TOKEN": "s3cret"}, Labels: map[string]string{"auth": "s3cret"}},
			{Name: "ev-db-1", Service: "db", Command: []string{"postgres", "-c", "x"}},
		},
	}
	bare := &model.AppStatus{App: "ev", Host: "mock", Error: "blocked"}
	for _, st := range []*model.AppStatus{full, bare} {
		c.storeStatus(st)
		got := c.Statuses()
		if len(got) != 1 {
			t.Fatalf("Statuses = %d apps, want 1", len(got))
		}
		stored, _ := c.Store.Get("ev")
		if want := snapshotProject(stored.Desired); !reflect.DeepEqual(got[0].Desired, want) {
			t.Errorf("desired = %+v, want %+v", got[0].Desired, want)
		}
		if want := snapshotLive(stored.Live, stored.Desired); !reflect.DeepEqual(got[0].Live, want) {
			t.Errorf("live = %+v, want %+v", got[0].Live, want)
		}
	}
}

// TestStatusesReuseSnapshotCopies: a snapshot read hands out the copies built
// when the status was written: two reads share them, nothing is built again.
func TestStatusesReuseSnapshotCopies(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.storeStatus(&model.AppStatus{App: "ev", Host: "mock",
		Desired: &model.ComposeProject{Services: map[string]model.Service{"web": {Env: map[string]string{"A": "1"}}}},
		Live:    []model.Container{{Name: "ev-web-1", Env: map[string]string{"A": "1"}}}})
	first := c.Statuses()
	second := c.Statuses()
	if first[0].Desired != second[0].Desired {
		t.Error("second read rebuilt the desired copy")
	}
	if &first[0].Live[0] != &second[0].Live[0] {
		t.Error("second read rebuilt the live copy")
	}
}

// TestStatusesOmitSecretsAfterChange: a status stored with a secret in its env,
// then the secretEnv file changes on disk and the config reloads: every later
// snapshot leaves the env out, and neither the old nor the new secret appears
// in it.
func TestStatusesOmitSecretsAfterChange(t *testing.T) {
	const oldSecret, newSecret = "oldtoken-hunter2", "newtoken-hunter3"
	cfg := scrubConfig(t, "sc", "file:///nonexistent")
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.storeStatus(&model.AppStatus{App: "sc", Host: "mock",
		Desired: &model.ComposeProject{Services: map[string]model.Service{
			"web": {Image: "busybox", Env: map[string]string{"TOKEN": oldSecret}}}},
		Live: []model.Container{{Name: "sc-web-1", Service: "web", Env: map[string]string{"TOKEN": oldSecret}}}})

	next := scrubConfig(t, "sc", "file:///nonexistent")
	if err := os.WriteFile(next.Apps[0].SecretEnv, []byte("TOKEN="+newSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reload(next, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	sts := c.Statuses()
	raw, err := json.Marshal(sts)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, secret := range []string{oldSecret, newSecret} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("snapshot leaks %q: %s", secret, raw)
		}
	}
	if len(sts) != 1 || sts[0].Desired == nil || sts[0].Desired.Services != nil || sts[0].Live[0].Env != nil {
		t.Errorf("Statuses = %+v, want the app's env left out", sts)
	}
}

// TestStatusesFollowDirectStoreWrite: a status written straight to the store,
// past the controller, shows its own values, not the copies of the one it
// replaced.
func TestStatusesFollowDirectStoreWrite(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.storeStatus(&model.AppStatus{App: "ev", Host: "mock", Desired: &model.ComposeProject{Name: "old"}})
	c.Store.Set(&model.AppStatus{App: "ev", Host: "mock", Desired: &model.ComposeProject{Name: "new"}})
	sts := c.Statuses()
	if len(sts) != 1 || sts[0].Desired == nil {
		t.Fatalf("Statuses = %+v", sts)
	}
	if got, want := sts[0].Desired.Name, "new"; got != want {
		t.Errorf("desired name = %q, want %q", got, want)
	}
}

// TestDropStatusForgetsSnapshotCopies: removing an app drops its status and its
// snapshot copies; a status written later is copied from its own values.
func TestDropStatusForgetsSnapshotCopies(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.storeStatus(&model.AppStatus{App: "ev", Host: "mock",
		Desired: &model.ComposeProject{Services: map[string]model.Service{"web": {Env: map[string]string{"A": "1"}}}}})
	c.dropStatus("ev")
	if _, ok := c.redacted["ev"]; ok {
		t.Error("snapshot copies survived the removal")
	}
	if sts := c.Statuses(); len(sts) != 0 {
		t.Fatalf("Statuses after removal = %+v, want none", sts)
	}
}

// TestHostPillsFlagOnlyUnreachableHosts: a host is unreachable when one of its
// apps failed to observe the daemon; other errors and other hosts do not count.
func TestHostPillsFlagOnlyUnreachableHosts(t *testing.T) {
	cfg := &config.Config{Hosts: []config.Host{
		{Name: "down", Runtime: "mem"}, {Name: "up", Runtime: "mem"}, {Name: "broken", Runtime: "mem"}}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Store.Set(&model.AppStatus{App: "a", Host: "down", Sync: model.SyncError, Error: "observe live state: daemon gone", ObserveFailed: true})
	c.Store.Set(&model.AppStatus{App: "b", Host: "down", Sync: model.SyncSynced})
	c.Store.Set(&model.AppStatus{App: "c", Host: "up", Sync: model.SyncSynced})
	c.Store.Set(&model.AppStatus{App: "d", Host: "broken", Sync: model.SyncError, Error: "apply: no"})

	want := map[string]bool{"down": true, "up": false, "broken": false}
	pills := c.HostPills()
	if len(pills) != len(want) {
		t.Fatalf("HostPills = %+v, want %d hosts", pills, len(want))
	}
	for _, p := range pills {
		if p.Unreachable != want[p.Name] {
			t.Errorf("host %s unreachable = %v, want %v", p.Name, p.Unreachable, want[p.Name])
		}
	}
}

// BenchmarkStatusesSnapshot: a snapshot read over 100 apps, each with a few
// env keys, labels and one container. The snapshot copies should be built when
// a status is written, not on every read.
func BenchmarkStatusesSnapshot(b *testing.B) {
	const apps = 100
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
	for i := 0; i < apps; i++ {
		cfg.Apps = append(cfg.Apps, config.App{Name: fmt.Sprintf("app%03d", i), Repo: "file:///nonexistent",
			Ref: "main", Path: "docker-compose.yml", Host: "mock"})
	}
	c, err := New(cfg, filepath.Join(b.TempDir(), "git"))
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	for _, a := range cfg.Apps {
		env := map[string]string{"A": "one", "B": "two", "C": "three", "D": "four"}
		c.Store.Set(&model.AppStatus{App: a.Name, Host: "mock",
			Desired: &model.ComposeProject{Name: a.Name, Services: map[string]model.Service{
				"web": {Image: "busybox", Env: env, Labels: map[string]string{"role": "web"}}}},
			Live: []model.Container{{Name: a.Name + "-web-1", Service: "web", Env: env,
				Labels: map[string]string{"role": "web"}}}})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if n := len(c.Statuses()); n != apps {
			b.Fatalf("Statuses = %d apps, want %d", n, apps)
		}
	}
}

// TestFallbackViewIsNotCached: a status the cache does not hold (written past
// putStatus, or dropped mid-read) is copied for that read only: the cache
// keeps no entry for it, so nothing outlives a dropStatus.
func TestFallbackViewIsNotCached(t *testing.T) {
	c, err := New(secretSyncConfig("ev", "file:///nonexistent"), t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Store.Set(&model.AppStatus{App: "ev", Host: "mock", Desired: &model.ComposeProject{Name: "ev"}})
	if sts := c.Statuses(); len(sts) != 1 || sts[0].Desired == nil || sts[0].Desired.Name != "ev" {
		t.Fatalf("Statuses = %+v, want the name carried", sts)
	}
	c.viewMu.Lock()
	_, cached := c.redacted["ev"]
	c.viewMu.Unlock()
	if cached {
		t.Error("a fallback read cached a view: a status dropped mid-read would leave it behind")
	}
}

// The snapshot marks the containers of a service that is not desired, as its
// project has no services to tell them by. The stored status is not changed, and
// without a desired project nothing is marked.
func TestStatusesMarkUndesired(t *testing.T) {
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}, filepath.Join(t.TempDir(), "repos"))
	if err != nil {
		t.Fatal(err)
	}
	marks := func(desired *model.ComposeProject) map[string]bool {
		t.Helper()
		c.Store.Set(&model.AppStatus{App: "blog", Host: "mock", Desired: desired,
			Live: []model.Container{{Name: "blog-web-1", Service: "web"}, {Name: "blog-debug-1", Service: "debug"}}})
		out := map[string]bool{}
		for _, ct := range c.Statuses()[0].Live {
			out[ct.Name] = ct.Undesired
		}
		st, _ := c.Store.Get("blog")
		for _, ct := range st.Live {
			if ct.Undesired {
				t.Errorf("the stored %s is marked", ct.Name)
			}
		}
		return out
	}
	web := &model.ComposeProject{Services: map[string]model.Service{"web": {}}}
	if got, want := marks(web), map[string]bool{"blog-web-1": false, "blog-debug-1": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("marks %v, want %v", got, want)
	}
	if got, want := marks(nil), map[string]bool{"blog-web-1": false, "blog-debug-1": false}; !reflect.DeepEqual(got, want) {
		t.Errorf("no desired project: marks %v, want %v", got, want)
	}
}
