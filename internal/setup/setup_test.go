package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
)

// fakeRunner records every command and plays its effect on the temp root
// (files) and on its own user, group and service state. fail maps a command
// line to the output of a failure, consumed once.
type fakeRunner struct {
	calls  []string
	users  map[string]bool
	groups map[string][]string
	active bool
	fail   map[string]string
	// started is when the service last started (zero: systemd gives no time).
	started time.Time
	// unit is the installed unit's path; loaded is what systemd last read there.
	unit   string
	loaded []byte
}

func newRunner() *fakeRunner {
	return &fakeRunner{users: map[string]bool{}, groups: map[string][]string{}, fail: map[string]string{}}
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	if out, ok := f.fail[line]; ok {
		delete(f.fail, line)
		return out, errors.New("exit status 1")
	}
	mode := func(s string) os.FileMode { m, _ := strconv.ParseUint(s, 8, 32); return os.FileMode(m) }
	switch name {
	case "getent":
		if f.users[args[1]] {
			return args[1] + ":x:999:999::/var/lib/seagull:/usr/sbin/nologin\n", nil
		}
		return "", errors.New("exit status 2")
	case "id":
		if !f.users[args[1]] && args[1] == "seagull" {
			return "id: no such user\n", errors.New("exit status 1")
		}
		return strings.Join(append([]string{args[1]}, f.groups[args[1]]...), " ") + "\n", nil
	case "useradd":
		f.users[args[len(args)-1]] = true
	case "usermod":
		f.groups[args[2]] = append(f.groups[args[2]], args[1])
	case "install":
		if args[0] == "-d" {
			if err := os.MkdirAll(args[7], 0o700); err != nil {
				return "", err
			}
			return "", os.Chmod(args[7], mode(args[2]))
		}
		data, err := os.ReadFile(args[2])
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(args[3]), 0o755); err != nil {
			return "", err
		}
		return "", os.WriteFile(args[3], data, mode(args[1]))
	case "chmod":
		return "", os.Chmod(args[1], mode(args[0]))
	case "mv":
		return "", os.Rename(args[1], args[2]) // mv -T old new
	case "rm":
		for _, p := range args[1:] {
			os.Remove(p)
		}
	case "systemctl":
		switch args[0] {
		case "is-active":
			if f.active {
				return "active\n", nil
			}
			return "inactive\n", errors.New("exit status 3")
		case "restart":
			f.active, f.started = true, time.Now()
		case "daemon-reload":
			f.loaded, _ = os.ReadFile(f.unit)
		case "show":
			if have, _ := os.ReadFile(f.unit); !bytes.Equal(have, f.loaded) {
				return "NeedDaemonReload=yes\n", nil
			}
			return "NeedDaemonReload=no\n", nil
		}
	case "env":
		if line != showStarted {
			return "", errors.New("exit status 127")
		}
		if f.started.IsZero() {
			return "ActiveEnterTimestamp=\n", nil
		}
		return f.started.UTC().Format("ActiveEnterTimestamp=Mon 2006-01-02 15:04:05 MST") + "\n", nil
	}
	return "", nil
}

const showStarted = "env TZ=UTC systemctl show -p ActiveEnterTimestamp seagull"

// mutating are the calls that are not read-only checks.
func (f *fakeRunner) mutating() []string {
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "getent ") && !strings.HasPrefix(c, "id ") && c != "systemctl is-active seagull" && c != "systemctl show -p NeedDaemonReload seagull" && c != showStarted {
			out = append(out, c)
		}
	}
	return out
}

type testEnv struct {
	*Env
	run *fakeRunner
	be  *fake.Backend
}

// newEnv is a fresh temp root with a fake runner and client; every owner
// name resolves to the test's own uid and gid, and Chown does nothing.
func newEnv(t *testing.T) testEnv {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(t.TempDir(), "seagull")
	if err := os.WriteFile(exe, []byte("binary v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fr := newRunner()
	fr.unit = filepath.Join(root, UnitPath)
	be := fake.New(nil, nil)
	uid, gid := os.Getuid(), os.Getgid()
	e := &Env{
		Root: root, Exe: exe, SudoUser: "alex", Hostname: "box", Runner: fr,
		UID:     func(string) (int, error) { return uid, nil },
		GID:     func(string) (int, error) { return gid, nil },
		Chown:   func(*os.File, int, int) error { return nil },
		Backend: func(string) client.Backend { return be },
	}
	return testEnv{e, fr, be}
}

// fresh is the -print of an empty root, ROOT standing for the root.
const fresh = `· binary in /usr/local/bin
    install -m 0755 EXE ROOT/usr/local/bin/seagull
· seagull user and group
    useradd --system --home /var/lib/seagull --shell /usr/sbin/nologin seagull
· seagull in group docker
    usermod -aG docker seagull
· operator in group seagull: alex must log in again
    usermod -aG seagull alex
· directories
    install -d -m 0770 -o root -g seagull ROOT/etc/seagull
    install -d -m 0700 -o seagull -g seagull ROOT/etc/seagull/secrets
    install -d -m 0755 -o root -g root ROOT/srv/seagull
    install -d -m 0750 -o seagull -g seagull ROOT/srv/seagull/drafts
· config /etc/seagull/config.yaml
    write the starter config ROOT/etc/seagull/config.yaml (host box)
    chown root:seagull ROOT/etc/seagull/config.yaml
    chmod 0660 ROOT/etc/seagull/config.yaml
· systemd unit
    install -m 0644 <embedded seagull.service> ROOT/etc/systemd/system/seagull.service
    systemctl daemon-reload
✓ state dir /var/lib/seagull: fresh: systemd creates it as seagull
· service running: then waits for ROOT/run/seagull/seagull.sock
    systemctl enable seagull
    systemctl restart seagull
· git token (optional): asked in the wizard, saved through the service
`

const allDone = `✓ binary in /usr/local/bin
✓ seagull user and group
✓ seagull in group docker
✓ operator in group seagull
✓ directories
✓ config /etc/seagull/config.yaml
✓ systemd unit
✓ state dir /var/lib/seagull: fresh: systemd creates it as seagull
✓ service running
· git token (optional): asked in the wizard, saved through the service
`

func expand(e testEnv, s string) string {
	return strings.NewReplacer("ROOT", e.Root, "EXE", e.Exe).Replace(s)
}

func TestPrintFresh(t *testing.T) {
	e := newEnv(t)
	var out bytes.Buffer
	Print(context.Background(), e.Env, &out)
	if want := expand(e, fresh); out.String() != want {
		t.Errorf("print:\n%s\nwant:\n%s", out.String(), want)
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("print ran %q", got)
	}
}

func TestRunAllThenPrintAllDone(t *testing.T) {
	e := newEnv(t)
	var out bytes.Buffer
	if err := RunAll(context.Background(), e.Env, &out); err != nil {
		t.Fatalf("run all: %v\n%s", err, out.String())
	}
	cfg, err := os.ReadFile(e.P(ConfigPath))
	if err != nil || !strings.Contains(string(cfg), "box") {
		t.Fatalf("starter config: %v\n%s", err, cfg)
	}
	e.run.calls = nil
	out.Reset()
	Print(context.Background(), e.Env, &out)
	if out.String() != allDone {
		t.Errorf("print after a full run:\n%s\nwant:\n%s", out.String(), allDone)
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("print ran %q", got)
	}
}

func check(t *testing.T, e testEnv, s Step) (State, []string, string) {
	t.Helper()
	c := s.Check(context.Background(), e.Env)
	var lines []string
	for _, x := range c.Cmds {
		lines = append(lines, x.String())
	}
	return c.State, lines, c.Note
}

func TestBinaryStep(t *testing.T) {
	e := newEnv(t)
	dst := e.P(BinPath)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	os.WriteFile(dst, []byte("binary v0"), 0o755)
	if st, cmds, _ := check(t, e, binaryStep{}); st != Pending || !slices.Equal(cmds, []string{"install -m 0755 " + e.Exe + " " + dst}) {
		t.Errorf("older binary: %v %q", st, cmds)
	}
	os.WriteFile(dst, []byte("binary v1"), 0o755)
	if st, cmds, _ := check(t, e, binaryStep{}); st != Done || cmds != nil {
		t.Errorf("same binary: %v %q", st, cmds)
	}
}

func TestUserAndGroupSteps(t *testing.T) {
	e := newEnv(t)
	e.run.users["seagull"] = true
	if st, _, _ := check(t, e, userStep{}); st != Done {
		t.Errorf("user present: %v", st)
	}
	e.run.groups["seagull"] = []string{"seagull"}
	if st, cmds, _ := check(t, e, dockerStep{}); st != Pending || !slices.Equal(cmds, []string{"usermod -aG docker seagull"}) {
		t.Errorf("not in docker: %v %q", st, cmds)
	}
	e.run.groups["seagull"] = append(e.run.groups["seagull"], "docker")
	if st, _, _ := check(t, e, dockerStep{}); st != Done {
		t.Errorf("in docker: %v", st)
	}
	e.run.groups["alex"] = []string{"wheel", "seagull"}
	if st, _, _ := check(t, e, operatorStep{}); st != Done {
		t.Errorf("operator in seagull: %v", st)
	}
	e.SudoUser = ""
	if st, cmds, note := check(t, e, operatorStep{}); st != Skipped || cmds != nil || note != "no SUDO_USER: skipped" {
		t.Errorf("no SUDO_USER: %v %q %q", st, cmds, note)
	}
}

func TestDirsStepFixesModeAndOwner(t *testing.T) {
	e := newEnv(t)
	for _, d := range dirs {
		os.MkdirAll(e.P(d.path), 0o700)
		os.Chmod(e.P(d.path), d.mode)
	}
	if st, cmds, _ := check(t, e, dirsStep{}); st != Done || cmds != nil {
		t.Fatalf("right dirs: %v %q", st, cmds)
	}
	// 0.6.3 left /etc/seagull 0750 and the drafts dir owned by someone else.
	os.Chmod(e.P("/etc/seagull"), 0o750)
	uid := os.Getuid()
	e.UID = func(name string) (int, error) {
		if name == "seagull" {
			return uid + 1, nil
		}
		return uid, nil
	}
	want := []string{
		"chmod 0770 " + e.P("/etc/seagull"),
		"chown seagull:seagull " + e.P("/etc/seagull/secrets"),
		"chown seagull:seagull " + e.P("/srv/seagull/drafts"),
	}
	if st, cmds, _ := check(t, e, dirsStep{}); st != Pending || !slices.Equal(cmds, want) {
		t.Errorf("wrong dirs: %v\n%q\nwant\n%q", st, cmds, want)
	}
}

// The drafts root may have any group and mode, as long as seagull can use it
// and others cannot write to it.
func TestDirsStepKeepsDraftsGroup(t *testing.T) {
	e := newEnv(t)
	for _, d := range dirs {
		os.MkdirAll(e.P(d.path), 0o700)
		os.Chmod(e.P(d.path), d.mode)
	}
	p := e.P("/srv/seagull/drafts")
	for mode, want := range map[os.FileMode][]string{
		0o751: nil, 0o770: nil, 0o700: nil,
		0o757: {"chmod 0750 " + p},
		0o550: {"chmod 0750 " + p},
	} {
		os.Chmod(p, mode)
		if _, cmds, _ := check(t, e, dirsStep{}); !slices.Equal(cmds, want) {
			t.Errorf("drafts root %04o: %q, want %q", mode, cmds, want)
		}
	}
	// The group is not seagull's: only the other folders are given back.
	os.Chmod(p, 0o750)
	gid := os.Getgid()
	e.GID = func(name string) (int, error) {
		if name == "seagull" {
			return gid + 1, nil
		}
		return gid, nil
	}
	want := []string{"chown root:seagull " + e.P("/etc/seagull"), "chown seagull:seagull " + e.P("/etc/seagull/secrets")}
	if _, cmds, _ := check(t, e, dirsStep{}); !slices.Equal(cmds, want) {
		t.Errorf("drafts root of another group: %q, want %q", cmds, want)
	}
}

func TestConfigStep(t *testing.T) {
	e := newEnv(t)
	p := e.P(ConfigPath)
	os.MkdirAll(filepath.Dir(p), 0o770)
	os.WriteFile(p, []byte("hosts: [\n"), 0o660)
	if st, _, note := check(t, e, configStep{}); st != Failed || !strings.Contains(note, "parse config") {
		t.Errorf("broken config: %v %q", st, note)
	}
	os.Remove(p)
	c := configStep{}.Check(context.Background(), e.Env)
	if _, err := (configStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatal(err)
	}
	if got, want := cmdLines(c)[1:], []string{"chown root:seagull " + p, "chmod 0660 " + p}; !slices.Equal(got, want) {
		t.Errorf("config plan: %q, want %q", got, want)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o660 {
		t.Errorf("written config: %v, %v, want mode 0660", fi, err)
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("config run went through commands: %q", got)
	}
	if st, cmds, _ := check(t, e, configStep{}); st != Done || cmds != nil {
		t.Errorf("written config: %v %q", st, cmds)
	}
	os.Chmod(p, 0o600)
	if st, cmds, _ := check(t, e, configStep{}); st != Pending || !slices.Equal(cmds, []string{"chmod 0660 " + p}) {
		t.Errorf("0600 config: %v %q", st, cmds)
	}
}

func TestUnitStep(t *testing.T) {
	e := newEnv(t)
	c := unitStep{}.Check(context.Background(), e.Env)
	if c.State != Pending {
		t.Fatalf("no unit: %v", c.State)
	}
	if _, err := (unitStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatal(err)
	}
	got := e.run.mutating()
	if len(got) != 2 || !strings.HasPrefix(got[0], "install -m 0644 ") || !strings.HasSuffix(got[0], " "+e.P(UnitPath)) || got[1] != "systemctl daemon-reload" {
		t.Errorf("unit run: %q", got)
	}
	if st, _, _ := check(t, e, unitStep{}); st != Done {
		t.Errorf("installed unit: %v", st)
	}
}

func TestServiceStep(t *testing.T) {
	e := newEnv(t)
	e.run.active = true
	if st, _, _ := check(t, e, serviceStep{}); st != Done {
		t.Errorf("active, nothing changed: %v", st)
	}
	e.changed = true
	st, cmds, _ := check(t, e, serviceStep{})
	if st != Pending || !slices.Equal(cmds, []string{"systemctl enable seagull", "systemctl restart seagull"}) {
		t.Errorf("active, binary changed: %v %q", st, cmds)
	}
	c := serviceStep{}.Check(context.Background(), e.Env)
	if _, err := (serviceStep{}).Run(context.Background(), e.Env, c); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if st, _, _ := check(t, e, serviceStep{}); st != Done {
		t.Errorf("after restart: %v", st)
	}
}

func TestServiceStepNotAnswering(t *testing.T) {
	e := newEnv(t)
	e.be.Err = errors.New("dial unix: no such file")
	e.Wait = 1
	c := serviceStep{}.Check(context.Background(), e.Env)
	_, err := (serviceStep{}).Run(context.Background(), e.Env, c)
	if err == nil || !strings.Contains(err.Error(), "does not answer") || !strings.Contains(err.Error(), JournalHint) {
		t.Errorf("silent socket: %v", err)
	}
}

// TestPrintCleansNotes: a step's note is printed without its escapes, on one line.
func TestPrintCleansNotes(t *testing.T) {
	e := newEnv(t)
	e.SudoUser = "al\x1b]\nex"
	var out bytes.Buffer
	Print(context.Background(), e.Env, &out)
	if want := "· operator in group seagull: al] ex must log in again\n"; !strings.Contains(out.String(), want) {
		t.Errorf("print has no %q:\n%q", want, out.String())
	}
}

// TestCmdStringWithLineBreak: a command with a line break is quoted: pasted as
// it is, it would be two commands.
func TestCmdStringWithLineBreak(t *testing.T) {
	want := `(holds control characters, do not paste) "docker compose -p a\nb down"`
	if got := cmd("docker", "compose", "-p", "a\nb", "down").String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
