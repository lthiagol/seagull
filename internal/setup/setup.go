// Package setup is `sudo seagull setup`: the install and upgrade steps of a
// systemd host (binary, user, groups, directories, config, unit, service, a
// git token), each checked first so a second run changes nothing. Every
// command goes through a Runner and every path is under Env.Root, so tests
// run the steps against a temp root and a fake runner.
package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lthiagol/seagull/deploy"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/plaintext"
)

// Installed paths, relative to Env.Root.
const (
	BinPath    = "/usr/local/bin/seagull"
	ConfigDir  = "/etc/seagull"
	ConfigPath = "/etc/seagull/config.yaml"
	// OldConfigPath is the name before 0.6: renamed, never replaced.
	OldConfigPath = "/etc/seagull/seagull.yaml"
	StateDir      = "/var/lib/seagull"
	UnitPath      = "/etc/systemd/system/seagull.service"
	SocketPath    = "/run/seagull/seagull.sock"
	// JournalHint is shown when the service does not answer.
	JournalHint = "journalctl -u seagull -n 50"
)

// Runner runs one command and returns its combined output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ExecRunner runs commands for real, each with a 2 minute timeout (checks
// get a shorter one from CheckStep).
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	// A grandchild holding the output pipe must not outlive the timeout.
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	return string(out), err
}

// CheckTimeout bounds a step's read-only check (a hung NSS lookup or
// systemctl must not hold the wizard).
const CheckTimeout = 10 * time.Second

// CheckStep is s.Check under CheckTimeout.
func CheckStep(ctx context.Context, e *Env, s Step) Check {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	return s.Check(ctx, e)
}

// Env is what the steps run against.
type Env struct {
	Root     string // prefix of every path ("/" for real)
	Exe      string // the running binary, copied to BinPath
	SudoUser string // the operator added to group seagull ("" skips)
	Hostname string // the starter config's host name
	Runner   Runner
	// UID and GID resolve owner names; uid and gid ask getent for one they do
	// not know.
	UID, GID func(name string) (int, error)
	// Chown gives an opened file its owner and group.
	Chown func(f *os.File, uid, gid int) error
	// Backend dials the service's socket (the snapshot wait, the token step).
	Backend func(socket string) client.Backend
	// Wait bounds the wait for the socket after a restart (default 10s).
	Wait time.Duration

	// changed is set when a step that the service must reload for ran (or,
	// in a print, is pending): binary, directories, unit.
	changed bool
	// restarted is set once the service step's restart ran: a retry then
	// only probes the socket again.
	restarted bool
	// stateBlocked is set while the state dir needs a manual move: the
	// service must not start over it.
	stateBlocked bool
}

// markChanged notes a change the service must reload for; a restart that
// ran before it no longer counts.
func (e *Env) markChanged() { e.changed, e.restarted = true, false }

// hostname is os.Hostname (a var so tests can make it fail).
var hostname = os.Hostname

// DefaultEnv is the real host: root "/", exec, os/user lookups.
func DefaultEnv(backend func(string) client.Backend) *Env {
	exe, _ := os.Executable()
	host, err := hostname()
	if err != nil || host == "" {
		host = "local"
	}
	return &Env{
		Root: "/", Exe: exe, SudoUser: os.Getenv("SUDO_USER"), Hostname: host,
		Runner: ExecRunner{}, UID: lookupUID, GID: lookupGID, Chown: (*os.File).Chown, Backend: backend,
	}
}

func lookupUID(name string) (int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

func lookupGID(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

// uid is the id of user name. The static binary reads /etc/passwd only, so
// getent is asked for a user from LDAP or another NSS source.
func (e *Env) uid(ctx context.Context, name string) (int, error) {
	id, err := e.UID(name)
	if err != nil {
		return e.getentID(ctx, "passwd", name, err)
	}
	return id, nil
}

// gid is uid for a group.
func (e *Env) gid(ctx context.Context, name string) (int, error) {
	id, err := e.GID(name)
	if err != nil {
		return e.getentID(ctx, "group", name, err)
	}
	return id, nil
}

// getentID is the id in name's entry of db (passwd or group: the third field
// of both), or unknown when there is none.
func (e *Env) getentID(ctx context.Context, db, name string, unknown error) (int, error) {
	out, err := e.run(ctx, cmd("getent", db, name))
	if err != nil {
		return 0, unknown
	}
	for _, ln := range strings.Split(out, "\n") {
		if f := strings.Split(ln, ":"); len(f) > 2 && f[0] == name {
			return strconv.Atoi(f[2])
		}
	}
	return 0, unknown
}

// P is path p under the root.
func (e *Env) P(p string) string { return filepath.Join(e.Root, p) }

func (e *Env) run(ctx context.Context, c Cmd) (string, error) {
	return e.Runner.Run(ctx, c.Name, c.Args...)
}

// State is a step's check result.
type State int

const (
	Pending State = iota
	Done
	Skipped
	Unknown // the check needs root
	Failed
)

// Mark is the state's one-character marker.
func (s State) Mark() string {
	switch s {
	case Done:
		return "✓"
	case Skipped:
		return "-"
	case Unknown:
		return "?"
	case Failed:
		return "✗"
	}
	return "·"
}

// Cmd is one command a step runs. Show, when set, is printed instead of the
// command line (a temp file path is not worth showing).
type Cmd struct {
	Name string
	Args []string
	Show string
	// do, when set, runs in place of the command, which then only shows what
	// it does.
	do func(ctx context.Context, e *Env) error
}

func cmd(name string, args ...string) Cmd { return Cmd{Name: name, Args: args} }

// String is the command as a person may paste it. One that holds control
// characters (from a container's label, say) is not printed as a command:
// without them it would be another one. It is quoted, and says so.
func (c Cmd) String() string {
	s := c.Show
	if s == "" {
		s = strings.Join(append([]string{c.Name}, c.Args...), " ")
	}
	if !plaintext.Clean(s) || strings.Contains(s, "\n") {
		return "(holds control characters, do not paste) " + strconv.Quote(s)
	}
	return s
}

// Check is a step's state, the commands it would run and a note.
type Check struct {
	State State
	Cmds  []Cmd
	Note  string
}

// Step is one install step. Check reads only; Run does what Check planned.
type Step interface {
	Name() string
	Check(ctx context.Context, e *Env) Check
	Run(ctx context.Context, e *Env, c Check) (string, error)
}

// Steps are the install steps in order, the token step last.
func Steps() []Step {
	return []Step{binaryStep{}, userStep{}, dockerStep{}, operatorStep{}, dirsStep{}, configStep{}, unitStep{}, stateDirStep{}, serviceStep{}, TokenStep{}}
}

// runCmds runs cmds in order and stops at the first failure.
func runCmds(ctx context.Context, e *Env, cmds []Cmd) (string, error) {
	var out strings.Builder
	for _, c := range cmds {
		var o string
		var err error
		if c.do != nil {
			err = c.do(ctx, e)
		} else {
			o, err = e.run(ctx, c)
		}
		out.WriteString(o)
		if err != nil {
			return out.String(), fmt.Errorf("%s: %w", c, err)
		}
	}
	return out.String(), nil
}

// needsRoot reports whether err is a permission error (the check is unknown).
func needsRoot(err error) bool { return errors.Is(err, fs.ErrPermission) }

var unknown = Check{State: Unknown, Note: "unknown (needs root)"}

// 1: the binary.
type binaryStep struct{}

func (binaryStep) Name() string { return "binary in /usr/local/bin" }

func (binaryStep) Check(_ context.Context, e *Env) Check {
	dst := e.P(BinPath)
	have, err := os.ReadFile(dst)
	if needsRoot(err) {
		return unknown
	}
	want, werr := os.ReadFile(e.Exe)
	if err == nil && werr == nil && bytes.Equal(have, want) {
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{cmd("install", "-m", "0755", e.Exe, dst)}}
}

func (binaryStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	e.markChanged()
	return runCmds(ctx, e, c.Cmds)
}

// 2: the seagull user and group.
type userStep struct{}

func (userStep) Name() string { return "seagull user and group" }

func (userStep) Check(ctx context.Context, e *Env) Check {
	if _, err := e.run(ctx, cmd("getent", "passwd", "seagull")); err == nil {
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{cmd("useradd", "--system", "--home", "/var/lib/seagull", "--shell", "/usr/sbin/nologin", "seagull")}}
}

func (userStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	return runCmds(ctx, e, c.Cmds)
}

// inGroup reports whether `id -nG who` lists group.
func inGroup(ctx context.Context, e *Env, who, group string) bool {
	out, err := e.run(ctx, cmd("id", "-nG", who))
	return err == nil && slices.Contains(strings.Fields(out), group)
}

// 3: seagull in group docker.
type dockerStep struct{}

func (dockerStep) Name() string { return "seagull in group docker" }

func (dockerStep) Check(ctx context.Context, e *Env) Check {
	if inGroup(ctx, e, "seagull", "docker") {
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{cmd("usermod", "-aG", "docker", "seagull")}}
}

func (dockerStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	return runCmds(ctx, e, c.Cmds)
}

// 4: the operator ($SUDO_USER) in group seagull.
type operatorStep struct{}

func (operatorStep) Name() string { return "operator in group seagull" }

func (operatorStep) Check(ctx context.Context, e *Env) Check {
	if e.SudoUser == "" {
		return Check{State: Skipped, Note: "no SUDO_USER: skipped"}
	}
	if inGroup(ctx, e, e.SudoUser, "seagull") {
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{cmd("usermod", "-aG", "seagull", e.SudoUser)}, Note: e.SudoUser + " must log in again"}
}

func (operatorStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	return runCmds(ctx, e, c.Cmds)
}

// dirSpec is a directory with its mode and owner. anyGroup leaves the group
// and the mode to the operator once the owner can use it and others cannot
// write to it.
type dirSpec struct {
	path       string
	mode       fs.FileMode
	owner, grp string
	anyGroup   bool
}

var dirs = []dirSpec{
	{path: "/etc/seagull", mode: 0o770, owner: "root", grp: "seagull"},
	{path: "/etc/seagull/secrets", mode: 0o700, owner: "seagull", grp: "seagull"},
	{path: "/srv/seagull", mode: 0o755, owner: "root", grp: "root"},
	// The members of drafts.group must be able to enter it.
	{path: "/srv/seagull/drafts", mode: 0o750, owner: "seagull", grp: "seagull", anyGroup: true},
}

// symlinked is the refusal for a managed path that is a symlink: chmod,
// chown and install would follow it.
func symlinked(path string) Check {
	return Check{State: Failed, Note: path + " is a symlink: refusing (remove it or fix it by hand)"}
}

// lstat is os.Lstat with a symlink as a refusal (bad set).
func lstat(path string) (fi fs.FileInfo, err error, bad *Check) {
	fi, err = os.Lstat(path)
	if err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		c := symlinked(path)
		return fi, nil, &c
	}
	return fi, err, nil
}

// The group seagull can write to /etc/seagull, so a path in it can become a
// link between the check and the run. The changes are made on the opened file,
// never through its path a second time.

// onFile runs change on the file at path, and refuses a symlink.
func onFile(path string, change func(f *os.File) error) error {
	// O_NONBLOCK: opening a pipe must not hang.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return errors.New(symlinked(path).Note)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	return change(f)
}

func chmodCmd(mode fs.FileMode, path string) Cmd {
	c := cmd("chmod", fmt.Sprintf("%04o", mode), path)
	c.do = func(context.Context, *Env) error {
		return onFile(path, func(f *os.File) error { return f.Chmod(mode) })
	}
	return c
}

func chownCmd(owner, grp, path string) Cmd {
	c := cmd("chown", owner+":"+grp, path)
	c.do = func(ctx context.Context, e *Env) error {
		uid, err := e.uid(ctx, owner)
		if err != nil {
			return err
		}
		gid, err := e.gid(ctx, grp)
		if err != nil {
			return err
		}
		return onFile(path, func(f *os.File) error { return e.Chown(f, uid, gid) })
	}
	return c
}

// mkdirCmd makes a directory that was not there at the check. One that is
// there by now is refused: someone else made it.
func mkdirCmd(d dirSpec, path string) Cmd {
	c := cmd("install", "-d", "-m", fmt.Sprintf("%04o", d.mode), "-o", d.owner, "-g", d.grp, path)
	c.do = func(ctx context.Context, e *Env) error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
		// The owner last: a run cut before it leaves a folder of root, which
		// the next check sees. keepsGroup would take a 0700 one of seagull as
		// the operator's choice.
		if err := chmodCmd(d.mode, path).do(ctx, e); err != nil {
			return err
		}
		return chownCmd(d.owner, d.grp, path).do(ctx, e)
	}
	return c
}

// owned reports whether fi's owner is one of owners and its group grp.
func owned(ctx context.Context, e *Env, fi fs.FileInfo, owners []string, grp string) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	if gid, err := e.gid(ctx, grp); err != nil || int(st.Gid) != gid {
		return false
	}
	return ownedBy(ctx, e, fi, owners)
}

// ownedBy is owned for any group.
func ownedBy(ctx context.Context, e *Env, fi fs.FileInfo, owners []string) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	for _, o := range owners {
		if uid, err := e.uid(ctx, o); err == nil && int(st.Uid) == uid {
			return true
		}
	}
	return false
}

// fixFile is the chmod/chown that give path its mode and owner (any of
// owners; chown gives the first); unknown when stat is refused, a refusal
// for a symlink. A missing file is reported by exists=false.
func fixFile(ctx context.Context, e *Env, path string, mode fs.FileMode, owners []string, grp string) (cmds []Cmd, exists, denied bool, bad *Check) {
	fi, err, bad := lstat(path)
	switch {
	case bad != nil:
		return nil, true, false, bad
	case needsRoot(err):
		return nil, true, true, nil
	case err != nil:
		return nil, false, false, nil
	}
	if fi.Mode().Perm() != mode {
		cmds = append(cmds, chmodCmd(mode, path))
	}
	if !owned(ctx, e, fi, owners, grp) {
		cmds = append(cmds, chownCmd(owners[0], grp, path))
	}
	return cmds, true, false, nil
}

// keepsGroup reports whether d is a directory whose group and mode setup
// leaves as the operator set them.
func keepsGroup(ctx context.Context, e *Env, d dirSpec) bool {
	if !d.anyGroup {
		return false
	}
	fi, err := os.Lstat(e.P(d.path))
	return err == nil && fi.IsDir() && ownedBy(ctx, e, fi, []string{d.owner}) &&
		fi.Mode().Perm()&0o700 == 0o700 && fi.Mode().Perm()&0o002 == 0
}

// 5: the directories, with their modes and owners (also the upgrade check).
type dirsStep struct{}

func (dirsStep) Name() string { return "directories" }

func (dirsStep) Check(ctx context.Context, e *Env) Check {
	var cmds []Cmd
	for _, d := range dirs {
		if keepsGroup(ctx, e, d) {
			continue
		}
		p := e.P(d.path)
		fix, exists, denied, bad := fixFile(ctx, e, p, d.mode, []string{d.owner}, d.grp)
		if bad != nil {
			return *bad
		}
		if denied {
			return unknown
		}
		if !exists {
			cmds = append(cmds, mkdirCmd(d, p))
			continue
		}
		cmds = append(cmds, fix...)
	}
	if len(cmds) == 0 {
		return Check{State: Done}
	}
	return Check{Cmds: cmds}
}

func (dirsStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	e.markChanged()
	return runCmds(ctx, e, c.Cmds)
}

// 6: the config file.
type configStep struct{}

func (configStep) Name() string { return "config " + ConfigPath }

// configOwners: the service rewrites config.yaml as seagull (it may not give
// the file to root), so either owner is right.
var configOwners = []string{"root", "seagull"}

func (configStep) Check(ctx context.Context, e *Env) Check {
	p := e.P(ConfigPath)
	fix, exists, denied, bad := fixFile(ctx, e, p, 0o660, configOwners, "seagull")
	if bad != nil {
		return *bad
	}
	if denied {
		return unknown
	}
	old := e.P(OldConfigPath)
	_, oerr, obad := lstat(old)
	if obad != nil {
		return *obad
	}
	if needsRoot(oerr) {
		return unknown
	}
	switch {
	case oerr == nil && exists:
		return Check{State: Failed, Note: "both seagull.yaml and config.yaml exist: keep one"}
	case oerr == nil:
		return Check{Cmds: []Cmd{
			cmd("mv", "-T", old, p), // -T: p may be a link to a folder by now
			chownCmd("root", "seagull", p),
			chmodCmd(0o660, p),
		}}
	}
	if !exists {
		return Check{Cmds: []Cmd{
			{Show: fmt.Sprintf("write the starter config %s (host %s)", p, e.Hostname)},
			chownCmd("root", "seagull", p),
			chmodCmd(0o660, p),
		}}
	}
	if _, err := config.Load(p); err != nil {
		if needsRoot(err) {
			return unknown
		}
		return Check{State: Failed, Cmds: fix, Note: err.Error()}
	}
	if len(fix) == 0 {
		return Check{State: Done}
	}
	return Check{Cmds: fix}
}

func (configStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	p := e.P(ConfigPath)
	cmds := c.Cmds
	if len(cmds) > 0 && cmds[0].Name == "" {
		if err := writeStarter(p, e.Hostname); err != nil {
			return "", err
		}
		cmds = cmds[1:]
	}
	out, err := runCmds(ctx, e, cmds)
	if err != nil {
		return out, err
	}
	if _, err := config.Load(p); err != nil {
		return out, err
	}
	return out, nil
}

// writeStarter writes the `seagull init` starter for this host with no
// apps: the service starts empty (`seagull app add` adds them).
func writeStarter(path, host string) error {
	return config.WriteStarter(path, config.Starter{HostName: host, Docker: "unix:///var/run/docker.sock", NoExampleApp: true}, false)
}

// 7: the systemd unit.
type unitStep struct{}

func (unitStep) Name() string { return "systemd unit" }

func (unitStep) Check(ctx context.Context, e *Env) Check {
	p := e.P(UnitPath)
	if _, _, bad := lstat(p); bad != nil {
		return *bad
	}
	have, err := os.ReadFile(p)
	if needsRoot(err) {
		return unknown
	}
	if err == nil && bytes.Equal(have, deploy.Unit) {
		// The right file is not enough: an earlier run may have stopped
		// before systemd read it.
		out, err := e.run(ctx, cmd("systemctl", "show", "-p", "NeedDaemonReload", "seagull"))
		if err == nil && strings.TrimSpace(out) == "NeedDaemonReload=yes" {
			return Check{Cmds: []Cmd{cmd("systemctl", "daemon-reload")}}
		}
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{
		{Name: "install", Args: []string{"-m", "0644", "", p}, Show: "install -m 0644 <embedded seagull.service> " + p},
		cmd("systemctl", "daemon-reload"),
	}}
}

func (unitStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	e.markChanged()
	tmp, err := os.CreateTemp("", "seagull-*.service")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(deploy.Unit)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	cmds := slices.Clone(c.Cmds)
	for i, x := range cmds {
		if x.Name == "install" {
			args := slices.Clone(x.Args)
			args[2] = tmp.Name()
			cmds[i] = cmd("install", args...)
		}
	}
	return runCmds(ctx, e, cmds)
}

// 8: the state dir. systemd chowns a StateDirectory recursively when its top
// has another owner, which would re-own container data left under it by a
// root run (deploy/systemd/README.md, "Before the first start").
type stateDirStep struct{}

func (stateDirStep) Name() string { return "state dir " + StateDir }

var stateSubdirs = []string{"repos", "state", "events"}

func (stateDirStep) Check(ctx context.Context, e *Env) Check {
	e.stateBlocked = false
	top := e.P(StateDir)
	fi, err, bad := lstat(top)
	switch {
	case bad != nil:
		return *bad
	case errors.Is(err, fs.ErrNotExist):
		return Check{State: Done, Note: "fresh: systemd creates it as seagull"}
	case needsRoot(err):
		return unknown
	case err != nil:
		return Check{State: Failed, Note: err.Error()}
	}
	var socks []string
	for _, n := range []string{"seagull.sock", "seagull.sock.lock"} {
		p := filepath.Join(top, n)
		sfi, serr := os.Lstat(p)
		if needsRoot(serr) {
			return unknown
		}
		if serr == nil && !owned(ctx, e, sfi, []string{"seagull"}, "seagull") {
			socks = append(socks, p)
		}
	}
	var cmds []Cmd
	if !owned(ctx, e, fi, []string{"seagull"}, "seagull") {
		data := filepath.Join(top, "data")
		if _, derr := os.Lstat(data); derr == nil || needsRoot(derr) {
			e.stateBlocked = true
			return Check{State: Failed, Note: "move " + data + " out first: see deploy/systemd/README.md, Moving data out of the state dir"}
		}
		// Top only, never -R: systemd then skips its recursive chown.
		cmds = append(cmds, cmd("chown", "seagull:seagull", top))
		for _, d := range stateSubdirs {
			p := filepath.Join(top, d)
			if _, serr := os.Lstat(p); serr == nil {
				cmds = append(cmds, cmd("chown", "-R", "seagull:seagull", p))
			}
		}
	}
	if len(socks) > 0 {
		cmds = append(cmds, cmd("rm", append([]string{"-f"}, socks...)...))
	}
	if len(cmds) == 0 {
		return Check{State: Done}
	}
	return Check{Cmds: cmds}
}

func (stateDirStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	e.markChanged()
	return runCmds(ctx, e, c.Cmds)
}

// 9: the service, restarted when anything it reads changed (in this run or in
// one that stopped before its restart), then waited for on its socket.
type serviceStep struct{}

// outdated reports whether the binary or the unit was put in place after the
// running service started. systemd prints whole seconds; a start time it does
// not give or that does not parse is no reason to restart.
func outdated(ctx context.Context, e *Env) bool {
	// TZ=UTC: Go cannot resolve a local zone's abbreviation.
	out, err := e.run(ctx, cmd("env", "TZ=UTC", "systemctl", "show", "-p", "ActiveEnterTimestamp", "seagull"))
	if err != nil {
		return false
	}
	started, err := time.Parse("Mon 2006-01-02 15:04:05 MST", strings.TrimPrefix(strings.TrimSpace(out), "ActiveEnterTimestamp="))
	if err != nil {
		return false
	}
	for _, p := range []string{BinPath, UnitPath} {
		if fi, err := os.Stat(e.P(p)); err == nil && changeTime(fi).Truncate(time.Second).After(started) {
			return true
		}
	}
	return false
}

func (serviceStep) Name() string { return "service running" }

func (serviceStep) Check(ctx context.Context, e *Env) Check {
	if e.stateBlocked {
		return Check{State: Skipped, Note: "skipped: the state dir needs you"}
	}
	out, err := e.run(ctx, cmd("systemctl", "is-active", "seagull"))
	if err == nil && strings.TrimSpace(out) == "active" && (!e.changed || e.restarted) {
		if !e.restarted && outdated(ctx, e) {
			// Reload first: NeedDaemonReload goes by mtime, and misses a unit put in
			// place with an old one.
			return Check{Cmds: []Cmd{cmd("systemctl", "daemon-reload"), cmd("systemctl", "enable", "seagull"), cmd("systemctl", "restart", "seagull")}, Note: "started before the installed files changed"}
		}
		// Active is not enough: ✓ means the socket answers.
		if perr := e.probe(ctx); perr != nil {
			switch {
			case needsRoot(perr):
				return unknown
			case !e.restarted:
				// Wedged: a restart may bring the socket back.
				return Check{Cmds: []Cmd{cmd("systemctl", "enable", "seagull"), cmd("systemctl", "restart", "seagull")}, Note: "active, but the socket does not answer"}
			}
			return Check{State: Failed, Note: fmt.Sprintf("active, but %v; see %s", perr, JournalHint)}
		}
		e.changed = false
		return Check{State: Done}
	}
	return Check{Cmds: []Cmd{cmd("systemctl", "enable", "seagull"), cmd("systemctl", "restart", "seagull")}, Note: "then waits for " + e.P(SocketPath)}
}

func (serviceStep) Run(ctx context.Context, e *Env, c Check) (string, error) {
	out, err := runCmds(ctx, e, c.Cmds)
	if err != nil {
		return out, err
	}
	e.restarted = true
	if err := e.waitSocket(ctx); err != nil {
		return out, fmt.Errorf("%w; see %s", err, JournalHint)
	}
	e.changed = false
	return out, nil
}

// probe asks the socket for one snapshot, within 2s.
func (e *Env) probe(ctx context.Context) error {
	sock := e.P(SocketPath)
	if e.Backend == nil {
		return fmt.Errorf("%s does not answer", sock)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := e.Backend(sock).Snapshot(ctx); err != nil {
		return fmt.Errorf("%s does not answer: %w", sock, err)
	}
	return nil
}

// waitSocket polls a snapshot on the socket until it answers or Wait ends.
func (e *Env) waitSocket(ctx context.Context) error {
	wait := e.Wait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	sock := e.P(SocketPath)
	b := e.Backend(sock)
	deadline := time.Now().Add(wait)
	for {
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		_, err := b.Snapshot(cctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s does not answer: %v", sock, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TokenStep is the optional git token, saved through the running service
// (it writes the token file as seagull). It needs the wizard's form: Check
// lists the saved credentials when the service answers (Done, one
// "HOST (user U)" per host in Note, "; " between), and Run does nothing.
type TokenStep struct{}

func (TokenStep) Name() string { return "git token (optional)" }

const tokenNote = "asked in the wizard, saved through the service"

func (TokenStep) Check(ctx context.Context, e *Env) Check {
	if e.Backend == nil {
		return Check{Note: tokenNote}
	}
	creds, err := e.Backend(e.P(SocketPath)).Credentials(ctx)
	if err != nil || len(creds) == 0 {
		return Check{Note: tokenNote}
	}
	var hosts []string
	for _, c := range creds {
		hosts = append(hosts, fmt.Sprintf("%s (user %s)", plaintext.Value(c.Host), plaintext.Value(c.Username)))
	}
	return Check{State: Done, Note: strings.Join(hosts, "; ")}
}

func (TokenStep) Run(context.Context, *Env, Check) (string, error) { return "", nil }

// Print writes each step's state and its pending commands, running nothing.
// A pending step that the service reloads for counts as changed, so the
// service step shows its restart.
func Print(ctx context.Context, e *Env, w interface{ Write([]byte) (int, error) }) {
	for _, s := range Steps() {
		c := CheckStep(ctx, e, s)
		if _, ok := s.(TokenStep); ok && c.State == Done {
			for _, h := range strings.Split(c.Note, "; ") {
				fmt.Fprintln(w, "✓ git token: "+h)
			}
			continue
		}
		line := c.State.Mark() + " " + s.Name()
		if c.Note != "" {
			line += ": " + plaintext.Value(c.Note)
		}
		fmt.Fprintln(w, line)
		for _, x := range c.Cmds {
			fmt.Fprintln(w, "    "+x.String())
		}
		if forcesRestart(s) && c.State != Done {
			e.markChanged()
		}
	}
}

// forcesRestart reports whether a pending s means the service restarts: its
// Run calls markChanged, and Print counts it the same way.
func forcesRestart(s Step) bool {
	switch s.(type) {
	case binaryStep, dirsStep, unitStep, stateDirStep:
		return true
	}
	return false
}
