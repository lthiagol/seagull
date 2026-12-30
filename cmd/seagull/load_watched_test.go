package main

import (
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// An edit that lands while serve loads the config is a change to the
// watcher, not the baseline: the file is stamped before it is read.
func TestLoadWatchedStampsBeforeLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig(t, path, oneHost)
	w, cfg, err := loadWatched(path, true, func(p string) (*config.Config, error) {
		writeConfig(t, p, twoHosts) // the edit, between the stamp and the read
		return config.Load(p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hosts) != 2 {
		t.Fatalf("load read %d hosts, want the edited file's 2", len(cfg.Hosts))
	}
	if w == nil {
		t.Fatal("no watcher with watch on")
	}
	w.Poll()
	if !w.Poll() {
		t.Fatal("the edit made during load was taken as the baseline")
	}
}

// With -no-watch there is no watcher, and the config still loads.
func TestLoadWatchedWithoutWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig(t, path, oneHost)
	w, cfg, err := loadWatched(path, false, config.Load)
	if err != nil {
		t.Fatal(err)
	}
	if w != nil || cfg == nil {
		t.Fatalf("watcher %v, config %v; want no watcher and a config", w, cfg)
	}
}
