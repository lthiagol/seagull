package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/store"
)

// inContainer sets the image's marker and SEAGULL_DIR (none when dir is ""),
// clears the variables containerEnv sets, and writes a mountinfo with a mount at mount.
func inContainer(t *testing.T, dir, mount string) (mountinfo string) {
	t.Helper()
	t.Setenv("SEAGULL_CONTAINER", "1")
	t.Setenv(envDir, dir)
	for _, v := range []string{config.EnvConfig, "SEAGULL_STATE_DIR", "SEAGULL_DATA_DIR"} {
		t.Setenv(v, "")
	}
	mountinfo = filepath.Join(t.TempDir(), "mountinfo")
	writeConfig(t, mountinfo, "1 0 0:1 / / rw - overlay overlay rw\n2 1 8:1 /x "+mount+" rw - ext4 /dev/sda1 rw\n")
	return mountinfo
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestContainerEnvUsesOneDir: SEAGULL_DIR sets every path, a variable that is
// set wins, and outside the image it means nothing.
func TestContainerEnvUsesOneDir(t *testing.T) {
	inContainer(t, "/data/gull", "/data")
	t.Setenv("SEAGULL_DATA_DIR", "/other")
	t.Setenv("HOME", "/root")
	if err := containerEnv(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(config.EnvConfig); got != "/data/gull/etc/config.yaml" {
		t.Errorf("config = %q", got)
	}
	if config.StateDir() != "/data/gull/state" || config.DataDir() != "/other" {
		t.Errorf("state %q, data %q", config.StateDir(), config.DataDir())
	}
	if got := os.Getenv("HOME"); got != "/data/gull/state" {
		t.Errorf("HOME = %q, a path the host does not have", got)
	}
	if p, m := serveSocket(); p != "/run/seagull/seagull.sock" || m != "0660" {
		t.Errorf("socket %q mode %q: the ssh container needs the shared one", p, m)
	}

	t.Setenv(envDir, "data")
	if err := containerEnv(); err == nil {
		t.Error("a relative SEAGULL_DIR must be refused")
	}

	inContainer(t, "/data/gull", "/data")
	t.Setenv("SEAGULL_CONTAINER", "")
	if err := containerEnv(); err != nil || os.Getenv(config.EnvConfig) != "" {
		t.Errorf("outside the image: err %v, config %q", err, os.Getenv(config.EnvConfig))
	}
	if _, m := serveSocket(); m != "0600" {
		t.Errorf("outside the image: socket mode %q", m)
	}
}

// TestFirstStartWritesALoadableConfig, private, and a second start leaves the
// user's edits alone.
func TestFirstStartWritesALoadableConfig(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "last-config")
	dir := t.TempDir()
	info := inContainer(t, dir, dir)
	if err := containerEnv(); err != nil {
		t.Fatal(err)
	}
	// Docker makes the source of a mount itself, open to everyone.
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if err := firstStart("", marker, info, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "etc", "config.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hosts) != 1 || cfg.Hosts[0].Name != hostName() || len(cfg.Apps) != 0 {
		t.Errorf("hosts %v, apps %v", cfg.Hosts, cfg.Apps)
	}
	for _, d := range []string{"etc", "etc/secrets", "state", "state/.ssh"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want 0700", d, fi, err)
		}
	}
	if !strings.Contains(logs.String(), path) {
		t.Errorf("the log must name the new file: %s", logs.String())
	}

	mine := "hosts:\n  - name: mine\napps: []\n"
	writeConfig(t, path, mine)
	if err := firstStart("", marker, info, discard()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != mine {
		t.Errorf("an existing config was changed:\n%s", got)
	}
}

// TestFirstStartWithTheOldCompose: -config and the state variable, no SEAGULL_DIR.
func TestFirstStartWithTheOldCompose(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "last-config")
	dir := t.TempDir()
	info := inContainer(t, "", dir)
	t.Setenv("SEAGULL_STATE_DIR", filepath.Join(dir, "state"))
	path := filepath.Join(dir, "etc", "config.yaml")
	if err := firstStart(path, marker, info, discard()); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err != nil {
		t.Error(err)
	}
}

// TestFirstStartWritesNothing: off a mount the config would be lost with the
// container, and outside the image a missing config stays an error.
func TestFirstStartWritesNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "last-config")
	dir := t.TempDir()
	path := filepath.Join(dir, "etc", "config.yaml")
	info := inContainer(t, dir, "/elsewhere")
	if err := firstStart(path, marker, info, discard()); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Errorf("err = %v, want a refusal", err)
	}
	t.Setenv("SEAGULL_CONTAINER", "")
	if err := firstStart(path, marker, info, discard()); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); err == nil {
		t.Error("a folder was created")
	}
}

// TestLinkHome: logins and keys land in the state dir, also on a restart, and
// a real folder in the way is kept and reported.
func TestLinkHome(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	inContainer(t, dir, dir)
	if err := containerEnv(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		linkHome(home, logger)
	}
	writeConfig(t, filepath.Join(home, ".docker", "config.json"), "{}")
	if _, err := os.Stat(filepath.Join(dir, "state", ".docker", "config.json")); err != nil {
		t.Error(err)
	}
	if logs.Len() != 0 {
		t.Errorf("unexpected: %s", logs.String())
	}

	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome(other, logger)
	if !strings.Contains(logs.String(), "not kept") {
		t.Errorf("log %q", logs.String())
	}

	t.Setenv(envDir, "")
	old := t.TempDir()
	linkHome(old, logger)
	if e, _ := os.ReadDir(old); len(e) != 0 {
		t.Errorf("without SEAGULL_DIR the home is left alone, got %v", e)
	}
}

// TestFirstStartWaitsForTheDisk: docker makes an empty folder for a disk that is
// not mounted yet, which must not pass for a new install.
func TestFirstStartWaitsForTheDisk(t *testing.T) {
	dir := t.TempDir()
	info, marker := inContainer(t, dir, dir), filepath.Join(t.TempDir(), "last-config")
	path := filepath.Join(dir, "etc", "config.yaml")
	markConfig(path, marker, discard())
	if err := firstStart(path, marker, info, discard()); err == nil || !strings.Contains(err.Error(), "disk mounted") {
		t.Errorf("err = %v, want a refusal", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a config was written")
	}
	// Another folder is a new install.
	if err := firstStart(filepath.Join(dir, "new", "config.yaml"), marker, info, discard()); err != nil {
		t.Error(err)
	}
}

// TestServeFirstStart runs the binary as the image does: only SEAGULL_DIR, no
// files. Once its config is gone, the next start refuses.
func TestServeFirstStart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root it would link /root/.ssh")
	}
	dir := t.TempDir()
	env := append(os.Environ(), "SEAGULL_CONTAINER=0", "SEAGULL_DIR="+dir, "SEAGULL_CONFIG=", "SEAGULL_STATE_DIR=", "SEAGULL_DATA_DIR=")
	bin := binary(t) // before the time limits below: with an empty cache the build takes longer
	serve := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append([]string{"serve"}, args...)...)
		cmd.Env = env
		logs := &stopOnStart{cancel: cancel}
		cmd.Stderr = logs
		_ = cmd.Run()
		return logs.buf.String()
	}
	if help := serve("-h"); !strings.Contains(help, `(default "/run/seagull/seagull.sock")`) || !strings.Contains(help, `(default "0660")`) {
		t.Errorf("serve does not default to the shared socket:\n%s", help)
	}
	sock := filepath.Join(dir, "run", "s.sock")
	path := filepath.Join(dir, "etc", "config.yaml")
	events := filepath.Join(dir, "state", "events")
	store.NewHistory(events, nil).Append("gone", []model.Event{{Time: time.Now(), App: "gone", Action: "check"}})
	logs := serve("-socket", sock)
	// Only the daemon counts the days of the histories that are gone.
	if _, err := os.Stat(filepath.Join(events, "gone.json")); err != nil {
		t.Error(err)
	}
	for _, want := range []string{"first start", "msg=started", "folder=/root/.ssh"} {
		if !strings.Contains(logs, want) {
			t.Errorf("no %q in:\n%s", want, logs)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if logs := serve("-socket", sock); !strings.Contains(logs, "is its disk mounted?") {
		t.Errorf("want a refusal, got:\n%s", logs)
	}
}
