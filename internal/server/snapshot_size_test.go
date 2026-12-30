package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// snapshotAt100Apps serves the snapshot of a daemon with 100 apps, each with
// two services (10 env keys and 5 labels each, plus a command and an
// entrypoint) and two containers that carry the same. It returns the body.
func snapshotAt100Apps(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	ctrl, err := app.New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for i := range 100 {
		name := fmt.Sprintf("app%03d", i)
		env := map[string]string{}
		labels := map[string]string{}
		for k := range 10 {
			env[fmt.Sprintf("SETTING_%d", k)] = fmt.Sprintf("value-%d-of-%s", k, name)
		}
		for k := range 5 {
			labels[fmt.Sprintf("com.example.label-%d", k)] = "a-label-value"
		}
		command := []string{"serve", "--config", "/etc/app.conf"}
		entrypoint := []string{"/usr/local/bin/entry"}
		desired := &model.ComposeProject{Name: name, Services: map[string]model.Service{
			"web": {Image: "busybox:1.36", Command: command, Entrypoint: entrypoint, Env: env, Labels: labels,
				Ports: []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp"}}, Volumes: []string{"/srv/web:/data"}},
			"db": {Image: "postgres:16", Command: command, Entrypoint: entrypoint, Env: env, Labels: labels,
				Networks: []string{"backend"}},
		}, Networks: map[string]model.NetworkSpec{"backend": {}}}
		live := []model.Container{
			{ID: name + "-web-id", Name: name + "-web-1", Project: name, Service: "web", Image: "busybox:1.36",
				State: "running", Health: "healthy", StartedAt: started, RestartPolicy: "always",
				Command: command, Entrypoint: entrypoint, Env: env, Labels: labels,
				Ports: []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp"}}, Volumes: []string{"/srv/web:/data"}, Networks: []string{"default"}},
			{ID: name + "-db-id", Name: name + "-db-1", Project: name, Service: "db", Image: "postgres:16",
				State: "running", Health: "healthy", StartedAt: started, RestartPolicy: "always",
				Command: command, Entrypoint: entrypoint, Env: env, Labels: labels, Networks: []string{"backend"}},
		}
		ctrl.Store.Set(&model.AppStatus{App: name, Host: "mock", Sync: model.SyncSynced, Health: model.HealthHealthy,
			Desired: desired, Live: live})
	}
	code, body := call(t, Handler(local.New(ctrl)), http.MethodGet, "/v1/snapshot", "")
	if code != http.StatusOK {
		t.Fatalf("snapshot = %d %s", code, body)
	}
	return body
}

// jsonKeys is the sorted key set of a JSON object decoded into a map.
func jsonKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestSnapshotLeavesOutUnreadFields: the served snapshot carries only the
// desired and live fields a client draws. Nothing reads a service's env,
// labels, command or entrypoint, a container's id, project, env, labels,
// command or entrypoint, or the desired services, networks and volumes, so
// none of them is served. The body's size is logged: it is the number the
// CHANGELOG line states.
func TestSnapshotLeavesOutUnreadFields(t *testing.T) {
	body := snapshotAt100Apps(t)
	t.Logf("snapshot at 100 apps: %d bytes", len(body))

	var snap struct {
		Apps []struct {
			Desired map[string]json.RawMessage   `json:"desired"`
			Live    []map[string]json.RawMessage `json:"live"`
		} `json:"Apps"`
	}
	if err := json.Unmarshal([]byte(body), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(snap.Apps) != 100 {
		t.Fatalf("apps = %d, want 100", len(snap.Apps))
	}
	app := snap.Apps[0]
	if got, want := jsonKeys(app.Desired), []string{"Name"}; !reflect.DeepEqual(got, want) {
		t.Errorf("desired keys = %v, want %v", got, want)
	}
	wantLive := []string{"Health", "Image", "Name", "Networks", "Ports", "RestartPolicy", "Service", "StartedAt", "State", "Volumes"}
	if len(app.Live) != 2 {
		t.Fatalf("live = %d containers, want 2", len(app.Live))
	}
	for i, ct := range app.Live {
		keys := make(map[string]json.RawMessage, len(ct))
		for k, v := range ct {
			keys[k] = v
		}
		if got := jsonKeys(keys); !reflect.DeepEqual(got, wantLive) {
			t.Errorf("live[%d] keys = %v, want %v", i, got, wantLive)
		}
	}
}

// TestSnapshotKeepsEveryReadField: each field a client reads still reaches the
// decoded snapshot with its value. The readers are the TUI's overview and
// container views (name, service, image, state, health, start time, restart
// policy, ports, volumes, networks) and the desired project's name.
func TestSnapshotKeepsEveryReadField(t *testing.T) {
	var snap client.Snapshot
	if err := json.Unmarshal([]byte(snapshotAt100Apps(t)), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	st := snap.Apps[0]
	if st.Desired == nil || st.Desired.Name != "app000" {
		t.Errorf("desired name = %+v, want app000", st.Desired)
	}
	if len(st.Live) != 2 {
		t.Fatalf("live = %d containers, want 2", len(st.Live))
	}
	web := st.Live[0]
	want := model.Container{
		Name: "app000-web-1", Service: "web", Image: "busybox:1.36", State: "running", Health: "healthy",
		StartedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), RestartPolicy: "always",
		Ports: []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp"}}, Volumes: []string{"/srv/web:/data"},
		Networks: []string{"default"},
	}
	if !reflect.DeepEqual(web, want) {
		t.Errorf("live[0] = %+v, want %+v", web, want)
	}
}
