package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// hostRunner plays the host of an uninstall: docker's list, the files, the
// user and group. fail names a command that fails.
type hostRunner struct {
	root    string
	calls   []string
	ps      string
	started string // joins ps once the service is stopped
	group   bool
	fail    string
}

func (h *hostRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	if h.fail != "" && strings.Contains(line, h.fail) {
		return "boom\n", errors.New("exit status 1")
	}
	switch {
	case name == "docker":
		return strings.ReplaceAll(h.ps, "ROOT", h.root), nil
	case name == "getent" && args[0] == "group" && !h.group:
		return "", errors.New("exit status 2")
	case name == "getent":
		return "", nil
	}
	h.calls = append(h.calls, strings.ReplaceAll(line, h.root, ""))
	switch name {
	case "systemctl":
		if args[0] == "disable" {
			h.ps += h.started
		}
	case "userdel":
		h.group = false
	case "mv":
		return "", os.Rename(args[1], args[2])
	case "rm":
		return "", os.RemoveAll(args[len(args)-1])
	}
	return "", nil
}

// installed is a host with seagull installed and one checkout.
func installed(t *testing.T) (*Env, *hostRunner) {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{BinPath, UnitPath, ConfigPath, StateDir + "/updates.json", StateDir + "/repos/abc/compose.yaml"} {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := &hostRunner{root: root, group: true, ps: "web\tROOT/var/lib/seagull/repos/abc\nweb\tROOT/var/lib/seagull/repos/abc\n" +
		"dr\tROOT/var/lib/seagull/repos/dr\nhand\tROOT/srv/seagull/drafts/x\ntraefik\t/gitops/traefik\nnear\tROOT/var/lib/seagull/repos-old/x\n"}
	return &Env{Root: root, Runner: h}, h
}

const (
	stop    = "systemctl disable --now seagull"
	downDr  = "env -C / docker compose -p dr down"
	downWeb = "env -C / docker compose -p web down"
)

var (
	unitGone = []string{"rm -f " + UnitPath, "systemctl daemon-reload"}
	binGone  = []string{"rm -f " + BinPath}
)

func TestUninstall(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	var purge []string
	for _, d := range []string{ConfigDir, StateDir} {
		purge = append(purge, "chown root:root "+d, "chmod 0700 "+d, "mv -T "+d+" "+d+".removed-20260102-030405")
	}
	purge = append(purge, "userdel seagull")
	for name, tc := range map[string]struct {
		u    Uninstall
		want []string
	}{
		"default": {Uninstall{}, slices.Concat([]string{stop}, unitGone, binGone)},
		"stacks":  {Uninstall{Stacks: true}, slices.Concat([]string{stop, downDr, downWeb}, unitGone, binGone)},
		"all":     {Uninstall{Stacks: true, Purge: true}, slices.Concat([]string{stop, downDr, downWeb}, unitGone, purge, binGone)},
	} {
		e, h := installed(t)
		var out bytes.Buffer
		if err := tc.u.Run(context.Background(), e, &out); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out.String())
		}
		if !slices.Equal(h.calls, tc.want) {
			t.Errorf("%s ran\n%s\nwant\n%s", name, strings.Join(h.calls, "\n"), strings.Join(tc.want, "\n"))
		}
		h.ps = "traefik\t/gitops/traefik\n"
		if again, err := (Uninstall{Stacks: true}).Plan(context.Background(), e); err != nil || len(again) != 0 {
			t.Errorf("%s: a second run plans %v, %v; want nothing", name, again, err)
		}
	}
}

// A stack deployed while the service was stopping is taken down too.
func TestUninstallLooksAgainOnceStopped(t *testing.T) {
	e, h := installed(t)
	h.started = "late\tROOT/var/lib/seagull/repos/abc\n"
	if err := (Uninstall{Stacks: true}).Run(context.Background(), e, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.calls, "env -C / docker compose -p late down") {
		t.Errorf("the late stack was left: %q", h.calls)
	}
}

// Every refusal comes before anything is changed.
func TestUninstallRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		u    Uninstall
		set  func(e *Env, h *hostRunner)
		want string
	}{
		"purge under running stacks": {Uninstall{Purge: true}, func(*Env, *hostRunner) {}, "dr, web; add -stacks"},
		"shared project": {Uninstall{Stacks: true}, func(_ *Env, h *hostRunner) { h.ps += "web\t/home/me/web\n" },
			`project web also has containers deployed from "/home/me/web"`},
		"docker fails": {Uninstall{Stacks: true}, func(_ *Env, h *hostRunner) { h.fail = "docker ps" }, "list the stacks"},
	} {
		e, h := installed(t)
		tc.set(e, h)
		err := tc.u.Run(context.Background(), e, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
		if len(h.calls) != 0 {
			t.Errorf("%s: ran %q before refusing", name, h.calls)
		}
	}
}

// Whatever fails, running it again finishes: the binary goes last.
func TestUninstallCarriesOnAfterFailure(t *testing.T) {
	all := Uninstall{Stacks: true, Purge: true}
	for _, step := range []string{"daemon-reload", "chown root:root", "mv -T", "userdel"} {
		e, h := installed(t)
		h.fail = step
		if err := all.Run(context.Background(), e, &bytes.Buffer{}); err == nil {
			t.Fatalf("%s: no error", step)
		}
		if ok, _ := present(e.P(BinPath)); !ok {
			t.Errorf("%s failed and the binary is gone", step)
		}
		h.fail, h.ps = "", ""
		if err := all.Run(context.Background(), e, &bytes.Buffer{}); err != nil {
			t.Errorf("%s: second run: %v", step, err)
		}
		for _, p := range []string{BinPath, UnitPath, ConfigDir, StateDir} {
			if ok, _ := present(e.P(p)); ok {
				t.Errorf("%s: %s is left after the second run", step, p)
			}
		}
		if kept, _ := filepath.Glob(e.P(StateDir) + ".removed-*/repos/abc/compose.yaml"); len(kept) != 1 {
			t.Errorf("%s: the checkout is lost", step)
		}
	}
}

// A stack that does not come down keeps the rest in place.
func TestUninstallStopsAtFailure(t *testing.T) {
	e, h := installed(t)
	h.fail = "-p dr down"
	if err := (Uninstall{Stacks: true, Purge: true}).Run(context.Background(), e, &bytes.Buffer{}); err == nil {
		t.Error("no error")
	}
	if !slices.Equal(h.calls, []string{stop}) {
		t.Errorf("ran %q after the failure", h.calls)
	}
}
