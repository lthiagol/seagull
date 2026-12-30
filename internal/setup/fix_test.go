package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// seagullIsOther makes "seagull" resolve to another uid than the test's.
func seagullIsOther(e testEnv) {
	uid := os.Getuid()
	e.UID = func(name string) (int, error) {
		if name == "seagull" {
			return uid + 1, nil
		}
		return uid, nil
	}
}

func TestStateDirPlansREADMECommands(t *testing.T) {
	e := newEnv(t)
	top := e.P(StateDir)
	for _, d := range []string{"repos", "events", "other"} {
		os.MkdirAll(filepath.Join(top, d), 0o755)
	}
	os.WriteFile(filepath.Join(top, "seagull.sock"), nil, 0o600)
	if st, _, _ := check(t, e, stateDirStep{}); st != Done {
		t.Errorf("owned by seagull: %v", st)
	}
	seagullIsOther(e)
	want := []string{
		"chown seagull:seagull " + top,
		"chown -R seagull:seagull " + top + "/repos",
		"chown -R seagull:seagull " + top + "/events",
		"rm -f " + top + "/seagull.sock",
	}
	c := stateDirStep{}.Check(context.Background(), e.Env)
	if got := cmdLines(c); c.State != Pending || !slices.Equal(got, want) {
		t.Fatalf("root-owned state dir: %v\n%q\nwant\n%q", c.State, got, want)
	}
	if _, err := (stateDirStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatal(err)
	}
	e.run.active = true
	if st, cmds, _ := check(t, e, serviceStep{}); st != Pending || !slices.Equal(cmds, []string{"systemctl enable seagull", "systemctl restart seagull"}) {
		t.Errorf("service after the state dir changed: %v %q", st, cmds)
	}
}

func cmdLines(c Check) []string {
	var out []string
	for _, x := range c.Cmds {
		out = append(out, x.String())
	}
	return out
}

// deadlineRunner records each call's time left.
type deadlineRunner struct{ left []time.Duration }

func (d *deadlineRunner) Run(ctx context.Context, _ string, _ ...string) (string, error) {
	dl, ok := ctx.Deadline()
	if !ok {
		d.left = append(d.left, -1)
	} else {
		d.left = append(d.left, time.Until(dl))
	}
	return "", nil
}

func TestCheckHasShortTimeout(t *testing.T) {
	e := newEnv(t)
	dr := &deadlineRunner{}
	e.Runner = dr
	CheckStep(context.Background(), e.Env, userStep{})
	if len(dr.left) != 1 || dr.left[0] <= 0 || dr.left[0] > CheckTimeout {
		t.Errorf("check deadline: %v", dr.left)
	}
}

func TestConfigRenamesOldName(t *testing.T) {
	e := newEnv(t)
	p, old := e.P(ConfigPath), e.P(OldConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	if err := config.WriteStarter(old, config.Starter{HostName: "oldbox", NoExampleApp: true}, false); err != nil {
		t.Fatal(err)
	}
	want := []string{"mv -T " + old + " " + p, "chown root:seagull " + p, "chmod 0660 " + p}
	c := configStep{}.Check(context.Background(), e.Env)
	if got := cmdLines(c); c.State != Pending || !slices.Equal(got, want) {
		t.Fatalf("old name: %v %q", c.State, got)
	}
	if _, err := (configStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if _, oerr := os.Stat(old); err != nil || !strings.Contains(string(raw), "oldbox") || oerr == nil {
		t.Errorf("after mv: %v %v\n%s", err, oerr, raw)
	}
	os.WriteFile(old, raw, 0o660)
	if st, cmds, note := check(t, e, configStep{}); st != Failed || cmds != nil || note != "both seagull.yaml and config.yaml exist: keep one" {
		t.Errorf("both names: %v %q %q", st, cmds, note)
	}
}

func TestConfigOwnedBySeagullIsDone(t *testing.T) {
	e := newEnv(t)
	p := e.P(ConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	writeStarter(p, "box")
	os.Chmod(p, 0o660)
	uid := os.Getuid()
	// The file is the test's: call that uid seagull, root another one.
	e.UID = func(name string) (int, error) {
		if name == "root" {
			return uid + 1, nil
		}
		return uid, nil
	}
	if st, cmds, _ := check(t, e, configStep{}); st != Done || cmds != nil {
		t.Errorf("seagull:seagull 0660: %v %q", st, cmds)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), "\napps: []") {
		t.Errorf("starter:\n%s", raw)
	}
}

func TestSymlinksRefused(t *testing.T) {
	for _, c := range []struct {
		path string
		step Step
	}{
		{"/etc/seagull/secrets", dirsStep{}},
		{ConfigPath, configStep{}},
		{UnitPath, unitStep{}},
		{StateDir, stateDirStep{}},
	} {
		e := newEnv(t)
		for _, d := range dirs {
			os.MkdirAll(e.P(d.path), d.mode)
		}
		p := e.P(c.path)
		os.RemoveAll(p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.Symlink(t.TempDir(), p); err != nil {
			t.Fatal(err)
		}
		if st, cmds, note := check(t, e, c.step); st != Failed || cmds != nil || note != p+" is a symlink: refusing (remove it or fix it by hand)" {
			t.Errorf("%s: %v %q %q", c.path, st, cmds, note)
		}
	}
}

// A path in /etc/seagull that becomes a link after the check is refused at the
// run, and the file or folder it points to stays as it was.
func TestLinkSwappedInAfterCheckRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		path   string
		step   Step
		before func(t *testing.T, p string) // what the check sees
		cmd    string                       // the planned command that must refuse
	}{
		"config": {ConfigPath, configStep{}, func(t *testing.T, p string) {
			if err := writeStarter(p, "box"); err != nil {
				t.Fatal(err)
			}
		}, "chmod 0660 "},
		"secrets": {"/etc/seagull/secrets", dirsStep{}, func(t *testing.T, p string) {
			if err := os.Mkdir(p, 0o750); err != nil {
				t.Fatal(err)
			}
		}, "chmod 0700 "},
		"missing secrets": {"/etc/seagull/secrets", dirsStep{}, func(*testing.T, string) {}, "install -d -m 0700 -o seagull -g seagull "},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			for _, d := range dirs {
				if d.path != "/etc/seagull/secrets" {
					os.MkdirAll(e.P(d.path), 0o700)
					os.Chmod(e.P(d.path), d.mode)
				}
			}
			p := e.P(tc.path)
			tc.before(t, p)
			c := tc.step.Check(context.Background(), e.Env)
			if got := cmdLines(c); !slices.Equal(got, []string{tc.cmd + p}) {
				t.Fatalf("plan: %q", got)
			}
			// A config that loads, so that only the link can stop the run.
			victim := filepath.Join(t.TempDir(), "victim")
			if tc.step == Step(configStep{}) {
				if err := writeStarter(victim, "box"); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(victim, 0o755); err != nil {
				t.Fatal(err)
			}
			was, _ := os.Stat(victim)
			os.RemoveAll(p)
			if err := os.Symlink(victim, p); err != nil {
				t.Fatal(err)
			}
			if _, err := tc.step.Run(context.Background(), e.Env, c); err == nil {
				t.Error("the run accepted the link")
			}
			if fi, err := os.Stat(victim); err != nil || fi.Mode() != was.Mode() {
				t.Errorf("victim: %v, %v, want mode %v", fi, err, was.Mode())
			}
			if got := e.run.mutating(); len(got) != 0 {
				t.Errorf("ran %q", got)
			}
		})
	}
}

// chown gives the opened file its owner, looked up by name at the run, and
// refuses a link.
func TestChownCmd(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	os.WriteFile(file, nil, 0o600)
	os.Symlink(file, link)
	ids := map[string]int{"root": 11, "seagull": 22}
	e.UID = func(n string) (int, error) { return ids[n], nil }
	e.GID = e.UID
	var got []string
	e.Chown = func(f *os.File, uid, gid int) error {
		got = append(got, fmt.Sprintf("%s %d:%d", f.Name(), uid, gid))
		return nil
	}
	if _, err := runCmds(context.Background(), e.Env, []Cmd{chownCmd("root", "seagull", file)}); err != nil {
		t.Errorf("chown of a file: %v", err)
	}
	_, err := runCmds(context.Background(), e.Env, []Cmd{chownCmd("root", "seagull", link)})
	want := "chown root:seagull " + link + ": " + link + " is a symlink: refusing (remove it or fix it by hand)"
	if err == nil || err.Error() != want {
		t.Errorf("chown of a link: %v, want %q", err, want)
	}
	if want := []string{file + " 11:22"}; !slices.Equal(got, want) {
		t.Errorf("chowned %q, want %q", got, want)
	}
}

// A run cut while it makes the drafts root is repaired by the next one: the
// folder is seagull's only once its mode is right.
func TestDraftsRootCutHalfwayIsRepaired(t *testing.T) {
	e := newEnv(t)
	for _, d := range dirs[:3] {
		os.MkdirAll(e.P(d.path), 0o700)
		os.Chmod(e.P(d.path), d.mode)
	}
	p := e.P("/srv/seagull/drafts")
	chmod, chown := "chmod 0750 "+p, "chown seagull:seagull "+p
	draftsPlan := func() (own []string) {
		_, cmds, _ := check(t, e, dirsStep{})
		for _, c := range cmds {
			if strings.HasSuffix(c, " "+p) {
				own = append(own, c)
			}
		}
		return own
	}
	c := dirsStep{}.Check(context.Background(), e.Env)
	if len(c.Cmds) != 1 {
		t.Fatalf("plan: %q", cmdLines(c))
	}

	// Cut at the chown: the mode is set, the owner is not.
	cut := errors.New("cut")
	e.Chown = func(f *os.File, _, _ int) error {
		if fi, err := f.Stat(); err != nil || fi.Mode().Perm() != 0o750 {
			t.Errorf("at the chown: %v, %v, want mode 0750", fi, err)
		}
		return cut
	}
	if _, err := (dirsStep{}).Run(context.Background(), e.Env, c); !errors.Is(err, cut) {
		t.Fatalf("cut run: %v", err)
	}
	seagullIsOther(e) // the folder is still root's, not seagull's
	if got := draftsPlan(); !slices.Equal(got, []string{chown}) {
		t.Errorf("after a cut before the chown: %q, want %q", got, chown)
	}
	// Cut before the chmod.
	os.Chmod(p, 0o700)
	if got := draftsPlan(); !slices.Equal(got, []string{chmod, chown}) {
		t.Errorf("after a cut before the chmod: %q, want %q", got, []string{chmod, chown})
	}
	// The repair, then the check once the owner is seagull.
	c = Check{Cmds: []Cmd{chmodCmd(0o750, p), chownCmd("seagull", "seagull", p)}}
	e.Chown = func(*os.File, int, int) error { return nil }
	if _, err := (dirsStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	e.UID = func(string) (int, error) { return uid, nil }
	if st, cmds, _ := check(t, e, dirsStep{}); st != Done || cmds != nil {
		t.Errorf("after the repair: %v %q", st, cmds)
	}
}

// getentRunner answers getent from entries ("passwd seagull" -> its output).
type getentRunner struct {
	*fakeRunner
	entries map[string]string
}

func (g getentRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	if name != "getent" {
		return g.fakeRunner.Run(ctx, name, args...)
	}
	if out, ok := g.entries[strings.Join(args, " ")]; ok {
		return out, nil
	}
	return "", errors.New("exit status 2")
}

// A user or group that is not in /etc/passwd or /etc/group is asked of getent,
// for the check and the run; one that getent does not know either is an error.
func TestOwnersFromGetent(t *testing.T) {
	e := newEnv(t)
	uid, gid := os.Getuid(), os.Getgid()
	unknown := errors.New("unknown name")
	e.UID = func(string) (int, error) { return 0, unknown }
	e.GID = e.UID
	g := getentRunner{e.run, map[string]string{
		"passwd seagull": fmt.Sprintf("seagull:*:%d:7:Seagull:/var/lib/seagull:/usr/sbin/nologin\n", uid),
		"group seagull":  fmt.Sprintf("seagull:*:%d:alex\n", gid),
	}}
	e.Runner = g
	p := e.P(ConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	if err := writeStarter(p, "box"); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, 0o660)
	if st, cmds, _ := check(t, e, configStep{}); st != Done || cmds != nil {
		t.Errorf("config of a getent user: %v %q", st, cmds)
	}
	var got string
	e.Chown = func(_ *os.File, u, g int) error { got = fmt.Sprintf("%d:%d", u, g); return nil }
	if _, err := runCmds(context.Background(), e.Env, []Cmd{chownCmd("seagull", "seagull", p)}); err != nil || got != fmt.Sprintf("%d:%d", uid, gid) {
		t.Errorf("chown gave %q, %v, want %d:%d", got, err, uid, gid)
	}
	for _, missing := range []string{"passwd seagull", "group seagull"} {
		was := g.entries[missing]
		delete(g.entries, missing)
		if _, err := runCmds(context.Background(), e.Env, []Cmd{chownCmd("seagull", "seagull", p)}); !errors.Is(err, unknown) {
			t.Errorf("no %s: %v, want %v", missing, err, unknown)
		}
		g.entries[missing] = was
	}
}

// A folder that someone made after the check is refused and left as it is.
func TestFolderMadeAfterCheckRefused(t *testing.T) {
	e := newEnv(t)
	c := dirsStep{}.Check(context.Background(), e.Env)
	p := e.P("/etc/seagull/secrets")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.Mkdir(p, 0o755)
	os.Chmod(p, 0o755)
	if _, err := runCmds(context.Background(), e.Env, c.Cmds[1:2]); !errors.Is(err, os.ErrExist) {
		t.Errorf("run: %v, want a file exists error", err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("folder: %v, %v, want mode 0755 kept", fi, err)
	}
}

// A pipe in place of the config does not hang the run.
func TestPipeDoesNotHang(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- chmodCmd(0o660, p).do(context.Background(), nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("chmod of a pipe: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chmod of a pipe hangs")
	}
}

// A fresh run gives each folder and the config their owners, in order.
func TestRunAllFreshOwners(t *testing.T) {
	e := newEnv(t)
	ids := map[string]int{"root": 11, "seagull": 22}
	e.UID = func(n string) (int, error) { return ids[n], nil }
	e.GID = e.UID
	var got []string
	e.Chown = func(f *os.File, uid, gid int) error {
		got = append(got, fmt.Sprintf("%s %d:%d", strings.TrimPrefix(f.Name(), e.Root), uid, gid))
		return nil
	}
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"/etc/seagull 11:22", "/etc/seagull/secrets 22:22", "/srv/seagull 11:11", "/srv/seagull/drafts 22:22", ConfigPath + " 11:22"}
	if !slices.Equal(got, want) {
		t.Errorf("chowned %q, want %q", got, want)
	}
}

func TestRunAllFresh(t *testing.T) {
	e := newEnv(t)
	var out bytes.Buffer
	if err := RunAll(context.Background(), e.Env, &out); err != nil {
		t.Fatal(err)
	}
	want := `✓ binary in /usr/local/bin
✓ seagull user and group
✓ seagull in group docker
✓ operator in group seagull
✓ directories
✓ config /etc/seagull/config.yaml
✓ systemd unit
✓ state dir /var/lib/seagull
✓ service running
- git token (optional): skipped
`
	if out.String() != want {
		t.Errorf("-yes:\n%s", out.String())
	}
	got := e.run.mutating()
	wantCmds := []string{"install -m 0755", "useradd", "usermod -aG docker", "usermod -aG seagull", "install -m 0644", "systemctl daemon-reload", "systemctl enable", "systemctl restart"}
	if len(got) != len(wantCmds) {
		t.Fatalf("runs: %q", got)
	}
	for i, w := range wantCmds {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("run %d: %q, want %s…", i, got[i], w)
		}
	}
	for _, d := range dirs {
		if fi, err := os.Stat(e.P(d.path)); err != nil || !fi.IsDir() || fi.Mode().Perm() != d.mode {
			t.Errorf("%s: %v, %v, want a folder of mode %04o", d.path, fi, err, d.mode)
		}
	}
	if fi, err := os.Stat(e.P(ConfigPath)); err != nil || fi.Mode().Perm() != 0o660 {
		t.Errorf("config: %v, %v, want mode 0660", fi, err)
	}
	if len(e.be.CredCalls) != 0 {
		t.Errorf("token step ran: %q", e.be.CredCalls)
	}
}

func TestRunAllStopsAtFailure(t *testing.T) {
	e := newEnv(t)
	e.run.fail["useradd --system --home /var/lib/seagull --shell /usr/sbin/nologin seagull"] = "useradd: boom\n"
	var out bytes.Buffer
	err := RunAll(context.Background(), e.Env, &out)
	if err == nil || out.String() != "✓ binary in /usr/local/bin\n✗ seagull user and group\n    useradd: boom\n" {
		t.Errorf("err %v\n%s", err, out.String())
	}
	if got := e.run.mutating(); len(got) != 2 {
		t.Errorf("ran past the failure: %q", got)
	}
}

func TestUnknownWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	e := newEnv(t)
	dst := e.P(BinPath)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	os.WriteFile(dst, []byte("x"), 0)
	if st, _, _ := check(t, e, binaryStep{}); st != Unknown {
		t.Errorf("unreadable binary: %v", st)
	}
	p := e.P(ConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	tf := filepath.Join(t.TempDir(), "git.token")
	os.WriteFile(tf, []byte("t"), 0)
	os.WriteFile(p, []byte("hosts:\n  - name: box\n    runtime: mem\napps: []\ngit:\n  credentials:\n    - host: git.example\n      username: me\n      token_file: "+tf+"\n"), 0o660)
	if st, _, note := check(t, e, configStep{}); st != Unknown || note != "unknown (needs root)" {
		t.Errorf("unreadable token file: %v %q", st, note)
	}
}

func TestPrintSavedCredentials(t *testing.T) {
	e := newEnv(t)
	e.be.Creds = []model.Credential{{Host: "a.example", Username: "x"}, {Host: "b.example", Username: "y"}}
	var out bytes.Buffer
	Print(context.Background(), e.Env, &out)
	if !strings.HasSuffix(out.String(), "\n✓ git token: a.example (user x)\n✓ git token: b.example (user y)\n") {
		t.Errorf("print:\n%s", out.String())
	}
}

func TestServiceSocketDeniedIsUnknown(t *testing.T) {
	e := newEnv(t)
	e.run.active = true
	e.be.Err = &os.PathError{Op: "dial", Path: e.P(SocketPath), Err: os.ErrPermission}
	if st, cmds, note := check(t, e, serviceStep{}); st != Unknown || cmds != nil || note != "unknown (needs root)" {
		t.Errorf("denied socket: %v %q %q", st, cmds, note)
	}
}

func TestConfigRunRejectsBadResult(t *testing.T) {
	e := newEnv(t)
	p := e.P(ConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	os.WriteFile(p, []byte("hosts: [\n"), 0o600)
	// chmod alone leaves the file unloadable: Run must say so.
	if _, err := (configStep{}).Run(context.Background(), e.Env, Check{Cmds: []Cmd{cmd("chmod", "0660", p)}}); err == nil {
		t.Error("Run of an unloadable config: no error")
	}
}

func TestPrintPendingStateDirPlansRestart(t *testing.T) {
	e := newEnv(t)
	var out bytes.Buffer
	if err := RunAll(context.Background(), e.Env, &out); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(e.P(StateDir), 0o755)
	seagullIsOther(e)
	out.Reset()
	Print(context.Background(), e.Env, &out)
	if !strings.Contains(out.String(), "· service running: then waits for "+e.P(SocketPath)+"\n    systemctl enable seagull\n    systemctl restart seagull\n") {
		t.Errorf("print:\n%s", out.String())
	}
}

func TestOldConfigSymlinkRefused(t *testing.T) {
	e := newEnv(t)
	old := e.P(OldConfigPath)
	os.MkdirAll(filepath.Dir(old), 0o770)
	if err := os.Symlink(t.TempDir(), old); err != nil {
		t.Fatal(err)
	}
	if st, cmds, note := check(t, e, configStep{}); st != Failed || cmds != nil || note != old+" is a symlink: refusing (remove it or fix it by hand)" {
		t.Errorf("seagull.yaml symlink: %v %q %q", st, cmds, note)
	}
}

func TestDefaultEnvHostnameFallback(t *testing.T) {
	defer func(f func() (string, error)) { hostname = f }(hostname)
	for _, f := range []func() (string, error){
		func() (string, error) { return "", errors.New("no name") },
		func() (string, error) { return "", nil },
	} {
		hostname = f
		if h := DefaultEnv(nil).Hostname; h != "local" {
			t.Errorf("fallback: %q", h)
		}
	}
	hostname = func() (string, error) { return "box9", nil }
	if h := DefaultEnv(nil).Hostname; h != "box9" {
		t.Errorf("hostname: %q", h)
	}
}
