package tui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/config"
)

// The dialog works from what a controller really sends, as the API carries it:
// both services are reached, and one that a profile turned off is not.
func TestActionsFromControllerSnapshot(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	repo := t.TempDir()
	commit := func(compose string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(compose), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q", "-b", "main", "."}, {"add", "-A"},
			{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "compose"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
	}
	const both = "services:\n  web: {image: \"nginx:1.27\"}\n  db: {image: \"postgres:16\"}\n"
	commit(both)
	ctrl, err := app.New(&config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "blog", Host: "mock", Repo: "file://" + repo, Path: "compose.yaml"}},
	}, filepath.Join(t.TempDir(), "repos"))
	if err != nil {
		t.Fatal(err)
	}
	pass := func(sync bool) Model {
		t.Helper()
		if st := ctrl.Reconcile(context.Background(), "blog", sync); st == nil || st.Error != "" {
			t.Fatalf("reconcile: %+v", st)
		}
		snap, err := local.New(ctrl).Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		var got client.Snapshot
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		m := goldenModel(t, 120, 32)
		b := testBackend(m)
		b.Apps, b.Hosts = got.Apps, got.Hosts
		return actionsOn(t, mustUpdate(t, m, tickMsg(goldenNow)), "blog")
	}
	check := func(m Model, text, stop string) {
		t.Helper()
		rows, got := m.actionRows()
		var actions []string
		for _, r := range rows {
			actions = append(actions, r.action)
		}
		if !slices.Equal(actions, []string{"restart", "stop", "pause"}) || !strings.HasPrefix(got, text) {
			t.Errorf("actions %q, text %q; want restart, stop, pause and %q", actions, got, text)
		}
		if line := boxLines(t, pressKeys(t, m, "s"))[0]; line != stop {
			t.Errorf("confirm %q, want %q", line, stop)
		}
	}
	check(pass(true), "2 containers run now.", "Stops blog-db-1 and blog-web-1.")
	commit(strings.Replace(both, "\"postgres:16\"", "\"postgres:16\", profiles: [data]", 1))
	check(pass(false), "The container runs now.", "Stops blog-web-1.")
}
