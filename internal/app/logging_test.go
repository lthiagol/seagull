package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/store"
)

func commitCompose(t *testing.T, repo, compose string) {
	t.Helper()
	dir := strings.TrimPrefix(repo, "file://")
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "edit")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v: %s", err, out)
	}
}

func logLines(buf *bytes.Buffer) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// TestEventLogging: one log line per appended event at the level its result
// maps to; a secret in argv never reaches the log.
func TestEventLogging(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lg", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	var buf bytes.Buffer
	c, err := New(cfg, filepath.Join(t.TempDir(), "repos"), WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "lg", false) // OutOfSync -> warn
	c.Reconcile(ctx, "lg", true)  // Synced -> info
	lines := logLines(&buf)
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %q", lines)
	}
	for i, want := range []string{"level=WARN", "level=INFO"} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], "msg=event") || !strings.Contains(lines[i], "app=lg") {
			t.Errorf("line %d = %q, want %s event", i, lines[i], want)
		}
	}

	buf.Reset()
	commitCompose(t, repo, "services:\n  web:\n    image: busybox:1.37\n    command: [\"sh\", \"-c\", \"run --password=hunter2\"]\n")
	c.Reconcile(ctx, "lg", false)
	c.Lifecycle(ctx, "lg", "bogus") // error event
	lines = logLines(&buf)
	if len(lines) != 2 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[1], "level=ERROR") {
		t.Fatalf("got %q", lines)
	}
	if strings.Contains(buf.String(), "hunter2") {
		t.Fatalf("secret leaked: %s", buf.String())
	}
}

func TestEventLevel(t *testing.T) {
	for res, want := range map[string]slog.Level{
		"ok": slog.LevelInfo, "Synced": slog.LevelInfo, "OutOfSync": slog.LevelWarn,
		"degraded": slog.LevelWarn, "Error": slog.LevelError, "failed": slog.LevelError,
	} {
		if got := eventLevel(res, ""); got != want {
			t.Errorf("%s: got %v want %v", res, got, want)
		}
	}
	if got := eventLevel("Synced", model.HealthDegraded); got != slog.LevelWarn {
		t.Errorf("Synced+Degraded: got %v", got)
	}
	if got := eventLevel("Error", model.HealthDegraded); got != slog.LevelError {
		t.Errorf("Error+Degraded: got %v", got)
	}
}

type downRuntime struct {
	runtime.Runtime
	down bool
}

func (d *downRuntime) ListContainers(ctx context.Context, p string) ([]model.Container, error) {
	if d.down {
		return nil, errors.New("cannot connect")
	}
	return d.Runtime.ListContainers(ctx, p)
}

// TestHostTransitionsLoggedOnce: unreachable/recovered are logged once per
// transition, not per poll.
func TestHostTransitionsLoggedOnce(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "h", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	var buf bytes.Buffer
	c, err := New(cfg, filepath.Join(t.TempDir(), "repos"), WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatal(err)
	}
	d := &downRuntime{Runtime: c.runtimes["mock"], down: true}
	c.runtimes["mock"] = d
	ctx := context.Background()
	c.Reconcile(ctx, "h", false)
	c.Reconcile(ctx, "h", false)
	d.down = false
	c.Reconcile(ctx, "h", false)
	c.Reconcile(ctx, "h", false)
	out := buf.String()
	if strings.Count(out, "host unreachable") != 1 || strings.Count(out, "host recovered") != 1 {
		t.Fatalf("got %s", out)
	}
}

// TestHistorySurvivesRestart: a new controller on the same state dir loads
// the configured apps' history.
func TestHistorySurvivesRestart(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "p", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	cache := filepath.Join(t.TempDir(), "repos")
	c, err := New(cfg, cache)
	if err != nil {
		t.Fatal(err)
	}
	c.Reconcile(context.Background(), "p", false)
	c.SetReconcilePaused("p", true)
	c2, err := New(cfg, cache)
	if err != nil {
		t.Fatal(err)
	}
	evs := c2.Store.Events("p", 10)
	if len(evs) != 2 || evs[0].Action != "pause-reconcile" || evs[1].Action != "check" {
		t.Fatalf("reloaded %+v", evs)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(cache), "events", "p-*.jsonl")); len(m) != 1 {
		t.Fatalf("history files %v", m)
	}
}

type errSource struct{ err error }

func (s errSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	return nil, "", s.err
}

// TestFetchLogOnlyForFetchError: local git failures (set-url, reset) are
// not logged as fetch failures.
func TestFetchLogOnlyForFetchError(t *testing.T) {
	var buf bytes.Buffer
	s := &fetchLogSource{Source: errSource{errors.New("git reset --hard FETCH_HEAD: exit 1")}, log: slog.New(slog.NewTextHandler(&buf, nil))}
	s.Load(context.Background(), model.App{Name: "a"})
	if buf.Len() != 0 {
		t.Fatalf("logged: %s", buf.String())
	}
	s.Source = errSource{&source.FetchError{Repo: "r", Err: errors.New("git fetch: boom")}}
	s.Load(context.Background(), model.App{Name: "a"})
	if !strings.Contains(buf.String(), "git fetch failed") {
		t.Fatalf("not logged: %s", buf.String())
	}
}

// TestFetchFailureNoCredentials: a credentialed repo that cannot be fetched
// is logged on Reconcile, and its token reaches neither
// the log nor the history file.
func TestFetchFailureNoCredentials(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "f", Repo: "http://ghp_TOKEN@127.0.0.1:1/x.git", Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	var buf bytes.Buffer
	cache := filepath.Join(t.TempDir(), "repos")
	c, err := New(cfg, cache, WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatal(err)
	}
	_, _, lerr := c.source.Load(context.Background(), c.apps[0])
	var fe *source.FetchError
	if !errors.As(lerr, &fe) || strings.Contains(fe.Repo, "TOKEN") || strings.Contains(lerr.Error(), "TOKEN") {
		t.Fatalf("FetchError leaked or missing: %v", lerr)
	}
	buf.Reset()
	c.Reconcile(context.Background(), "f", false)
	// Lifecycle never fetches: with no checkout it asks for a sync first.
	if st := c.Lifecycle(context.Background(), "f", "restart"); st == nil || !strings.Contains(st.Error, "sync the app first") {
		t.Fatalf("lifecycle without a checkout = %+v", st)
	}
	if n := strings.Count(buf.String(), "git fetch failed"); n != 1 {
		t.Fatalf("want 1 fetch log, got %d: %s", n, buf.String())
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(cache), "events", "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("history files %v", files)
	}
	hist, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "TOKEN") || strings.Contains(string(hist), "TOKEN") {
		t.Fatalf("token leaked:\n%s\n%s", buf.String(), hist)
	}
}

// TestStartDeletesOldHistory: the history of a name that is gone is deleted at a
// start over 30 days after the first one that found it gone, however old its last
// event is. A configured app, a draft, a preview and the events of no app keep theirs.
func TestStartDeletesOldHistory(t *testing.T) {
	c, env := newPreviewEnv(t)
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(context.Background(), previewSpec("x")); err != nil {
		t.Fatal(err)
	}
	createDraft(t, c, "sketch")
	dir := filepath.Join(env.state, "events")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	first := time.Now()
	hist := store.NewHistory(dir, nil)
	for _, name := range []string{"web", "web-x", "sketch", "", "gone"} {
		hist.Append(name, []model.Event{{Time: first.Add(-90 * day), App: name, Action: "check", Summary: "old"}})
	}
	for _, tc := range []struct {
		after time.Duration
		gone  int // events left of the name that is gone
	}{{0, 1}, {30 * day, 1}, {31 * day, 0}} {
		clock := func(c *Controller) { c.now = func() time.Time { return first.Add(tc.after) } }
		// A TUI on the daemon's state dir: it notes and deletes nothing.
		if _, err := New(&config.Config{}, filepath.Join(env.state, "repos"), clock); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "gone.json")); tc.after == 0 && !os.IsNotExist(err) {
			t.Errorf("a start that is not the daemon's wrote gone.json: %v", err)
		}
		if _, err := New(env.cfg, filepath.Join(env.state, "repos"), clock, WithHistoryPrune()); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]int{"web": 1, "web-x": 1, "sketch": 1, "": 1, "gone": tc.gone} {
			evs, err := store.NewHistory(dir, nil).Load(name)
			if err != nil || len(evs) != want {
				t.Errorf("start after %v: %q has %d events (%v), want %d", tc.after, name, len(evs), err, want)
			}
		}
	}
}
