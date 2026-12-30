package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraftsBlockLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "drafts:\n  dir: " + filepath.Join(dir, "work") + "\n  group: root\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Drafts.DirOrDefault() != filepath.Join(dir, "work") || cfg.Drafts.Group != "root" {
		t.Errorf("drafts = %+v", cfg.Drafts)
	}
}

func TestDraftsBlockRefusals(t *testing.T) {
	for name, body := range map[string]string{
		"relative dir":  "drafts:\n  dir: work\n",
		"unknown group": "drafts:\n  group: no-such-group-seagull\n",
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "drafts.") {
			t.Errorf("%s: want a drafts error, got %v", name, err)
		}
	}
}

func TestDataDirPrecedence(t *testing.T) {
	t.Setenv("SEAGULL_DATA_DIR", "/x/data")
	if got := DataDir(); got != "/x/data" {
		t.Errorf("SEAGULL_DATA_DIR: got %q", got)
	}
	t.Setenv("SEAGULL_DATA_DIR", "")
	t.Setenv("STATE_DIRECTORY", "/var/lib/seagull")
	if got := DataDir(); got != "/srv/seagull" {
		t.Errorf("systemd unit: got %q, want /srv/seagull", got)
	}
	if got := (Drafts{}).DirOrDefault(); got != "/srv/seagull/drafts" {
		t.Errorf("default drafts dir = %q", got)
	}
	if got := (Drafts{Dir: "/d"}).DirOrDefault(); got != "/d" {
		t.Errorf("explicit drafts dir = %q", got)
	}
}
