package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

const apiCompose = "name: api\nservices:\n  api:\n    image: nginx:1.27\n    ports: [\"9090:80\"]\n"

// appEditEnv is a controller loaded from a config file on disk, with web
// synced on the mem host, and the reload add/remove call (counted).
type appEditEnv struct {
	c       *Controller
	path    string
	repo    string
	state   string
	reloads int
	notes   *recordNotifier
}

func newAppEditEnv(t *testing.T, withFile bool) *appEditEnv {
	t.Helper()
	repo := strings.TrimPrefix(gitRepoTree(t, map[string]string{
		"apps/web/docker-compose.yml":  shopCompose,
		"apps/api/docker-compose.yml":  apiCompose,
		"apps/bad/docker-compose.yml":  "services: [not, a, map\n",
		"apps/sec/docker-compose.yml":  "name: sec\nservices:\n  s:\n    image: nginx:1.27\n    ports: [\"${PW}:80\"]\n",
		"apps/conf/docker-compose.yml": "name: conf\nservices:\n  c:\n    image: nginx:1.27\n    volumes: [\"./conf:/etc/conf:ro\"]\n",
		"apps/conf/conf/a.conf":        "a\n",
	}), "file://")
	e := &appEditEnv{repo: repo, state: t.TempDir(), notes: &recordNotifier{}}
	e.path = filepath.Join(e.state, "config.yaml")
	text := "# my hosts\nhosts:\n  - name: mock\n    runtime: mem\ndrafts:\n  dir: " + filepath.Join(e.state, "drafts") +
		"\napps:\n  - name: web # the shop\n    repo: file://" + repo +
		"\n    ref: main\n    path: apps/web/docker-compose.yml\n    host: mock\n"
	if err := os.WriteFile(e.path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(e.path)
	if err != nil {
		t.Fatal(err)
	}
	opts := []Option{WithNotifier(e.notes)}
	if withFile {
		opts = append(opts, WithConfigFile(e.path, func() {
			e.reloads++
			cfg, err := config.Load(e.path)
			if err != nil {
				e.c.ReloadFailed(err)
				return
			}
			e.c.Reload(cfg, false)
		}))
	}
	if e.c, err = New(cfg, filepath.Join(e.state, "repos"), opts...); err != nil {
		t.Fatal(err)
	}
	if st := e.c.Reconcile(context.Background(), "web", true); st == nil || st.Error != "" {
		t.Fatalf("first sync of web: %+v", st)
	}
	return e
}

func (e *appEditEnv) spec(name, path string) model.AppSpec {
	return model.AppSpec{Name: name, Repo: "file://" + e.repo, Ref: "main", Path: path, Host: "mock"}
}

func (e *appEditEnv) file(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckAppOK(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	events := e.c.Store.EventCount()
	notes := len(e.notes.evs)
	chk, err := e.c.CheckApp(ctx, e.spec("api", "apps/api/docker-compose.yml"))
	if err != nil || !chk.OK {
		t.Fatalf("check: %+v %v", chk, err)
	}
	if chk.Revision == "" || len(chk.Services) != 1 || chk.Services[0] != "api" {
		t.Errorf("revision/services: %+v", chk)
	}
	if chk.Diff == nil || len(chk.Diff.Items) != 1 || chk.Diff.Items[0].Type != model.DiffCreate {
		t.Errorf("diff: want one create, got %+v", chk.Diff)
	}
	if _, ok := e.c.Store.Get("api"); ok {
		t.Error("a check stored a status")
	}
	if e.c.Store.EventCount() != events || len(e.notes.evs) != notes {
		t.Error("a check left an event or notification behind")
	}
	if e.reloads != 0 {
		t.Error("a check reloaded")
	}
	if len(chk.Notes) != 0 {
		t.Errorf("a new project got notes: %v", chk.Notes)
	}
}

// A compose error that quotes an interpolated secretEnv value shows it
// masked, in the check and in the refused add.
func TestCheckAppMasksSecretEnv(t *testing.T) {
	e := newAppEditEnv(t, true)
	p := filepath.Join(e.state, "s.env")
	if err := os.WriteFile(p, []byte("PW=hunter2xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := e.spec("sec", "apps/sec/docker-compose.yml")
	s.SecretEnv = p
	chk, err := e.c.CheckApp(context.Background(), s)
	if err != nil || chk.OK {
		t.Fatalf("want a problem, got %+v %v", chk, err)
	}
	raw, _ := json.Marshal(chk)
	if strings.Contains(string(raw), "hunter2xyz") || !strings.Contains(string(raw), redacted) {
		t.Errorf("check shows the secret or no mask: %s", raw)
	}
	_, err = e.c.AddApp(context.Background(), s)
	if !errors.Is(err, model.ErrAppRefused) || strings.Contains(err.Error(), "hunter2xyz") {
		t.Errorf("refused add: %v", err)
	}
}

// secretEnv "~/x.env" opens under HOME, as the app's source reads it.
func TestCheckAppSecretEnvTilde(t *testing.T) {
	e := newAppEditEnv(t, true)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "x.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := e.spec("api", "apps/api/docker-compose.yml")
	s.SecretEnv = "~/x.env"
	if chk, err := e.c.CheckApp(context.Background(), s); err != nil || !chk.OK {
		t.Fatalf("check: %+v %v", chk, err)
	}
}

// An app whose compose project another app deploys is refused, by the check and by the
// add, also when it is the same file under another name.
func TestAddAppRefusesAnothersProject(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	if _, err := e.c.AddApp(ctx, e.spec("conf", "apps/conf/docker-compose.yml")); err != nil {
		t.Fatal(err)
	}
	if st := e.c.Reconcile(ctx, "conf", true); st == nil || st.Error != "" {
		t.Fatalf("sync conf: %+v", st)
	}
	s, reloads := e.spec("conf2", "apps/conf/docker-compose.yml"), e.reloads
	want := "project conf on mock is deployed by conf: give the compose file another name:, or remove conf first"
	chk, err := e.c.CheckApp(ctx, s)
	if err != nil || chk.OK || len(chk.Problems) != 1 || chk.Problems[0] != want {
		t.Errorf("check = %+v, %v; want the problem %q", chk, err, want)
	}
	if _, err := e.c.AddApp(ctx, s); !errors.Is(err, model.ErrAppRefused) || e.reloads != reloads {
		t.Errorf("add = %v with %d reloads, want it refused", err, e.reloads-reloads)
	}
}

// A removed app's containers keep running; checking it again diffs its
// relative binds against the checkout (no false drift) and says the add
// adopts the running project.
func TestCheckAppRemovedAppAdopts(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	s := e.spec("conf", "apps/conf/docker-compose.yml")
	if _, err := e.c.AddApp(ctx, s); err != nil {
		t.Fatal(err)
	}
	if st := e.c.Reconcile(ctx, "conf", true); st == nil || st.Error != "" {
		t.Fatalf("sync conf: %+v", st)
	}
	if err := e.c.RemoveApp("conf", "conf"); err != nil {
		t.Fatal(err)
	}
	chk, err := e.c.CheckApp(ctx, s)
	if err != nil || !chk.OK {
		t.Fatalf("check: %+v %v", chk, err)
	}
	if !chk.Diff.Empty() {
		t.Errorf("diff of the running project: %+v", chk.Diff)
	}
	want := []string{"project conf is already running on mock: adding adopts it"}
	if !reflect.DeepEqual(chk.Notes, want) {
		t.Errorf("notes = %q, want %q", chk.Notes, want)
	}
}

// On a remote docker endpoint a bind of checkout files is refused by the
// dry diff, so the check is not OK.
func TestCheckAppRemoteBindRefused(t *testing.T) {
	e := newAppEditEnv(t, true)
	rt, _ := e.c.runtimeFor("mock")
	rt.(*mem.Runtime).RemoteEndpoint = true
	chk, err := e.c.CheckApp(context.Background(), e.spec("conf", "apps/conf/docker-compose.yml"))
	if err != nil || chk.OK || !strings.Contains(strings.Join(chk.Problems, "\n"), "diff: ") ||
		!strings.Contains(strings.Join(chk.Problems, "\n"), "remote docker endpoint") {
		t.Fatalf("want the remote refusal, got %+v %v", chk, err)
	}
}

// Statuses show the repo without userinfo or query values.
func TestStatusesRedactRepo(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	text := "hosts:\n  - name: mock\n    runtime: mem\napps:\n  - name: t\n    repo: https://u:PASSWD@h/x.git?private_token=TOKEN\n    ref: dev\n    host: mock\n"
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(cfg, filepath.Join(dir, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	c.Store.Set(&model.AppStatus{App: "t", Host: "mock"})
	st := c.Statuses()
	if len(st) != 1 || st[0].Repo != "https://***@h/x.git?private_token=***" || st[0].Ref != "dev" {
		t.Fatalf("statuses: %+v", st)
	}
}

func TestCheckAppProblems(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	missingRef := e.spec("api", "apps/api/docker-compose.yml")
	missingRef.Ref = "nope"
	noSecret := e.spec("api", "apps/api/docker-compose.yml")
	noSecret.SecretEnv = filepath.Join(e.state, "missing.env")
	badHost := e.spec("api", "apps/api/docker-compose.yml")
	badHost.Host = "elsewhere"
	for name, tc := range map[string]struct {
		spec model.AppSpec
		want string
	}{
		"clash":       {e.spec("shop2", "apps/web/docker-compose.yml"), "clash"},
		"missing ref": {missingRef, "nope"},
		"bad compose": {e.spec("bad", "apps/bad/docker-compose.yml"), "repo"},
		"no secret":   {noSecret, "secretEnv"},
		"taken name":  {e.spec("web", "apps/api/docker-compose.yml"), "already"},
		"bad host":    {badHost, "not a configured host"},
		"empty repo":  {model.AppSpec{Name: "x", Host: "mock"}, "repo is empty"},
		"slash name":  {e.spec("a/b", "apps/api/docker-compose.yml"), "app name"},
		"blank path":  {e.spec("nopath", ""), "path is required"},
		"dotdot name": {e.spec("../x", "apps/api/docker-compose.yml"), "app name"},
	} {
		chk, err := e.c.CheckApp(ctx, tc.spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if chk.OK || !strings.Contains(strings.Join(chk.Problems, "\n"), tc.want) {
			t.Errorf("%s: want a problem with %q, got %+v", name, tc.want, chk)
		}
	}
}

func TestCheckAppUnreadableSecret(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	e := newAppEditEnv(t, true)
	p := filepath.Join(e.state, "secret.env")
	if err := os.WriteFile(p, []byte("A=1\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	s := e.spec("api", "apps/api/docker-compose.yml")
	s.SecretEnv = p
	chk, err := e.c.CheckApp(context.Background(), s)
	if err != nil || chk.OK {
		t.Fatalf("want refused, got %+v %v", chk, err)
	}
}

func TestAddAppWritesAndReloads(t *testing.T) {
	e := newAppEditEnv(t, true)
	before := e.file(t)
	if _, err := e.c.AddApp(context.Background(), e.spec("api", "apps/api/docker-compose.yml")); err != nil {
		t.Fatal(err)
	}
	after := e.file(t)
	if !bytes.HasPrefix(after, before) || !strings.Contains(string(after[len(before):]), "name: api") {
		t.Errorf("file not spliced:\n%s", after)
	}
	if e.reloads != 1 {
		t.Errorf("reloads = %d, want 1", e.reloads)
	}
	a, ok := e.c.appFor("api")
	if !ok || a.AutoSync {
		t.Fatalf("api after add: %+v %v", a, ok)
	}
}

func TestAddAppRefusedLeavesFile(t *testing.T) {
	e := newAppEditEnv(t, true)
	before := e.file(t)
	_, err := e.c.AddApp(context.Background(), e.spec("shop2", "apps/web/docker-compose.yml"))
	if !errors.Is(err, model.ErrAppRefused) {
		t.Fatalf("want refused, got %v", err)
	}
	if !bytes.Equal(before, e.file(t)) || e.reloads != 0 {
		t.Error("a refused add changed the file or reloaded")
	}
}

func TestRemoveAppKeepsContainers(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	if err := e.c.RemoveApp("web", "web"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(e.file(t)), "name: web") {
		t.Errorf("entry still in the file:\n%s", e.file(t))
	}
	if _, ok := e.c.appFor("web"); ok {
		t.Error("web still an app")
	}
	rt, _ := e.c.runtimeFor("mock")
	if liveCount(t, rt, ctx, "shop") == 0 {
		t.Error("removing the app stopped its containers")
	}
}

func TestRemoveAppRefusals(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	createDraft(t, e.c, "dr1")
	commitBranch(t, e.repo, "feat", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := e.c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "feat", Name: "web-feat"}); err != nil {
		t.Fatal(err)
	}
	before := e.file(t)
	for _, tc := range []struct{ name, confirm, want string }{
		{"web", "nope", "type the app name"},
		{"dr1", "dr1", "draft"},
		{"web-feat", "web-feat", "preview"},
		{"ghost", "ghost", "not a config app"},
	} {
		err := e.c.RemoveApp(tc.name, tc.confirm)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("remove %s: want %q, got %v", tc.name, tc.want, err)
		}
	}
	if !bytes.Equal(before, e.file(t)) || e.reloads != 0 {
		t.Error("a refused remove changed the file or reloaded")
	}
}

func TestAppEditNeedsConfigFile(t *testing.T) {
	e := newAppEditEnv(t, false)
	if _, err := e.c.AddApp(context.Background(), e.spec("api", "apps/api/docker-compose.yml")); !errors.Is(err, model.ErrNoConfigFile) {
		t.Errorf("add: %v", err)
	}
	if err := e.c.RemoveApp("web", "web"); !errors.Is(err, model.ErrNoConfigFile) {
		t.Errorf("remove: %v", err)
	}
}

// TestSetAppWritesAndReloads: autoSync and interval are spliced into web's
// entry (the keys are new, so they go after its last line) and the reload
// applies them at once.
func TestSetAppWritesAndReloads(t *testing.T) {
	e := newAppEditEnv(t, true)
	before := string(e.file(t))
	on, poll := true, "30s"
	if err := e.c.SetApp("web", model.AppSettings{AutoSync: &on, Interval: &poll}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(before, "    host: mock\n", "    host: mock\n    autoSync: true\n    interval: 30s\n", 1)
	if string(e.file(t)) != want || e.reloads != 1 {
		t.Errorf("file:\n%s\nwant:\n%s\nreloads = %d", e.file(t), want, e.reloads)
	}
	a, ok := e.c.appFor("web")
	if !ok || !a.AutoSync || a.Interval != 30*time.Second {
		t.Fatalf("web after set: %+v %v", a, ok)
	}
	zero := "0"
	if err := e.c.SetApp("web", model.AppSettings{Interval: &zero}); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.c.appFor("web"); a.Interval != 0 || !a.AutoSync {
		t.Errorf("web after interval 0: %+v", a)
	}
}

// statusOf is the app's entry in Statuses: what a client reads at once.
func statusOf(t *testing.T, c *Controller, name string) model.AppStatus {
	t.Helper()
	for _, st := range c.Statuses() {
		if st.App == name {
			return st
		}
	}
	t.Fatalf("%s is not in Statuses", name)
	return model.AppStatus{}
}

// TestStatusesShowSetAppAtOnce: a SetApp shows in Statuses before any pass
// writes the status, and a subscriber is told of it.
func TestStatusesShowSetAppAtOnce(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	changes, stop := e.c.Subscribe()
	defer stop()
	on, off := true, false
	if err := e.c.SetApp("web", model.AppSettings{AutoSync: &on}); err != nil {
		t.Fatal(err)
	}
	if !statusOf(t, e.c, "web").AutoSync {
		t.Error("autoSync set on: Statuses still shows off, before any pass")
	}
	select {
	case <-changes:
	default:
		t.Error("no change notice after SetApp")
	}
	// A pass copies autoSync into the stored status; a later set off must
	// show at once too, not the pass's copy.
	if st := e.c.Reconcile(ctx, "web", false); st == nil || !st.AutoSync {
		t.Fatalf("check after set on: %+v", st)
	}
	if err := e.c.SetApp("web", model.AppSettings{AutoSync: &off}); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, e.c, "web").AutoSync {
		t.Error("autoSync set off: Statuses still shows on, before any pass")
	}
}

func TestSetAppRefusals(t *testing.T) {
	e := newAppEditEnv(t, true)
	ctx := context.Background()
	createDraft(t, e.c, "dr1")
	commitBranch(t, e.repo, "feat", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := e.c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "feat", Name: "web-feat"}); err != nil {
		t.Fatal(err)
	}
	before := e.file(t)
	on := true
	for _, tc := range []struct {
		name, interval, want string
	}{
		{"dr1", "", "draft"},
		{"web-feat", "", "preview"},
		{"ghost", "", "not a config app"},
		{"web", "3s", "at least 5s"},
		{"web", "soon", "want a duration"},
	} {
		s := model.AppSettings{AutoSync: &on}
		if tc.interval != "" {
			s = model.AppSettings{Interval: &tc.interval}
		}
		err := e.c.SetApp(tc.name, s)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("set %s: want %q, got %v", tc.name, tc.want, err)
		}
	}
	if !bytes.Equal(before, e.file(t)) || e.reloads != 0 {
		t.Error("a refused set changed the file or reloaded")
	}
	if err := newAppEditEnv(t, false).c.SetApp("web", model.AppSettings{AutoSync: &on}); !errors.Is(err, model.ErrNoConfigFile) {
		t.Errorf("no config file: %v", err)
	}
}

// TestSetAppReloadMustApply: a reload that leaves the old settings in effect is
// an error that says so; the file keeps the edit it made.
func TestSetAppReloadMustApply(t *testing.T) {
	e := newAppEditEnv(t, true)
	e.c.cfgReload = func() {}
	on := true
	err := e.c.SetApp("web", model.AppSettings{AutoSync: &on})
	if err == nil || !strings.Contains(err.Error(), "the reload did not apply it") {
		t.Fatalf("set with a reload that does nothing: %v", err)
	}
}
