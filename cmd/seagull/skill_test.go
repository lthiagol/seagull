package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The binary is built once per test run, by the first test that needs it:
// the tests that run seagull share it. TestMain removes binDir after the run.
var (
	binOnce sync.Once
	binDir  string
	binPath string
	binErr  error
	// notuiDir holds the daemon-only binary (notui_test.go), built the same way.
	notuiDir string
)

// binary builds seagull, so the drift tests read the real flag sets: the
// `-h` output of every command.
func binary(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain to build the binary")
	}
	binOnce.Do(func() {
		binDir, binErr = os.MkdirTemp("", "seagull-test-bin")
		if binErr != nil {
			return
		}
		binPath = filepath.Join(binDir, "seagull")
		if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
			binErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if binErr != nil {
		t.Fatal(binErr)
	}
	return binPath
}

// TestMain pins a timezone other than UTC before any goroutine reads it, so a
// time printed in the server's zone shows (TestLsTimesAreLocal).
func TestMain(m *testing.M) {
	time.Local = time.FixedZone("here", -3*3600)
	code := m.Run()
	if binDir != "" {
		os.RemoveAll(binDir)
	}
	if notuiDir != "" {
		os.RemoveAll(notuiDir)
	}
	os.Exit(code)
}

// help runs bin with args and -h, returning the usage text (stderr for the
// flag package, stdout for the skill command). It fails on a non-zero exit,
// so a command that does not exist fails here.
func help(t *testing.T, bin string, args ...string) string {
	t.Helper()
	out, err := exec.Command(bin, append(args, "-h")...).CombinedOutput()
	if err != nil {
		t.Fatalf("seagull %s -h: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

var helpFlag = regexp.MustCompile(`(?m)^\s+-([A-Za-z][\w-]*)`)

// flagsIn returns the flag names of a usage text.
func flagsIn(usage string) []string {
	var names []string
	for _, m := range helpFlag.FindAllStringSubmatch(usage, -1) {
		names = append(names, m[1])
	}
	return names
}

func TestTopHelpFooter(t *testing.T) {
	bin := binary(t)
	const footer = "\nAre you an agent running seagull?\nRun `seagull skill` to get context on how to use it.\n"
	top := help(t, bin)
	if !strings.HasSuffix(top, footer) {
		t.Errorf("top-level help does not end with the agent footer:\n%s", top)
	}
	if sub := help(t, bin, "serve"); strings.Contains(sub, "Are you an agent") {
		t.Errorf("subcommand help carries the footer:\n%s", sub)
	}
}

// subcommands are the commands the skill may name, per parent path.
var subcommands = map[string][]string{
	"":        {"serve", "init", "notify-test", "version", "skill", "draft", "preview", "app", "settings", "cred", "setup", "uninstall"},
	"skill":   {"install", "uninstall"},
	"draft":   {"ls", "new", "files", "cat", "put", "rm-file"},
	"preview": {"ls", "new"},
	"app":     {"ls", "add", "rm", "set", "sync"},
	"cred":    {"ls", "add", "rm"},
}

var (
	cmdWord = regexp.MustCompile(`^[a-z][a-z-]*$`)
	// skillSpan is one inline code span that starts with the seagull command.
	skillSpan = regexp.MustCompile("`seagull( [^`]*)?`")
	// flagSpan is an inline code span holding a single flag, outside any command.
	flagSpan = regexp.MustCompile("`(-[^`\\s]+)`")
)

// TestSkillNamesExist checks that every command and flag the skill names in
// code spans is in the real flag sets, read from the binary's -h output.
func TestSkillNamesExist(t *testing.T) {
	bin := binary(t)
	doc, err := exec.Command(bin, "skill").Output()
	if err != nil {
		t.Fatalf("seagull skill: %v", err)
	}
	flags := map[string][]string{
		"":                flagsIn(help(t, bin)),
		"serve":           flagsIn(help(t, bin, "serve")),
		"init":            flagsIn(help(t, bin, "init")),
		"notify-test":     flagsIn(help(t, bin, "notify-test")),
		"skill install":   flagsIn(help(t, bin, "skill", "install")),
		"skill uninstall": flagsIn(help(t, bin, "skill", "uninstall")),
		"draft ls":        flagsIn(help(t, bin, "draft", "ls")),
		"draft new":       flagsIn(help(t, bin, "draft", "new")),
		"draft files":     flagsIn(help(t, bin, "draft", "files")),
		"draft cat":       flagsIn(help(t, bin, "draft", "cat")),
		"draft put":       flagsIn(help(t, bin, "draft", "put")),
		"draft rm-file":   flagsIn(help(t, bin, "draft", "rm-file")),
		"preview ls":      flagsIn(help(t, bin, "preview", "ls")),
		"preview new":     flagsIn(help(t, bin, "preview", "new")),
		"app ls":          flagsIn(help(t, bin, "app", "ls")),
		"app add":         flagsIn(help(t, bin, "app", "add")),
		"app rm":          flagsIn(help(t, bin, "app", "rm")),
		"app set":         flagsIn(help(t, bin, "app", "set")),
		"app sync":        flagsIn(help(t, bin, "app", "sync")),
		"settings":        flagsIn(help(t, bin, "settings")),
		"cred ls":         flagsIn(help(t, bin, "cred", "ls")),
		"cred add":        flagsIn(help(t, bin, "cred", "add")),
		"cred rm":         flagsIn(help(t, bin, "cred", "rm")),
	}
	var all []string
	for _, f := range flags {
		all = append(all, f...)
	}
	checkFlag := func(span, tok string, known []string) {
		name := strings.TrimLeft(strings.Trim(tok, "[]()<>,;."), "-")
		if !slices.Contains(known, name) {
			t.Errorf("skill names flag %q in %q, not in the flag set", tok, span)
		}
	}
	for _, m := range skillSpan.FindAllStringSubmatch(string(doc), -1) {
		span := m[0]
		toks := strings.Fields(m[1])
		path := ""
		i := 0
		for ; i < len(toks); i++ {
			tok := toks[i]
			if strings.HasPrefix(tok, "-") || len(subcommands[path]) == 0 || !cmdWord.MatchString(tok) {
				break
			}
			if !slices.Contains(subcommands[path], tok) {
				t.Errorf("skill names command %q in %q, which does not exist", tok, span)
				break
			}
			path = strings.TrimSpace(path + " " + tok)
		}
		known, ok := flags[path]
		if !ok {
			continue
		}
		for _, tok := range toks[i:] {
			if strings.HasPrefix(strings.Trim(tok, "[]()<>,;."), "-") {
				checkFlag(span, tok, known)
			}
		}
	}
	for _, m := range flagSpan.FindAllStringSubmatch(string(doc), -1) {
		checkFlag(m[0], m[1], all)
	}
}

// TestSkillServeFlags: the skill's serve line has every flag of the command.
func TestSkillServeFlags(t *testing.T) {
	bin := binary(t)
	doc, err := exec.Command(bin, "skill").Output()
	if err != nil {
		t.Fatalf("seagull skill: %v", err)
	}
	line := regexp.MustCompile("(?m)^- `seagull serve [^`]*`").FindString(string(doc))
	for _, f := range flagsIn(help(t, bin, "serve")) {
		if !strings.Contains(line, "[-"+f+"]") && !strings.Contains(line, "[-"+f+" ") {
			t.Errorf("the skill's serve line lacks -%s: %s", f, line)
		}
	}
}

func TestSkillCommandArgs(t *testing.T) {
	if err := skillMain([]string{"bogus"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("skillMain(bogus) = %v, want usage", err)
	}
	if err := skillInstall([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("install nope = %v, want unknown agent", err)
	}
	if err := skillInstall([]string{"claude", "pi"}); err == nil {
		t.Error("two agent names accepted")
	}
}

// TestSkillInstallUninstall runs the commands in a fresh HOME and project,
// with the flags before and after the agent name.
func TestSkillInstallUninstall(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Chdir(project)

	if err := skillInstall([]string{"-project", "all"}); err != nil {
		t.Fatalf("install all -project: %v", err)
	}
	for _, dir := range []string{".claude", ".opencode", ".grok", ".pi"} {
		if _, err := os.Stat(filepath.Join(project, dir, "skills", "seagull", "SKILL.md")); err != nil {
			t.Errorf("%s not installed: %v", dir, err)
		}
	}
	if err := skillInstall([]string{"claude"}); err != nil {
		t.Fatalf("install claude (user dir): %v", err)
	}
	if err := skillInstall([]string{"claude", "-force", "-project"}); err != nil {
		t.Fatalf("reinstall with -force: %v", err)
	}
	if err := skillUninstall([]string{"all", "-project"}); err != nil {
		t.Fatalf("uninstall all -project: %v", err)
	}
	if _, err := os.Stat(filepath.Join(project, ".claude", "skills", "seagull")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("project install left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "seagull", "SKILL.md")); err != nil {
		t.Errorf("user install was removed by a -project uninstall: %v", err)
	}
	if err := skillUninstall([]string{"claude"}); err != nil {
		t.Fatalf("uninstall claude: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "seagull")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user install left behind: %v", err)
	}
}

// `seagull skill install claude -project` works with HOME unset: it writes
// only under the current directory.
func TestSkillProjectWithoutHome(t *testing.T) {
	project := t.TempDir()
	t.Setenv("HOME", "")
	t.Chdir(project)
	if err := skillInstall([]string{"claude", "-project"}); err != nil {
		t.Fatalf("install -project with HOME unset: %v", err)
	}
	if _, err := os.Stat(filepath.Join(project, ".claude", "skills", "seagull", "SKILL.md")); err != nil {
		t.Errorf("project install missing: %v", err)
	}
	if err := skillUninstall([]string{"claude", "-project"}); err != nil {
		t.Fatalf("uninstall -project with HOME unset: %v", err)
	}
}
