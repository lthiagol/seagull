// Package skill is the agent skill for seagull: the document `seagull skill`
// prints, and its install into each coding agent's skills directory.
package skill

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Name is the skill's name: its directory under each skills dir and its
// frontmatter name.
const Name = "seagull"

// tmpl is the skill document. Its command and flag names are checked against
// the real flag sets by the cmd/seagull tests.
//
//go:embed SKILL.md.tmpl
var tmpl string

// Render returns the skill document, stamped with version. A plain replace:
// text/template would make the binary a sixth larger (see TestNoTextTemplate).
func Render(version string) string {
	return strings.ReplaceAll(tmpl, "{{.Version}}", version)
}

// Paths are the directories the agent skill dirs derive from. DefaultPaths
// reads them from the environment; tests fill them in directly.
type Paths struct {
	Home      string // the user's home, the base of ~/.claude and the like; "" when unset
	XDGConfig string // $XDG_CONFIG_HOME when absolute, else ""
	GrokHome  string // $GROK_HOME, else ""
	Cwd       string // the current directory, the base of -project
}

// DefaultPaths reads Paths from the environment, honouring $XDG_CONFIG_HOME
// (a relative value is ignored, as the XDG spec says) and $GROK_HOME. An unset
// $HOME is not an error here: only a user-level dir needs it (see Agent.Dir).
func DefaultPaths() (Paths, error) {
	home, _ := os.UserHomeDir()
	cwd, err := os.Getwd()
	if err != nil {
		return Paths{}, err
	}
	p := Paths{Home: home, GrokHome: os.Getenv("GROK_HOME"), Cwd: cwd}
	if x := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(x) {
		p.XDGConfig = x
	}
	return p, nil
}

// home joins parts under p.Home, "" when HOME is unset.
func home(p Paths, parts ...string) string {
	if p.Home == "" {
		return ""
	}
	return filepath.Join(append([]string{p.Home}, parts...)...)
}

// Agent is a coding agent that loads skills from a directory.
type Agent struct {
	Name string
	// user is the user-level skills dir, "" when it needs an unset HOME.
	user func(Paths) string
	// project is the project-level skills dir, relative to the current dir.
	project string
}

// Agents are the supported agents, in the order `all` uses them.
var Agents = []Agent{
	{Name: "claude", user: func(p Paths) string { return home(p, ".claude", "skills") }, project: ".claude/skills"},
	{Name: "opencode", user: func(p Paths) string {
		if p.XDGConfig != "" {
			return filepath.Join(p.XDGConfig, "opencode", "skills")
		}
		return home(p, ".config", "opencode", "skills")
	}, project: ".opencode/skills"},
	{Name: "grok", user: func(p Paths) string {
		if p.GrokHome != "" {
			return filepath.Join(p.GrokHome, "skills")
		}
		return home(p, ".grok", "skills")
	}, project: ".grok/skills"},
	{Name: "pi", user: func(p Paths) string { return home(p, ".pi", "agent", "skills") }, project: ".pi/skills"},
}

// Find returns the agents named by name: one, or every agent for "all".
func Find(name string) ([]Agent, error) {
	if name == "all" {
		return Agents, nil
	}
	for _, a := range Agents {
		if a.Name == name {
			return []Agent{a}, nil
		}
	}
	return nil, fmt.Errorf("unknown agent %q: want claude, opencode, grok, pi or all", name)
}

// Dir is the skills dir of a: the project one under p.Cwd when project is
// set, else the user one. The user one needs HOME unless an override is set.
func (a Agent) Dir(p Paths, project bool) (string, error) {
	if project {
		return filepath.Join(p.Cwd, a.project), nil
	}
	d := a.user(p)
	if d == "" {
		return "", fmt.Errorf("no user skills dir for %s: $HOME is not set (use -project)", a.Name)
	}
	return d, nil
}
