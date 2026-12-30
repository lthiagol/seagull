package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// now is time.Now (a var for the tests).
var now = time.Now

// Uninstall is `sudo seagull uninstall`: it takes back what setup installed.
// Alone it removes the service, its unit and the binary, and every container
// keeps running. Stacks also takes down the stacks deployed from seagull's
// checkouts, never their volumes. Purge also moves the config,
// the secrets and the state aside, and removes the user.
type Uninstall struct {
	Stacks, Purge bool
}

// Plan lists the commands, in order, from what is on the host now. It reads
// only. An error means nothing may be removed yet.
func (u Uninstall) Plan(ctx context.Context, e *Env) ([]Cmd, error) {
	var cmds []Cmd
	unit, err := present(e.P(UnitPath))
	if err != nil {
		return nil, err
	}
	if unit {
		cmds = append(cmds, cmd("systemctl", "disable", "--now", "seagull"))
	}
	if u.Stacks || u.Purge {
		projects, err := stacks(ctx, e)
		if err != nil {
			return nil, err
		}
		if u.Purge && !u.Stacks && len(projects) > 0 {
			return nil, fmt.Errorf("-purge moves the files these stacks run from: %s; add -stacks to take them down too", strings.Join(projects, ", "))
		}
		for _, p := range projects {
			// From / so compose finds the project by its labels, not by a
			// compose file that happens to be in the current folder.
			cmds = append(cmds, cmd("env", "-C", "/", "docker", "compose", "-p", p, "down"))
		}
	}
	if unit {
		cmds = append(cmds, cmd("rm", "-f", e.P(UnitPath)), cmd("systemctl", "daemon-reload"))
	}
	if u.Purge {
		for _, d := range []string{ConfigDir, StateDir} {
			ok, err := present(e.P(d))
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			// Moved, not deleted: the secrets are not in git, and an app's ./
			// binds keep its data inside the checkout. Root's alone, as the uid
			// of the removed user can be given to another one.
			aside := e.P(d) + ".removed-" + now().Format("20060102-150405")
			cmds = append(cmds, cmd("chown", "root:root", e.P(d)), cmd("chmod", "0700", e.P(d)), cmd("mv", "-T", e.P(d), aside))
		}
		if _, err := e.run(ctx, cmd("getent", "passwd", "seagull")); err == nil {
			cmds = append(cmds, cmd("userdel", "seagull"))
		}
		if _, err := e.run(ctx, cmd("getent", "group", "seagull")); err == nil {
			cmds = append(cmds, cmd("groupdel", "seagull"))
		}
	}
	// Last, so that a failure above can be retried with it.
	bin, err := present(e.P(BinPath))
	if err != nil {
		return nil, err
	}
	if bin {
		cmds = append(cmds, cmd("rm", "-f", e.P(BinPath)))
	}
	return cmds, nil
}

// Kept says what stays on the host.
func (u Uninstall) Kept() string {
	var kept []string
	if u.Stacks {
		kept = append(kept, "every docker volume and image", "stacks seagull did not deploy, or deployed to another host")
	} else {
		kept = append(kept, "every container, still running")
	}
	if u.Purge {
		kept = append(kept, "the config, secrets and state, moved to "+ConfigDir+".removed-* and "+StateDir+".removed-* (delete them when you are sure)")
	} else {
		kept = append(kept, ConfigDir+" with its secrets", StateDir)
	}
	return "kept: " + strings.Join(append(kept, "/srv/seagull"), "; ")
}

// Run stops the service and removes the rest, as planned from what is there
// once it is stopped: a deploy may have been running until then. It stops at the
// first failure, and running it again carries on.
func (u Uninstall) Run(ctx context.Context, e *Env, w io.Writer) error {
	cmds, err := u.Plan(ctx, e)
	if err != nil {
		return err
	}
	if len(cmds) > 0 && cmds[0].Name == "systemctl" {
		if err := runShown(ctx, e, w, cmds[0]); err != nil {
			return err
		}
		if cmds, err = u.Plan(ctx, e); err != nil {
			return err
		}
		cmds = cmds[1:]
	}
	for _, c := range cmds {
		if c.Name == "groupdel" { // userdel may have removed it
			if _, err := e.run(ctx, cmd("getent", "group", "seagull")); err != nil {
				continue
			}
		}
		if err := runShown(ctx, e, w, c); err != nil {
			return err
		}
	}
	return nil
}

func runShown(ctx context.Context, e *Env, w io.Writer, c Cmd) error {
	out, err := e.run(ctx, c)
	if err != nil {
		fmt.Fprintf(w, "✗ %s\n", c)
		if out != "" {
			fmt.Fprint(w, indent(out, "    "))
		}
		return fmt.Errorf("%s: %w", c, err)
	}
	fmt.Fprintf(w, "✓ %s\n", c)
	return nil
}

func present(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// stacks lists, sorted, the compose projects on this host's docker that run
// from seagull's checkouts, as apps, drafts and previews do. A project that also has containers from
// elsewhere is an error: `down` would remove those too.
func stacks(ctx context.Context, e *Env) ([]string, error) {
	out, err := e.run(ctx, cmd("docker", "ps", "-a", "--filter", "label=com.docker.compose.project", "--format",
		`{{.Label "com.docker.compose.project"}}`+"\t"+`{{.Label "com.docker.compose.project.working_dir"}}`))
	if err != nil {
		return nil, fmt.Errorf("list the stacks: %w: %s", err, strings.TrimSpace(out))
	}
	ours, others := map[string]bool{}, map[string]string{}
	for _, ln := range strings.Split(out, "\n") {
		p, dir, ok := strings.Cut(strings.TrimRight(ln, "\r"), "\t")
		if !ok || p == "" {
			continue
		}
		if under(dir, e.P(StateDir+"/repos")) {
			ours[p] = true
		} else {
			others[p] = dir
		}
	}
	var names []string
	for p := range ours {
		if dir, mixed := others[p]; mixed {
			return nil, fmt.Errorf("project %s also has containers deployed from %q: take it down by hand first", p, dir)
		}
		names = append(names, p)
	}
	slices.Sort(names)
	return names, nil
}

func under(p, dir string) bool {
	return strings.HasPrefix(filepath.Clean(p), filepath.Clean(dir)+"/")
}
