package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// mountRuntime is a host that knows the mounts of one container.
type mountRuntime struct {
	*mem.Runtime
	id     string
	mounts []model.Mount
	remote bool
}

func (m mountRuntime) Remote() bool { return m.remote }

func (m mountRuntime) ContainerMounts(_ context.Context, id string) ([]model.Mount, error) {
	if id != m.id {
		return nil, model.ErrNoContainer
	}
	return m.mounts, nil
}

func TestSelfContainerID(t *testing.T) {
	id := strings.Repeat("ab12", 16)
	line := func(root, mount string) string {
		return "812 790 253:0 " + root + " " + mount + " rw,relatime - ext4 /dev/sda1 rw\n"
	}
	for name, tc := range map[string]struct{ in, want string }{
		"default data root": {line("/var/lib/docker/containers/"+id+"/hostname", "/etc/hostname"), id},
		"btrfs subvolume":   {line("/@docker/containers/"+id+"/hostname", "/etc/hostname"), id},
		"after other lines": {line("/", "/") + line("/var/lib/docker/containers/"+id+"/hostname", "/etc/hostname"), id},
		"another mount":     {line("/var/lib/docker/containers/"+id+"/hostname", "/mnt/x"), ""},
		"not a container":   {line("/etc/hostname", "/etc/hostname"), ""},
		"empty":             {"", ""},
	} {
		if got := SelfContainerID(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

// selfMountinfo is /proc/self/mountinfo of container id with these mount points.
func selfMountinfo(id string, points ...string) string {
	out := "1 0 0:1 / / rw - overlay overlay rw\n"
	if id != "" {
		out += "2 1 8:1 /docker/containers/" + id + "/hostname /etc/hostname rw - ext4 /dev/sda1 rw\n"
	}
	for _, p := range points {
		out += "3 1 8:1 /x " + p + " rw - ext4 /dev/sda1 rw\n"
	}
	return out
}

func TestCheckHostPaths(t *testing.T) {
	const repos, drafts = "/data/seagull/state/repos", "/data/seagull/drafts"
	me, you := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	same := model.Mount{Source: "/data/seagull", Destination: "/data/seagull"}
	const ok, refused, unknown = "ok", "refused", "unknown"
	for name, tc := range map[string]struct {
		id     string
		points []string // nil: those of mounts
		mounts []model.Mount
		remote bool
		want   string
	}{
		"same path":           {me, nil, []model.Mount{same}, false, ok},
		"trailing slash":      {me, []string{"/data/seagull"}, []model.Mount{{Source: "/data/seagull/", Destination: "/data/seagull/"}}, false, ok},
		"host submount":       {me, []string{"/data/seagull", "/data/seagull/state"}, []model.Mount{same}, false, ok},
		"other host path":     {me, nil, []model.Mount{{Source: "/volume2/seagull", Destination: "/data/seagull"}}, false, refused},
		"named volume":        {me, nil, []model.Mount{{Source: "/var/lib/docker/volumes/s/_data", Destination: "/data/seagull"}}, false, refused},
		"no mount":            {me, nil, nil, false, refused},
		"drafts not mounted":  {me, nil, []model.Mount{{Source: "/data/seagull/state", Destination: "/data/seagull/state"}}, false, refused},
		"sibling name prefix": {me, nil, []model.Mount{{Source: "/data/sea", Destination: "/data/sea"}}, false, refused},
		"inner mount wins":    {me, nil, []model.Mount{{Source: "/other", Destination: "/data/seagull/state"}, same}, false, refused},
		"other container":     {you, nil, []model.Mount{same}, false, unknown},
		"no own ID":           {"", nil, []model.Mount{same}, false, unknown},
		"remote host only":    {me, nil, []model.Mount{same}, true, unknown},
		// network_mode: container:X gives X's ID, so X's mounts are read.
		"shared network, X without mounts":  {me, []string{"/data/seagull"}, nil, false, unknown},
		"shared network, X with own mounts": {me, []string{"/data/seagull"}, []model.Mount{{Source: "/vpn", Destination: "/data"}}, false, unknown},
	} {
		points := tc.points
		if points == nil {
			for _, m := range tc.mounts {
				points = append(points, m.Destination)
			}
		}
		c := &Controller{runtimes: map[string]runtime.Runtime{
			"h": mountRuntime{Runtime: mem.New(), id: me, mounts: tc.mounts, remote: tc.remote},
		}}
		err := c.CheckHostPaths(context.Background(), selfMountinfo(tc.id, points...), repos, drafts)
		got := ok
		if errors.Is(err, ErrHostPath) {
			got = refused
		} else if err != nil {
			got = unknown
		}
		if got != tc.want {
			t.Errorf("%s: got %s (%v), want %s", name, got, err, tc.want)
		}
		if name == "no mount" && !strings.Contains(err.Error(), "not on a mount") {
			t.Errorf("no mount: %v, want it to say so", err)
		}
	}
}

func TestCheckHostPathsEscapedMountPoint(t *testing.T) {
	me := strings.Repeat("ab", 32)
	m := model.Mount{Source: "/my data", Destination: "/my data"}
	c := &Controller{runtimes: map[string]runtime.Runtime{"h": mountRuntime{Runtime: mem.New(), id: me, mounts: []model.Mount{m}}}}
	if err := c.CheckHostPaths(context.Background(), selfMountinfo(me, `/my\040data`), "/my data/repos"); err != nil {
		t.Error(err)
	}
}
