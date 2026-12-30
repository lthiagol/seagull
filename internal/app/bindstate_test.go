package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// The controller tells the bind state which apps there are: a file of an older
// version is one app's own only when no other app can have written it.
func TestOldBindStateOfSharedName(t *testing.T) {
	for _, c := range []struct {
		apps []string
		want string
	}{
		{[]string{"my app"}, "old"},
		{[]string{"my app", "my_app"}, ""},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "my_app.bindstate.json"), []byte(`{"./conf":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
		for _, name := range c.apps {
			cfg.Apps = append(cfg.Apps, config.App{Name: name, Host: "mock", Repo: "file:///none", Path: "compose.yaml"})
		}
		ctl, err := New(cfg, filepath.Join(dir, "repos"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ctl.bindState.LoadBindHashes("my app")
		if err != nil || got["./conf"] != c.want {
			t.Errorf("apps %q: %v, %v; want %q", c.apps, got, err, c.want)
		}
	}
}
