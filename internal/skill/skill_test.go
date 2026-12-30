package skill

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/SKILL.golden.md")

func TestRenderGolden(t *testing.T) {
	got := Render("VERSION")
	golden := filepath.Join("testdata", "SKILL.golden.md")
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update to write it): %v", err)
	}
	if got != string(want) {
		t.Errorf("Render differs from %s; run with -update after reading the change", golden)
	}
}

func TestRenderFrontmatter(t *testing.T) {
	doc := Render("v9.9.9")
	for _, want := range []string{
		"---\nname: seagull\n", "\ngenerated-by: seagull\n", "\nversion: v9.9.9\n---\n",
		"Generated from seagull v9.9.9. If `seagull -version` differs, run `seagull skill`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("skill lacks %q", want)
		}
	}
	if !generated([]byte(doc)) {
		t.Error("rendered skill does not carry the seagull marker")
	}
}

func TestDefaultPathsWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	p, err := DefaultPaths()
	if err != nil {
		t.Fatalf("DefaultPaths with HOME unset: %v", err)
	}
	if p.Home != "" || p.Cwd == "" {
		t.Errorf("paths = %+v, want no Home and a Cwd", p)
	}
}

func TestDefaultPaths(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv("XDG_CONFIG_HOME", "relative/dir")
	t.Setenv("GROK_HOME", "/opt/grok")
	p, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if p.Home != "/home/u" || p.XDGConfig != "" || p.GrokHome != "/opt/grok" || p.Cwd == "" {
		t.Errorf("paths = %+v; a relative XDG_CONFIG_HOME must be ignored", p)
	}
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if p, _ = DefaultPaths(); p.XDGConfig != "/xdg" {
		t.Errorf("XDGConfig = %q, want /xdg", p.XDGConfig)
	}
}

func TestAgentDirs(t *testing.T) {
	p := Paths{Home: "/h", Cwd: "/w"}
	want := map[string][2]string{
		"claude":   {"/h/.claude/skills", "/w/.claude/skills"},
		"opencode": {"/h/.config/opencode/skills", "/w/.opencode/skills"},
		"grok":     {"/h/.grok/skills", "/w/.grok/skills"},
		"pi":       {"/h/.pi/agent/skills", "/w/.pi/skills"},
	}
	for _, a := range Agents {
		if got, err := a.Dir(p, false); err != nil || got != want[a.Name][0] {
			t.Errorf("%s user dir = %s, %v; want %s", a.Name, got, err, want[a.Name][0])
		}
		if got, err := a.Dir(p, true); err != nil || got != want[a.Name][1] {
			t.Errorf("%s project dir = %s, %v; want %s", a.Name, got, err, want[a.Name][1])
		}
	}
	if got, _ := Agents[1].Dir(Paths{Home: "/h", XDGConfig: "/xdg"}, false); got != "/xdg/opencode/skills" {
		t.Errorf("opencode with XDG_CONFIG_HOME = %s", got)
	}
	if got, _ := Agents[2].Dir(Paths{Home: "/h", GrokHome: "/opt/grok"}, false); got != "/opt/grok/skills" {
		t.Errorf("grok with GROK_HOME = %s", got)
	}
}

// Without HOME, only a user-level dir fails; the overrides and -project work.
func TestAgentDirsWithoutHome(t *testing.T) {
	p := Paths{Cwd: "/w", XDGConfig: "/xdg", GrokHome: "/opt/grok"}
	for _, a := range Agents {
		if _, err := a.Dir(p, false); err == nil && a.Name != "opencode" && a.Name != "grok" {
			t.Errorf("%s: user dir without HOME accepted", a.Name)
		}
		if got, err := a.Dir(p, true); err != nil || got != filepath.Join("/w", a.project) {
			t.Errorf("%s: project dir without HOME = %s, %v", a.Name, got, err)
		}
	}
	if _, err := Agents[0].Dir(Paths{Cwd: "/w"}, false); err == nil || !strings.Contains(err.Error(), "$HOME") {
		t.Errorf("claude user dir without HOME: %v, want a $HOME error", err)
	}
}

func TestFind(t *testing.T) {
	if as, err := Find("all"); err != nil || len(as) != 4 {
		t.Errorf("all: %d agents, %v", len(as), err)
	}
	if as, err := Find("pi"); err != nil || len(as) != 1 || as[0].Name != "pi" {
		t.Errorf("pi: %v, %v", as, err)
	}
	if _, err := Find("cursor"); err == nil {
		t.Error("unknown agent accepted")
	}
}
