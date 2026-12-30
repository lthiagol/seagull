package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/lthiagol/seagull/internal/skill"
)

const skillUsage = `usage:
  seagull skill                     print the agent skill (writes nothing)
  seagull skill install AGENT [-project] [-force]
  seagull skill uninstall AGENT [-project]
AGENT is claude, opencode, grok, pi or all.
`

// skillMain is `seagull skill [install|uninstall AGENT] [flags]`: with no
// arguments it prints the skill document to stdout.
func skillMain(args []string) error {
	if len(args) == 0 {
		fmt.Print(skill.Render(version))
		return nil
	}
	switch args[0] {
	case "install":
		return skillInstall(args[1:])
	case "uninstall":
		return skillUninstall(args[1:])
	case "-h", "-help", "--help", "help":
		fmt.Print(skillUsage)
		return nil
	}
	return &exitErr{2, strings.TrimSpace(skillUsage)}
}

// skillArgs splits install/uninstall arguments into the agent name and the
// flags, which may come before or after it; after a "--" nothing is a flag.
func skillArgs(name string, args []string, fs *flag.FlagSet) (string, error) {
	var pos, flags []string
	for i, a := range args {
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
		} else {
			pos = append(pos, a)
		}
	}
	if err := fs.Parse(flags); err != nil {
		return "", err
	}
	if len(pos) != 1 {
		fs.Usage()
		return "", &exitErr{2, fmt.Sprintf("usage: seagull skill %s AGENT [flags], AGENT is claude, opencode, grok, pi or all", name)}
	}
	return pos[0], nil
}

// skillInstall is `seagull skill install AGENT [-project] [-force]`. A failing
// agent does not stop the others; the errors are joined.
func skillInstall(args []string) error {
	fs := flag.NewFlagSet("skill install", flag.ExitOnError)
	project := fs.Bool("project", false, "install into ./.<agent>/skills under the current directory")
	force := fs.Bool("force", false, "replace an existing SKILL.md that seagull generated")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: seagull skill install AGENT [-project] [-force]\n  AGENT is claude, opencode, grok, pi or all\n")
		fs.PrintDefaults()
	}
	name, err := skillArgs("install", args, fs)
	if err != nil {
		return err
	}
	agents, err := skill.Find(name)
	if err != nil {
		return &exitErr{2, err.Error()}
	}
	paths, err := skill.DefaultPaths()
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range agents {
		path, err := skill.Install(a, paths, *project, *force, version)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}
		fmt.Printf("wrote %s\n", path)
	}
	return errors.Join(errs...)
}

// skillUninstall is `seagull skill uninstall AGENT [-project]`: removes only
// the files seagull generated and reports what it skipped.
func skillUninstall(args []string) error {
	fs := flag.NewFlagSet("skill uninstall", flag.ExitOnError)
	project := fs.Bool("project", false, "uninstall from ./.<agent>/skills under the current directory")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: seagull skill uninstall AGENT [-project]\n  AGENT is claude, opencode, grok, pi or all\n")
		fs.PrintDefaults()
	}
	name, err := skillArgs("uninstall", args, fs)
	if err != nil {
		return err
	}
	agents, err := skill.Find(name)
	if err != nil {
		return &exitErr{2, err.Error()}
	}
	paths, err := skill.DefaultPaths()
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range agents {
		path, err := skill.Uninstall(a, paths, *project)
		var skip *skill.Skip
		switch {
		case errors.As(err, &skip):
			fmt.Printf("skipped %s: %s\n", skip.Path, skip.Reason)
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
		default:
			fmt.Printf("removed %s\n", path)
		}
	}
	return errors.Join(errs...)
}
