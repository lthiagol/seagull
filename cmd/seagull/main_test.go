package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestVersionSubcommandMatchesFlag: `seagull version` prints exactly what
// `seagull -version` prints, from the built binary.
func TestVersionSubcommandMatchesFlag(t *testing.T) {
	bin := binary(t)
	sub, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatalf("seagull version: %v", err)
	}
	flagOut, err := exec.Command(bin, "-version").Output()
	if err != nil {
		t.Fatalf("seagull -version: %v", err)
	}
	if string(sub) != string(flagOut) || !strings.HasPrefix(string(sub), "seagull ") {
		t.Fatalf("version = %q, -version = %q; want the same line", sub, flagOut)
	}
}

// TestVersionTakesNoArguments: an extra argument is a usage error, exit 2.
func TestVersionTakesNoArguments(t *testing.T) {
	var out bytes.Buffer
	err := versionMain([]string{"x"}, &out)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "usage: seagull version") || out.Len() != 0 {
		t.Fatalf("version x: %q, %v (exit %d), want usage and exit 2", out.String(), err, exitOf(err))
	}
}

// TestArgErrorsExitTwo: a wrong argument count in draft, preview or app exits
// 2 from the built binary, with the command's usage line on stderr. No socket
// is dialled: the count is checked first.
func TestArgErrorsExitTwo(t *testing.T) {
	bin := binary(t)
	for _, c := range []struct {
		args  []string
		want  string
		usage string
	}{
		{[]string{"app", "add"}, "app add: want NAME (got 0 arguments)", "usage: seagull app add NAME -repo URL"},
		{[]string{"draft", "cat", "web"}, "draft cat: want NAME PATH (got 1 arguments)", "usage: seagull draft cat NAME PATH"},
		{[]string{"preview", "new", "web"}, "preview new: want APP BRANCH (got 1 arguments)", "usage: seagull preview new APP BRANCH"},
	} {
		out, err := exec.Command(bin, c.args...).CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		if code != 2 || !strings.Contains(string(out), c.want) || !strings.Contains(string(out), c.usage) {
			t.Errorf("seagull %s: exit %d, output:\n%s\nwant exit 2 with %q and %q", strings.Join(c.args, " "), code, out, c.want, c.usage)
		}
	}
}

// runSeagull runs the built binary with a scratch HOME and XDG dirs, so no
// test reads or writes the real config or state. It returns the output and
// the exit code.
func runSeagull(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	home := t.TempDir()
	// SEAGULL_CONFIG and SEAGULL_STATE_DIR point inside the temp home: the
	// lookup would otherwise fall through to /etc/seagull and the service's
	// state dir.
	cfg := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary(t), args...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"SEAGULL_CONFIG=" + cfg,
		"SEAGULL_STATE_DIR=" + filepath.Join(home, "state"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errOut.String(), code
}

// TestHelpListsSubcommands: the help's line of a command names all that the
// command's own usage has.
func TestHelpListsSubcommands(t *testing.T) {
	var help bytes.Buffer
	printUsage(&help)
	for name, usage := range map[string]string{"app": appUsage, "draft": draftUsage, "preview": previewUsage, "cred": credUsage} {
		var subs []string
		for _, m := range regexp.MustCompile(`(?m)^  ([a-z][a-z-]*) `).FindAllStringSubmatch(usage, -1) {
			if !slices.Contains(subs, m[1]) {
				subs = append(subs, m[1])
			}
		}
		if want := "\n  seagull " + name + " " + strings.Join(subs, "|") + " "; !strings.Contains(help.String(), want) {
			t.Errorf("the help has no line %q", strings.TrimSpace(want))
		}
	}
}

// TestCommandTableMatchesHelp: every command the help lists is routed, and
// every routed command is in the help or the README. dial-stdio is hidden: ssh
// runs it on the server host.
func TestCommandTableMatchesHelp(t *testing.T) {
	var help bytes.Buffer
	printUsage(&help)
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  (?:sudo )?seagull ([a-z][a-z-]*)`).FindAllStringSubmatch(help.String(), -1) {
		listed[m[1]] = true
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for name := range listed {
		if _, ok := commands[name]; !ok {
			t.Errorf("help lists %q, the table does not route it", name)
		}
	}
	for name, c := range commands {
		if c.run == nil {
			t.Errorf("command %q routes to nothing", name)
		}
		if name != "dial-stdio" && !listed[name] && !strings.Contains(string(readme), "seagull "+name) {
			t.Errorf("command %q is neither in the help nor in the README", name)
		}
	}
}

// TestUnknownCommandIsUsageError: a word no table entry routes falls through
// to the flags, so it prints the top-level usage on stderr and exits 2.
func TestUnknownCommandIsUsageError(t *testing.T) {
	out, errOut, code := runSeagull(t, "frobnicate")
	if code != 2 || out != "" || !strings.HasPrefix(errOut, "usage:\n  seagull [-config FILE]") {
		t.Fatalf("seagull frobnicate: exit %d, stdout %q, stderr %q; want exit 2 and the usage", code, out, errOut)
	}
}

// TestUsageErrorsExitTwo: a wrong argument exits 2 with the usage on stderr,
// in the commands that parse their own flags too.
func TestUsageErrorsExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{"init", "x"}, {"notify-test", "x"}, {"dial-stdio", "a", "b"}, {"help", "x"},
		{"skill", "nope"}, {"skill", "install"}, {"skill", "uninstall", "--", "claude", "-project"},
	} {
		out, errOut, code := runSeagull(t, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage:") {
			t.Errorf("seagull %q: exit %d, stdout %q, stderr %q; want exit 2 and the usage", args, code, out, errOut)
		}
	}
}

// TestBadFlagValuesExitTwo: a flag value that cannot be is a usage error too.
func TestBadFlagValuesExitTwo(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"skill", "install", "vim"}, `unknown agent "vim"`},
		{[]string{"skill", "uninstall", "vim"}, `unknown agent "vim"`},
		{[]string{"serve", "-socket-mode", "777"}, `-socket-mode "777": want 0600 or 0660`},
		{[]string{"serve", "-log-level", "nope"}, `-log-level "nope": want`},
		{[]string{"serve", "-log-format", "xml"}, `-log-format "xml": want`},
		{[]string{"-remote-bin", "x", "-attach", "/none.sock"}, "--remote-bin needs an ssh:// attach target"},
	} {
		if out, errOut, code := runSeagull(t, c.args...); code != 2 || out != "" || !strings.Contains(errOut, c.want) {
			t.Errorf("seagull %q: exit %d, stdout %q, stderr %q; want exit 2 and %q", c.args, code, out, errOut, c.want)
		}
	}
}

// TestHelpCommand: seagull help prints on stdout what seagull -h prints on
// stderr, with exit 0.
func TestHelpCommand(t *testing.T) {
	out, errOut, code := runSeagull(t, "help")
	_, want, _ := runSeagull(t, "-h")
	// The default socket path names the run's own HOME.
	home := regexp.MustCompile(`\S*/seagull\.sock`)
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "usage:\n") ||
		home.ReplaceAllString(out, "SOCK") != home.ReplaceAllString(want, "SOCK") {
		t.Errorf("seagull help: exit %d, stderr %q, stdout\n%s\nwant\n%s", code, errOut, out, want)
	}
}

// TestDoubleDashEndsTheFlags: after "--" every argument is positional, so a
// path may start with a dash, and a flag there is counted, not ignored.
func TestDoubleDashEndsTheFlags(t *testing.T) {
	parse := func(args ...string) ([]string, bool, error) {
		fs, _ := socketFlags("x", &bytes.Buffer{})
		yes := fs.Bool("yes", false, "")
		pos, err := parseArgs(fs, args, "x", "NAME", "PATH")
		return pos, *yes, err
	}
	if pos, yes, err := parse("web", "-yes", "--", "-odd"); err != nil || !yes || strings.Join(pos, ",") != "web,-odd" {
		t.Errorf("web -yes -- -odd: %q, yes %v, %v", pos, yes, err)
	}
	if _, _, err := parse("--", "web", "a", "-yes"); exitOf(err) != 2 || !strings.Contains(err.Error(), "got 3 arguments") {
		t.Errorf("-- web a -yes: %v, want exit 2 and the count", err)
	}
}

// TestCommandErrorPrintsOnceAndExitsOne: a plain command's error is printed
// once, as is, on stderr, with exit 1.
func TestCommandErrorPrintsOnceAndExitsOne(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.yaml")
	out, errOut, code := runSeagull(t, "notify-test", "-config", missing)
	want := "open " + missing + ": no such file or directory\n"
	if code != 1 || out != "" || errOut != want {
		t.Fatalf("notify-test: exit %d, stdout %q, stderr %q; want exit 1 and stderr %q", code, out, errOut, want)
	}
}

// TestServeErrorIsLoggedOnceAndExitsOne: serve's error is the timestamped log
// line it has always printed, once, with exit 1.
func TestServeErrorIsLoggedOnceAndExitsOne(t *testing.T) {
	dir := t.TempDir()
	// serve refuses a socket dir that others can write; TempDir is 0775.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "none.yaml")
	_, errOut, code := runSeagull(t, "serve", "-config", missing, "-socket", filepath.Join(dir, "s.sock"))
	logged := regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} ` + regexp.QuoteMeta("open "+missing+": no such file or directory") + `\n$`)
	if code != 1 || !logged.MatchString(errOut) {
		t.Fatalf("serve: exit %d, stderr %q; want exit 1 and one log line with the config error", code, errOut)
	}
}

// TestAttachErrorIsLoggedOnceAndExitsOne: the TUI run's error (no daemon on
// the socket) is the timestamped log line too, once, with exit 1.
func TestAttachErrorIsLoggedOnceAndExitsOne(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "none.sock")
	_, errOut, code := runSeagull(t, "-attach", sock)
	logged := regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} attach: .*` + regexp.QuoteMeta(sock) + `.*\(is ` + "`seagull serve`" + ` running\?\)\n$`)
	if code != 1 || !logged.MatchString(errOut) || strings.Count(errOut, "\n") != 1 {
		t.Fatalf("-attach: exit %d, stderr %q; want exit 1 and one log line naming the socket", code, errOut)
	}
}

// TestSetupExitsWithItsCodeOnly: a non-root `seagull setup` prints its own
// message and exits 2, with nothing added by the exit path. Skipped as root,
// where setup would install the service.
func TestSetupExitsWithItsCodeOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("setup as root installs the service")
	}
	out, errOut, code := runSeagull(t, "setup")
	if code != 2 || out != "" || errOut != "run it with sudo: sudo seagull setup\n" {
		t.Fatalf("setup: exit %d, stdout %q, stderr %q; want exit 2 and the sudo hint only", code, out, errOut)
	}
}
