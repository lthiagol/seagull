package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// ErrHostPath is a folder of a containerized seagull that the host has at
// another path, or not at all.
var ErrHostPath = errors.New("folder does not have the same path on the host")

var containerHostname = regexp.MustCompile(`/containers/([0-9a-f]{64})/hostname$`)

// SelfContainerID is the ID of the container this process runs in, from the
// text of /proc/self/mountinfo: docker mounts /etc/hostname from its folder
// for the container. "" when there is none. The hostname itself is no use, as
// a compose file may set it.
func SelfContainerID(mountinfo string) string {
	for line := range strings.Lines(mountinfo) {
		// ID, parent, major:minor, root (the source), mount point, ...
		f := strings.Fields(line)
		if len(f) < 5 || f[4] != "/etc/hostname" {
			continue
		}
		if m := containerHostname.FindStringSubmatch(f[3]); m != nil {
			return m[1]
		}
	}
	return ""
}

// CheckHostPaths checks that each dir of the container this process runs in is
// mounted from the same path on the host. Compose runs in this container but
// docker resolves bind sources on the host, so ./ binds of a checkout only
// work then. mountinfo is the text of /proc/self/mountinfo. A confirmed
// mismatch wraps ErrHostPath; any other error means it could not tell.
func (c *Controller) CheckHostPaths(ctx context.Context, mountinfo string, dirs ...string) error {
	id := SelfContainerID(mountinfo)
	if id == "" {
		return errors.New("own container ID not found")
	}
	mounts, err := c.localMounts(ctx, id)
	if err != nil {
		return err
	}
	points := mountPoints(mountinfo)
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		dest, host := hostPath(mounts, abs)
		// A container that shares another's network also gets its
		// /etc/hostname, so the ID can be the other's. Its mounts then differ.
		if inner := innermost(points, abs); dest == "" && inner != "/" || dest != "" && !slices.Contains(points, dest) {
			return fmt.Errorf("container %.12s is not this one: its mounts differ", id)
		}
		if dest == "" {
			return fmt.Errorf("%w: %s is not on a mount and would be lost with the container; mount its folder at the same path on both sides", ErrHostPath, abs)
		}
		if host != abs {
			return fmt.Errorf("%w: %s is %s there; mount its folder at the same path on both sides", ErrHostPath, abs, host)
		}
	}
	return nil
}

// OnMount reports whether path is on a mount of this container, by the text of
// /proc/self/mountinfo, rather than on the container's own filesystem.
func OnMount(mountinfo, path string) bool {
	in := innermost(mountPoints(mountinfo), path)
	return in != "" && in != "/"
}

// localMounts reads the mounts of container id from the first host on this
// machine that has it.
func (c *Controller) localMounts(ctx context.Context, id string) ([]model.Mount, error) {
	c.mu.Lock()
	var local []runtime.MountInspector
	for _, rt := range c.runtimes {
		if r, ok := rt.(runtime.Remote); ok && r.Remote() {
			continue
		}
		if mi, ok := rt.(runtime.MountInspector); ok {
			local = append(local, mi)
		}
	}
	c.mu.Unlock()
	err := errors.New("no docker host on this machine")
	for _, mi := range local {
		mounts, merr := mi.ContainerMounts(ctx, id)
		if merr == nil {
			return mounts, nil
		}
		err = merr
	}
	return nil, err
}

// hostPath maps an absolute path in a container to the host through the
// innermost mount that holds it. dest is that mount's place in the container,
// "" when no mount holds the path.
func hostPath(mounts []model.Mount, path string) (dest, host string) {
	var dests []string
	for _, m := range mounts {
		dests = append(dests, filepath.Clean(m.Destination))
	}
	dest = innermost(dests, path)
	for i, d := range dests {
		if d == dest {
			rel, _ := filepath.Rel(d, path) // d holds path
			return dest, filepath.Join(mounts[i].Source, rel)
		}
	}
	return "", ""
}

// innermost is the longest of dirs that is path or a parent of it, "" when
// none is.
func innermost(dirs []string, path string) string {
	best := ""
	for _, d := range dirs {
		if rel, err := filepath.Rel(d, path); err == nil && filepath.IsLocal(rel) && len(d) > len(best) {
			best = d
		}
	}
	return best
}

// mountPoints lists the mount points in the text of /proc/self/mountinfo,
// which writes a space, tab, newline or backslash in a path as an octal escape.
func mountPoints(mountinfo string) []string {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out []string
	for line := range strings.Lines(mountinfo) {
		if f := strings.Fields(line); len(f) >= 5 {
			out = append(out, unescape.Replace(f[4]))
		}
	}
	return out
}
