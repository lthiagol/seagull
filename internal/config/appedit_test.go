package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// editFile writes text as a config file of mode 0660 in a temp dir and returns
// its path. The mode is set explicitly: the umask would otherwise change it.
func editFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	return path
}

// wantFile checks the file holds exactly want, byte for byte.
func wantFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("file:\n%s\n--- want:\n%s", got, want)
	}
}

// wantUnchanged checks the file still holds orig, with the same mtime.
func wantUnchanged(t *testing.T, path, orig string, mtime time.Time) {
	t.Helper()
	wantFile(t, path, orig)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(mtime) {
		t.Errorf("mtime changed: %v, want %v", fi.ModTime(), mtime)
	}
}

// giteaBlock is the exact text of the gitea entry in config.example.yaml.
const giteaBlock = `  - name: gitea
    repo: https://git.example.com/stacks/gitea.git
    ref: main
    path: docker-compose.yml       # compose file inside the repo
    host: seashore
    autoSync: false                # diff-only until you trust it
    # interval: 5m                 # git interval of this app only
    secretEnv: /etc/seagull/secrets/gitea.env   # copied next to the compose file as .env (mode 600)
`

func exampleText(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAddAppExampleInsertsAfterLastEntry(t *testing.T) {
	orig := exampleText(t)
	path := editFile(t, orig)
	blog := App{Name: "blog", Repo: "https://git.example.com/stacks/blog.git", Ref: "main",
		Path: "docker-compose.yml", Host: "seashore", Interval: Duration(30 * time.Second)}
	if err := AddApp(path, blog); err != nil {
		t.Fatal(err)
	}
	added := `  - name: blog
    repo: https://git.example.com/stacks/blog.git
    ref: main
    path: docker-compose.yml
    host: seashore
    interval: 30s
`
	// The new entry sits after gitea's last line, before the blank line and
	// the "# notify:" block.
	wantFile(t, path, strings.Replace(orig, giteaBlock, giteaBlock+added, 1))
}

func TestRemoveAppExampleLeavesEmptyFlow(t *testing.T) {
	orig := exampleText(t)
	path := editFile(t, orig)
	if err := RemoveApp(path, "gitea"); err != nil {
		t.Fatal(err)
	}
	// Only the entry goes; the key stays as an empty list so the file still
	// says there are no apps.
	wantFile(t, path, strings.Replace(orig, "apps:\n"+giteaBlock, "apps: []\n", 1))
}

// messy has comments inside and above entries, a blank line between entries,
// quoted values and a comment section after the list.
const messy = `# seagull test config
apps:
  # the alpha stack
  - name: "alpha"
    repo: 'git@example.com:stacks/alpha.git'
    host: local   # where it runs
    # deeper comment stays with alpha
    path: "compose.yml"

  # the beta stack
  - name: beta
    repo: /srv/git/beta
    host: local
    autoSync: true
    interval: 1m

# trailing section
theme: mocha
`

func TestAddRemoveMessyTwoSpaceIndent(t *testing.T) {
	gamma := App{Name: "gamma", Repo: "/srv/git/gamma", Host: "local"}

	t.Run("add", func(t *testing.T) {
		path := editFile(t, messy)
		if err := AddApp(path, gamma); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, `# seagull test config
apps:
  # the alpha stack
  - name: "alpha"
    repo: 'git@example.com:stacks/alpha.git'
    host: local   # where it runs
    # deeper comment stays with alpha
    path: "compose.yml"

  # the beta stack
  - name: beta
    repo: /srv/git/beta
    host: local
    autoSync: true
    interval: 1m
  - name: gamma
    repo: /srv/git/gamma
    host: local

# trailing section
theme: mocha
`)
	})

	t.Run("remove first takes its comment above", func(t *testing.T) {
		path := editFile(t, messy)
		if err := RemoveApp(path, "alpha"); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, `# seagull test config
apps:

  # the beta stack
  - name: beta
    repo: /srv/git/beta
    host: local
    autoSync: true
    interval: 1m

# trailing section
theme: mocha
`)
	})

	t.Run("remove last keeps the section after it", func(t *testing.T) {
		path := editFile(t, messy)
		if err := RemoveApp(path, "beta"); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, `# seagull test config
apps:
  # the alpha stack
  - name: "alpha"
    repo: 'git@example.com:stacks/alpha.git'
    host: local   # where it runs
    # deeper comment stays with alpha
    path: "compose.yml"

# trailing section
theme: mocha
`)
	})
}

// A commented-out entry above a removed one stays, with every comment around
// it; a plain comment, a rule included, still goes with its entry.
func TestRemoveAppKeepsCommentedOutEntry(t *testing.T) {
	const beta = "  - name: beta\n    repo: /srv/git/beta\n    host: local\n"
	const alpha = "  - name: alpha\n    repo: /srv/git/alpha\n    host: local\n"
	for name, tc := range map[string]struct{ above, left string }{
		"commented-out entry": {
			"  # parked\n  # - name: off\n  #   repo: /srv/git/off\n  # the alpha stack\n",
			"  # parked\n  # - name: off\n  #   repo: /srv/git/off\n  # the alpha stack\n"},
		"no space after the mark": {"  #- name: off\n  #  host: local\n", "  #- name: off\n  #  host: local\n"},
		"plain comment":           {"  # ----- alpha -----\n  # the alpha stack\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			path := editFile(t, "apps:\n"+beta+tc.above+alpha+"theme: mocha\n")
			if err := RemoveApp(path, "alpha"); err != nil {
				t.Fatal(err)
			}
			wantFile(t, path, "apps:\n"+beta+tc.left+"theme: mocha\n")
		})
	}
}

func TestAddAppFourSpaceIndent(t *testing.T) {
	orig := `apps:
    - name: one
      repo: /srv/git/one
      host: local
    - name: two
      repo: /srv/git/two
      host: local
theme: mocha
`
	path := editFile(t, orig)
	three := App{Name: "three", Repo: "/srv/git/three", Ref: "v2", Host: "local", Interval: Duration(45 * time.Second)}
	if err := AddApp(path, three); err != nil {
		t.Fatal(err)
	}
	wantFile(t, path, strings.Replace(orig, "      host: local\ntheme",
		`      host: local
    - name: three
      repo: /srv/git/three
      ref: v2
      host: local
      interval: 45s
theme`, 1))
}

func TestEmptyAndNullLists(t *testing.T) {
	blog := App{Name: "blog", Repo: "/srv/git/blog", Host: "local"}
	blogText := "  - name: blog\n    repo: /srv/git/blog\n    host: local\n"

	t.Run("flow empty keeps its comment", func(t *testing.T) {
		path := editFile(t, "theme: mocha\napps: []  # none yet\n")
		if err := AddApp(path, blog); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, "theme: mocha\napps:  # none yet\n"+blogText)
	})

	t.Run("bare null", func(t *testing.T) {
		path := editFile(t, "apps:\nicons: nerd\n")
		if err := AddApp(path, blog); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, "apps:\n"+blogText+"icons: nerd\n")
	})

	t.Run("absent key appends", func(t *testing.T) {
		path := editFile(t, "theme: mocha\n")
		if err := AddApp(path, blog); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, "theme: mocha\napps:\n"+blogText)
	})

	t.Run("remove only entry leaves apps: []", func(t *testing.T) {
		path := editFile(t, "theme: mocha\napps:  # list\n"+blogText)
		if err := RemoveApp(path, "blog"); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, "theme: mocha\napps: []  # list\n")
	})
}

func TestNoTrailingNewline(t *testing.T) {
	orig := "theme: mocha\napps:\n  - name: one\n    repo: /srv/git/one\n    host: local"
	path := editFile(t, orig)
	if err := AddApp(path, App{Name: "two", Repo: "/srv/git/two", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, path, orig+"\n  - name: two\n    repo: /srv/git/two\n    host: local")
}

func TestRefusedShapesLeaveFileUnchanged(t *testing.T) {
	tests := []struct {
		name string
		text string
		do   func(path string) error
		// why, when set, must appear in the error: it pins which check refused.
		why string
	}{
		{"flow list with entries", "apps: [{name: one, repo: /srv/git/one, host: local}]\n",
			func(p string) error { return AddApp(p, App{Name: "two", Repo: "/srv/git/two", Host: "local"}) }, ""},
		{"duplicate name on add", "apps:\n  - name: one\n    repo: /srv/git/one\n    host: local\n",
			func(p string) error { return AddApp(p, App{Name: "one", Repo: "/srv/git/x", Host: "local"}) }, ""},
		{"unknown name on remove", "apps:\n  - name: one\n    repo: /srv/git/one\n    host: local\n",
			func(p string) error { return RemoveApp(p, "two") }, ""},
		{"entry that would not load", "theme: mocha\napps:\n",
			func(p string) error { return AddApp(p, App{Name: "broken", Host: "local"}) }, ""},
		{"CRLF line endings", "theme: mocha\r\napps:\r\n",
			func(p string) error { return AddApp(p, App{Name: "one", Repo: "/srv/git/one", Host: "local"}) }, ""},
		{"config that does not load", "theme: nope\napps:\n",
			func(p string) error { return AddApp(p, App{Name: "one", Repo: "/srv/git/one", Host: "local"}) }, ""},
		{"unknown key in the file", "theme: mocha\napp: []\n",
			func(p string) error { return AddApp(p, App{Name: "one", Repo: "/srv/git/one", Host: "local"}) }, ""},
		{"last app removed with a second document after it",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n  - name: b\n    repo: /r/b\n    host: local\n---\nhosts:\n  - name: z\n",
			func(p string) error { return RemoveApp(p, "b") }, "a second YAML document"},
		// The next two reach the check after the splice: the text loads, but
		// it is not the old config plus exactly the app.
		{"removed app defines an anchor used later",
			"theme: &t macchiato\napps:\n  - name: a\n    repo: /r/a\n    host: local\n    ref: &t main\nhosts:\n  - name: *t\n",
			func(p string) error { return RemoveApp(p, "a") }, "would change more than the app"},
		{"add after a keep-chomped block keeps its trailing blank lines",
			"apps:\n  - name: a\n    host: local\n    repo: |+\n      /r/a\n\n\nhosts: []\n",
			func(p string) error { return AddApp(p, App{Name: "b", Repo: "/r/b", Host: "local"}) }, "would change more than the app"},
		{"add with a second document after the list",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n---\nfoo: bar\n",
			func(p string) error { return AddApp(p, App{Name: "b", Repo: "/r/b", Host: "local"}) }, "a second YAML document"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := editFile(t, tt.text)
			old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			err := tt.do(path)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tt.why) {
				t.Errorf("error = %q, want it to contain %q", err, tt.why)
			}
			wantUnchanged(t, path, tt.text, old)
			// No temp file is left behind either.
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Errorf("dir holds %d entries, want only the config", len(entries))
			}
		})
	}
}

func TestQuotedValuesRoundTrip(t *testing.T) {
	path := editFile(t, "theme: mocha\napps:\n")
	tricky := App{
		Name:      "tricky",
		Repo:      "/srv/git/a#b",
		Ref:       "1.0",
		Path:      "compose: prod.yml",
		Host:      "local",
		AutoSync:  true,
		Interval:  Duration(90 * time.Second),
		SecretEnv: "/etc/seagull/secrets/t.env",
	}
	if err := AddApp(path, tricky); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Apps) != 1 || !reflect.DeepEqual(cfg.Apps[0], tricky) {
		t.Errorf("apps = %+v, want [%+v]", cfg.Apps, tricky)
	}
}

func TestSymlinkKeepsLinkAndMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.yaml")
	if err := os.WriteFile(target, []byte("theme: mocha\napps:\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o660); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := AddApp(link, App{Name: "one", Repo: "/srv/git/one", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link was replaced by a regular file")
	}
	wantFile(t, target, "theme: mocha\napps:\n  - name: one\n    repo: /srv/git/one\n    host: local\n")
	fi, err = os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Errorf("mode = %v, want 0660", fi.Mode().Perm())
	}
}

func TestConcurrentAddsKeepEveryApp(t *testing.T) {
	const n = 20
	path := editFile(t, "theme: mocha\napps:\n")
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = AddApp(path, App{Name: fmt.Sprintf("app%02d", i), Repo: "/srv/git/x", Host: "local"})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("add %d: %v", i, err)
		}
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range cfg.Apps {
		seen[a.Name] = true
	}
	for i := range n {
		if name := fmt.Sprintf("app%02d", i); !seen[name] {
			t.Errorf("%s is missing: %d apps in the file", name, len(cfg.Apps))
		}
	}
}

// otherGroup returns a group the test process belongs to besides its primary
// one, or skips: a non-root user can give a file only such a group.
func otherGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g != os.Getegid() {
			return g
		}
	}
	t.Skip("the test process has no supplementary group to set on a file")
	return 0
}

// fileGid returns the group id of the file at path.
func fileGid(t *testing.T, path string) int {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Sys().(*syscall.Stat_t).Gid)
}

func TestEditKeepsFileGroup(t *testing.T) {
	gid := otherGroup(t)
	orig := "theme: mocha\napps:\n"
	one := App{Name: "one", Repo: "/srv/git/one", Host: "local"}
	added := orig + "  - name: one\n    repo: /srv/git/one\n    host: local\n"

	t.Run("group survives an edit", func(t *testing.T) {
		path := editFile(t, orig)
		if err := os.Chown(path, -1, gid); err != nil {
			t.Fatal(err)
		}
		if err := AddApp(path, one); err != nil {
			t.Fatal(err)
		}
		if got := fileGid(t, path); got != gid {
			t.Errorf("gid = %d, want %d", got, gid)
		}
	})

	// A service user cannot give a root-owned file to root: the owner change
	// fails with EPERM. Here the hook fails it the same way.
	t.Run("owner refused, group kept", func(t *testing.T) {
		path := editFile(t, orig)
		if err := os.Chown(path, -1, gid); err != nil {
			t.Fatal(err)
		}
		chownTemp = func(f *os.File, uid, g int) error {
			if uid != -1 {
				return syscall.EPERM
			}
			return f.Chown(uid, g)
		}
		t.Cleanup(func() { chownTemp = (*os.File).Chown })
		if err := AddApp(path, one); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, added)
		if got := fileGid(t, path); got != gid {
			t.Errorf("gid = %d, want %d", got, gid)
		}
	})

	// The group change is refused too: the edit still lands, with the
	// process's own group.
	t.Run("owner and group refused, edit lands", func(t *testing.T) {
		path := editFile(t, orig)
		chownTemp = func(*os.File, int, int) error { return syscall.EPERM }
		t.Cleanup(func() { chownTemp = (*os.File).Chown })
		if err := AddApp(path, one); err != nil {
			t.Fatal(err)
		}
		wantFile(t, path, added)
	})
}

func TestUnwritableConfigDirSaysWhy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only dir")
	}
	dir := filepath.Join(t.TempDir(), "etc")
	if err := os.Mkdir(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	orig := "theme: mocha\napps:\n"
	if err := os.WriteFile(path, []byte(orig), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	// Registered after TempDir's cleanup, so it runs first: TempDir cannot
	// remove the tree from a read-only dir.
	t.Cleanup(func() { os.Chmod(dir, 0o770) })
	err := AddApp(path, App{Name: "one", Repo: "/srv/git/one", Host: "local"})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"cannot write next to " + path, "Upgrading to v0.6.3", "permission denied"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	wantFile(t, path, orig)
}

func TestEditStopsWhenFileChangedDuringEdit(t *testing.T) {
	path := editFile(t, "theme: mocha\napps:\n")
	other := "theme: latte\napps:\n"
	beforeRename = func() {
		if err := os.WriteFile(path, []byte(other), 0o660); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeRename = nil })
	err := AddApp(path, App{Name: "one", Repo: "/srv/git/one", Host: "local"})
	if err == nil || !strings.Contains(err.Error(), "config.yaml changed while editing; try again (file unchanged)") {
		t.Fatalf("err = %v, want the changed-while-editing refusal", err)
	}
	// The other writer's change stays, and no temp file is left behind.
	wantFile(t, path, other)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("dir holds %d entries, want only the config", len(entries))
	}
}
