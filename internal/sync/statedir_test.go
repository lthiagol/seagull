package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestStateDirBinds: a bind under the state dir is reported unless it is in
// the app's own checkout. Relative sources resolve against the compose dir.
func TestStateDirBinds(t *testing.T) {
	const state = "/var/lib/seagull"
	checkout := filepath.Join(state, "repos", "abc")
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Volumes: []string{
			"/var/lib/seagull/data/web:/data",
			"./data:/app/data:ro",
			"./prometheus.yml:/etc/prometheus/prometheus.yml:ro",
			"/srv/seagull/web:/srv",
			"named:/named",
			"/var/lib/seagull-other/x:/x",
			"../../outside:/o",
			"../other/data:/o2",
			"/var/lib/seagull/events:/e",
		}},
		"db": {Volumes: []string{
			"/var/lib/seagull/data/web:/data2",
			"/var/lib/seagull/data/db:/db",
		}},
	}}
	got := stateDirBinds(proj, checkout, checkout, state)
	// Services are visited in name order (db, then web); a path is reported once.
	want := []string{
		"bind mount under the seagull state dir: /var/lib/seagull/data/web; move it to the data-root",
		"bind mount under the seagull state dir: /var/lib/seagull/data/db; move it to the data-root",
		"bind mount under the seagull state dir: /var/lib/seagull/outside; move it to the data-root",
		"bind mount under the seagull state dir: /var/lib/seagull/repos/other/data; move it to the data-root",
		"bind mount under the seagull state dir: /var/lib/seagull/events; move it to the data-root",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("stateDirBinds:\n got %q\nwant %q", got, want)
	}
	if got := stateDirBinds(proj, checkout, checkout, ""); got != nil {
		t.Errorf("no state dir: got %q, want none", got)
	}
}

// TestStateDirBindsCheckoutRoot: the compose file may sit in a subdir of the
// checkout, so ./ binds are judged against the checkout root, not the compose dir.
func TestStateDirBindsCheckoutRoot(t *testing.T) {
	const state = "/var/lib/seagull"
	root := filepath.Join(state, "repos", "abc")
	composeDir := filepath.Join(root, "stacks", "app")
	if got := checkoutRoot(composeDir, "stacks/app/compose.yml"); got != root {
		t.Fatalf("checkoutRoot = %q, want %q", got, root)
	}
	if got := checkoutRoot(composeDir, "compose.yml"); got != composeDir {
		t.Fatalf("checkoutRoot at repo root = %q, want %q", got, composeDir)
	}
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Volumes: []string{"../../data:/a", "../../../x:/b"}},
	}}
	got := stateDirBinds(proj, composeDir, root, state)
	want := []string{"bind mount under the seagull state dir: /var/lib/seagull/repos/x; move it to the data-root"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("stateDirBinds:\n got %q\nwant %q", got, want)
	}
}

// TestStateDirBindsSymlinks: the state dir and the sources are compared with
// their symlinks resolved, as well as lexically.
func TestStateDirBindsSymlinks(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	checkout := filepath.Join(real, "repos", "ck")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	bind := func(src string) *model.ComposeProject {
		return &model.ComposeProject{Services: map[string]model.Service{"web": {Volumes: []string{src + ":/x"}}}}
	}
	cases := []struct {
		name, state string
		proj        *model.ComposeProject
		warn        bool
	}{
		{"state through a symlink, bind by real path", link, bind(filepath.Join(real, "data", "pg")), true},
		{"state by real path, bind through a symlink", real, bind(filepath.Join(link, "data")), true},
		{"state elsewhere", filepath.Join(base, "other"), bind(filepath.Join(real, "data")), false},
	}
	for _, tc := range cases {
		got := stateDirBinds(tc.proj, checkout, checkout, tc.state)
		if (len(got) == 1) != tc.warn || len(got) > 1 {
			t.Errorf("%s: got %q, want warn=%v", tc.name, got, tc.warn)
		}
	}
}
