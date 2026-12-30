package skill

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testPaths is a fresh home and project dir for one test.
func testPaths(t *testing.T) Paths {
	t.Helper()
	return Paths{Home: t.TempDir(), Cwd: t.TempDir()}
}

// dirOf is a's skills dir, failing the test when it has none.
func dirOf(t *testing.T, a Agent, p Paths, project bool) string {
	t.Helper()
	d, err := a.Dir(p, project)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func agentNamed(t *testing.T, name string) Agent {
	t.Helper()
	as, err := Find(name)
	if err != nil {
		t.Fatal(err)
	}
	return as[0]
}

func TestInstallEachAgent(t *testing.T) {
	p := testPaths(t)
	for _, a := range Agents {
		for _, project := range []bool{false, true} {
			path, err := Install(a, p, project, false, "v1")
			if err != nil {
				t.Fatalf("%s project=%v: %v", a.Name, project, err)
			}
			want := filepath.Join(dirOf(t, a, p, project), "seagull", "SKILL.md")
			if path != want {
				t.Errorf("%s: path = %s, want %s", a.Name, path, want)
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o644 {
				t.Errorf("%s: mode %v, want 0644", a.Name, fi.Mode().Perm())
			}
			data, _ := os.ReadFile(path)
			if string(data) != Render("v1") {
				t.Errorf("%s: installed content differs from Render", a.Name)
			}
			if _, err := Uninstall(a, p, project); err != nil {
				t.Fatalf("%s: cleanup: %v", a.Name, err)
			}
		}
	}
}

// -project works with HOME unset; a user-level install then fails clearly.
func TestProjectWithoutHome(t *testing.T) {
	p := Paths{Cwd: t.TempDir()}
	a := agentNamed(t, "claude")
	path, err := Install(a, p, true, false, "v1")
	if err != nil {
		t.Fatalf("project install without HOME: %v", err)
	}
	if !strings.HasPrefix(path, p.Cwd) {
		t.Errorf("project install wrote %s, outside %s", path, p.Cwd)
	}
	if _, err := Install(a, p, false, false, "v1"); err == nil || !strings.Contains(err.Error(), "$HOME") {
		t.Errorf("user install without HOME: %v, want a $HOME error", err)
	}
	if _, err := Uninstall(a, p, true); err != nil {
		t.Errorf("project uninstall without HOME: %v", err)
	}
}

func TestInstallRefusesOverwrite(t *testing.T) {
	p := testPaths(t)
	a := agentNamed(t, "claude")
	if _, err := Install(a, p, false, false, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(a, p, false, false, "v2"); err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("second install without -force: %v", err)
	}
	if _, err := Install(a, p, false, true, "v2"); err != nil {
		t.Fatalf("-force over a seagull file: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dirOf(t, a, p, false), "seagull", "SKILL.md"))
	if !strings.Contains(string(data), "version: v2") {
		t.Error("-force did not replace the file")
	}
}

func TestInstallForceRefusesHandMadeFile(t *testing.T) {
	p := testPaths(t)
	a := agentNamed(t, "pi")
	dir := filepath.Join(dirOf(t, a, p, false), "seagull")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hand := "---\nname: seagull\n---\nmine\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(a, p, false, true, "v1"); err == nil || !strings.Contains(err.Error(), "not made by seagull") {
		t.Fatalf("-force over a hand-made file: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "SKILL.md")); string(data) != hand {
		t.Error("hand-made file was changed")
	}
}

func TestInstallRefusesSymlinks(t *testing.T) {
	p := testPaths(t)
	a := agentNamed(t, "claude")
	base := dirOf(t, a, p, false)
	if err := os.MkdirAll(filepath.Join(base, "seagull"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target.md")
	if err := os.WriteFile(target, []byte(Render("old")), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "seagull", "SKILL.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(a, p, false, true, "v1"); err == nil {
		t.Fatal("install wrote through a symlinked SKILL.md")
	}
	if data, _ := os.ReadFile(target); string(data) != Render("old") {
		t.Error("the symlink target was changed")
	}

	// A symlinked seagull dir is refused too, so nothing lands in its target.
	if err := os.RemoveAll(filepath.Join(base, "seagull")); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(base, "seagull")); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(a, p, false, false, "v1"); err == nil {
		t.Fatal("install wrote into a symlinked seagull dir")
	}
	var skip *Skip
	if _, err := Uninstall(a, p, false); !errors.As(err, &skip) {
		t.Errorf("uninstall through a symlinked dir: %v, want a skip", err)
	}
	entries, _ := os.ReadDir(elsewhere)
	if len(entries) != 0 {
		t.Errorf("files landed in the symlink target: %v", entries)
	}
}

func TestUninstallRemovesOnlyMarked(t *testing.T) {
	p := testPaths(t)
	a := agentNamed(t, "grok")
	path, err := Install(a, p, true, false, "v1")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := Uninstall(a, p, true)
	if err != nil || removed != path {
		t.Fatalf("uninstall = %q, %v; want %q", removed, err, path)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("empty seagull dir kept: %v", err)
	}

	// A hand-made file is skipped and kept.
	dir := filepath.Join(dirOf(t, a, p, true), "seagull")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Uninstall(a, p, true)
	var skip *Skip
	if !errors.As(err, &skip) || !strings.Contains(skip.Reason, "not made by seagull") {
		t.Fatalf("hand-made file: %v, want a skip", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Error("hand-made file was removed")
	}
}

func TestUninstallKeepsDirWithOtherFiles(t *testing.T) {
	p := testPaths(t)
	a := agentNamed(t, "opencode")
	if _, err := Install(a, p, false, false, "v1"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dirOf(t, a, p, false), "seagull")
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(a, p, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.md")); err != nil {
		t.Errorf("other file in the seagull dir was removed: %v", err)
	}
}

func TestUninstallNotInstalled(t *testing.T) {
	p := testPaths(t)
	_, err := Uninstall(agentNamed(t, "pi"), p, false)
	var skip *Skip
	if !errors.As(err, &skip) || skip.Reason != "not installed" {
		t.Errorf("err = %v, want a not-installed skip", err)
	}
}
