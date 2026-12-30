package sync

import (
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestDiffForeignWorkingDir: a container deployed from another dir (an old
// tool's checkout) whose volumes moved to seagull's checkout is a bind move,
// said in the reason. Any other working dir, or no change to volumes, keeps
// the generic reason.
func TestDiffForeignWorkingDir(t *testing.T) {
	const composeDir = "/var/lib/seagull/repos/abc"
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Image: "nginx", Restart: "always", Volumes: []string{"./nginx.conf:/etc/nginx/conf.d/default.conf:ro"}},
	}}
	live := func(wd string, vols []string) []model.Container {
		c := model.Container{Name: "hq-web-1", Service: "web", State: "running", Image: "nginx",
			Volumes: vols, RestartPolicy: "always", Labels: map[string]string{}}
		if wd != "" {
			c.Labels[workingDirLabel] = wd
		}
		return []model.Container{c}
	}
	oldBind := []string{"/home/deploy/gitops/repos/web/nginx.conf:/etc/nginx/conf.d/default.conf:ro"}
	cases := []struct {
		name   string
		live   []model.Container
		reason string
	}{
		{
			name:   "foreign working dir and volumes moved",
			live:   live("/home/deploy/gitops/repos/web", oldBind),
			reason: "bind sources move to seagull's checkout (deployed from /home/deploy/gitops/repos/web)",
		},
		{
			name: "foreign working dir, volumes and image changed: both reasons",
			live: []model.Container{{Name: "hq-web-1", Service: "web", State: "running", Image: "nginx:1.26",
				Volumes: oldBind, RestartPolicy: "always", Labels: map[string]string{workingDirLabel: "/home/deploy/gitops/repos/web"}}},
			reason: "image nginx:1.26 != nginx; bind sources move to seagull's checkout (deployed from /home/deploy/gitops/repos/web)",
		},
		{
			name:   "working dir is the compose dir: generic reason",
			live:   live(composeDir, oldBind),
			reason: "volumes changed",
		},
		{
			name:   "working dir equal after cleaning: generic reason",
			live:   live(composeDir+"/", oldBind),
			reason: "volumes changed",
		},
		{
			name:   "no working dir label: generic reason",
			live:   live("", oldBind),
			reason: "volumes changed",
		},
		{
			name: "foreign working dir, only restart policy changed: no special reason",
			live: []model.Container{{Name: "hq-web-1", Service: "web", State: "running", Image: "nginx",
				Volumes: []string{composeDir + "/nginx.conf:/etc/nginx/conf.d/default.conf:ro"}, RestartPolicy: "no",
				Labels: map[string]string{workingDirLabel: "/home/deploy/gitops/repos/web"}}},
			reason: "restart policy changed",
		},
	}
	for _, tc := range cases {
		d := Diff("hq", proj, tc.live, composeDir)
		if len(d.Items) != 1 || d.Items[0].Type != model.DiffUpdate {
			t.Fatalf("%s: items %+v, want one update", tc.name, d.Items)
		}
		if got := d.Items[0].Reason; got != tc.reason {
			t.Errorf("%s: reason %q, want %q", tc.name, got, tc.reason)
		}
	}
}

// TestOtherToolWarnings: one advisory per distinct foreign working dir; none
// for containers seagull or the compose dir made.
func TestOtherToolWarnings(t *testing.T) {
	const composeDir = "/var/lib/seagull/repos/abc"
	with := func(wd string) model.Container {
		return model.Container{Name: "c", Labels: map[string]string{workingDirLabel: wd}}
	}
	got := otherToolWarnings([]model.Container{
		with("/old/b"), with("/old/a"), with("/old/b"), with(composeDir), {Name: "no-label"},
	}, composeDir)
	want := []string{
		"deployed from /old/a, outside seagull's checkout: another tool may still sync this stack; retire it before syncing here",
		"deployed from /old/b, outside seagull's checkout: another tool may still sync this stack; retire it before syncing here",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("otherToolWarnings:\n got %q\nwant %q", got, want)
	}
	if got := otherToolWarnings([]model.Container{with(composeDir)}, composeDir); got != nil && len(got) != 0 {
		t.Errorf("compose dir label: got %q, want none", got)
	}
}
