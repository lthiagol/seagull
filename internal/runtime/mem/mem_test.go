package mem

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// logsRuntime deploys one service "web" of project "lg" into a fresh mock.
func logsRuntime(t *testing.T) *Runtime {
	t.Helper()
	rt := New()
	app := model.App{Name: "lg"}
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "nginx:1.27-alpine"}}}
	if err := rt.Up(context.Background(), app, proj, ""); err != nil {
		t.Fatalf("up: %v", err)
	}
	return rt
}

// TestLogsSynthesisedAndAppended: a fresh container has its three synthetic
// lines, appended lines follow them, and tail keeps the newest.
func TestLogsSynthesisedAndAppended(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()

	lines, err := rt.Logs(ctx, "lg", "lg-web-1", 0)
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if len(lines) != 3 || lines[0].Text != "starting lg-web-1" || lines[2].Stream != "stderr" {
		t.Fatalf("synthetic lines = %+v", lines)
	}

	rt.AppendLog("lg-web-1", model.LogLine{Stream: "stdout", Text: "GET / 200"})
	lines, _ = rt.Logs(ctx, "lg", "lg-web-1", 0)
	if len(lines) != 4 || lines[3].Text != "GET / 200" {
		t.Fatalf("after append = %+v", lines)
	}

	lines, _ = rt.Logs(ctx, "lg", "lg-web-1", 2)
	if len(lines) != 2 || lines[1].Text != "GET / 200" {
		t.Fatalf("tail 2 = %+v, want the newest two", lines)
	}
}

// TestLogsRefusesOtherProjectAndMissing: a container is read only inside its
// own project, and a name that is not there is an error.
func TestLogsRefusesOtherProjectAndMissing(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()
	if _, err := rt.Logs(ctx, "other", "lg-web-1", 0); err == nil {
		t.Error("container of project lg read under project other")
	}
	if _, err := rt.Logs(ctx, "lg", "lg-nope-1", 0); err == nil {
		t.Error("missing container read without error")
	}
}

// TestLogsTailClamped: a read of tail 0 is the default 200 lines, and no read
// returns more than the maximum, however large its tail.
func TestLogsTailClamped(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()
	for i := 0; i < 1500; i++ {
		rt.AppendLog("lg-web-1", model.LogLine{Stream: "stdout", Text: fmt.Sprint("line ", i)})
	}
	lines, _ := rt.Logs(ctx, "lg", "lg-web-1", 0)
	if len(lines) != 200 || lines[199].Text != "line 1499" {
		t.Fatalf("tail 0: %d lines, last %q; want the newest 200", len(lines), lines[len(lines)-1].Text)
	}
	lines, _ = rt.Logs(ctx, "lg", "lg-web-1", 5000)
	if len(lines) != 1000 {
		t.Fatalf("tail 5000: %d lines, want the 1000 maximum", len(lines))
	}
}

// TestInspectImage: a container's image gets stable synthetic metadata,
// Images overrides it, and a container outside the project is an error.
func TestInspectImage(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()

	a, err := rt.InspectImage(ctx, "lg", "lg-web-1")
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	b, _ := rt.InspectImage(ctx, "lg", "lg-web-1")
	if a.ID == "" || a.Digest == "" || a.Created.IsZero() || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatalf("synthetic info %+v (again %+v)", a, b)
	}
	if want := "nginx@sha256:"; a.Digest[:len(want)] != want {
		t.Errorf("digest = %q, want the repo without its tag", a.Digest)
	}
	if _, err := rt.InspectImage(ctx, "other", "lg-web-1"); err == nil {
		t.Error("a container of another project was inspected")
	}
	if _, err := rt.InspectImage(ctx, "lg", "lg-nope-1"); err == nil {
		t.Error("a missing container was inspected")
	}
	rt.Images = map[string]model.ImageInfo{"nginx:1.27-alpine": {ID: "sha256:x"}}
	if got, err := rt.InspectImage(ctx, "lg", "lg-web-1"); err != nil || got.ID != "sha256:x" {
		t.Errorf("override = %+v, %v", got, err)
	}
}

// TestAllBindsSkipsNamedVolumes: only bind mounts are listed; a named volume
// has no path, so it is not a checkout's.
func TestAllBindsSkipsNamedVolumes(t *testing.T) {
	rt := New()
	app := model.App{Name: "web", Host: "mock"}
	cp := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Image: "busybox:1.37", Volumes: []string{"data:/data", "/srv/a:/a:ro"}},
	}}
	if err := rt.Up(context.Background(), app, cp, "/x/docker-compose.yml"); err != nil {
		t.Fatalf("up: %v", err)
	}
	binds, err := rt.AllBinds(context.Background())
	if err != nil {
		t.Fatalf("binds: %v", err)
	}
	if len(binds) != 1 || binds[0].Source != "/srv/a" || binds[0].Project != "web" {
		t.Fatalf("binds = %+v, want only /srv/a of web", binds)
	}
}

// TestNetworkKeepsItsDate: a second up does not make the project's network again.
func TestNetworkKeepsItsDate(t *testing.T) {
	ctx := context.Background()
	rt := New()
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "nginx:1.27-alpine"}}}
	var made []time.Time
	for range 2 {
		if err := rt.Up(ctx, model.App{Name: "shop"}, proj, ""); err != nil {
			t.Fatal(err)
		}
		inv, err := rt.Inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range inv.Networks {
			if n.Name == "shop_default" {
				made = append(made, n.Created)
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if len(made) != 2 || made[0].IsZero() || !made[0].Equal(made[1]) {
		t.Errorf("the network was made at %v", made)
	}
}

// TestInventoryClassifiesNothingAndLinksUsage: the mock lists its containers
// of every project and a standalone one, the images they run, the volumes
// they mount and the networks they attach to; usage is linked the same way
// the docker runtime links it, and the builtin networks are never unused.
func TestInventoryClassifiesNothingAndLinksUsage(t *testing.T) {
	ctx := context.Background()
	rt := New()
	shop := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Image: "nginx:1.27-alpine", Volumes: []string{"data:/var/lib/data", "/srv/site:/site:ro"}},
	}}
	if err := rt.Up(ctx, model.App{Name: "shop"}, shop, ""); err != nil {
		t.Fatalf("up shop: %v", err)
	}
	api := &model.ComposeProject{Services: map[string]model.Service{"app": {Image: "busybox:1.37"}}}
	if err := rt.Up(ctx, model.App{Name: "api"}, api, ""); err != nil {
		t.Fatalf("up api: %v", err)
	}
	rt.AddContainer(model.Container{Name: "loose", Image: "busybox:1.37",
		Env: map[string]string{"TOKEN": "hunter2"}, Labels: map[string]string{"note": "x"}})
	rt.AddVolume(model.Volume{Name: "old_data", Project: "old", Driver: "local"})

	inv, err := rt.Inventory(ctx)
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	ctr := map[string]model.InvContainer{}
	for _, c := range inv.Containers {
		ctr[c.Name] = c
	}
	if len(inv.Containers) != 3 {
		t.Fatalf("containers = %d, want 3 (two projects and one standalone)", len(inv.Containers))
	}
	if web := ctr["shop-web-1"]; web.Project != "shop" || web.Service != "web" ||
		fmt.Sprint(web.Volumes) != "[bind:/site shop_data]" || fmt.Sprint(web.Networks) != "[shop_default]" {
		t.Errorf("shop-web-1 = %+v", web)
	}
	if loose := ctr["loose"]; loose.Project != "" || len(loose.Networks) != 0 || len(loose.Volumes) != 0 {
		t.Errorf("standalone loose = %+v, want no project, network or volume", loose)
	}

	img := map[string]model.InvImage{}
	for _, i := range inv.Images {
		img[i.Tags[0]] = i
	}
	if busy := img["busybox:1.37"]; fmt.Sprint(busy.UsedBy) != "[api-app-1 loose]" || busy.Unused {
		t.Errorf("busybox image = %+v, want used by api-app-1 and loose", busy)
	}
	if nginx := img["nginx:1.27-alpine"]; fmt.Sprint(nginx.UsedBy) != "[shop-web-1]" || nginx.Unused {
		t.Errorf("nginx image = %+v, want used by shop-web-1", nginx)
	}

	vol := map[string]model.InvVolume{}
	for _, v := range inv.Volumes {
		vol[v.Name] = v
	}
	if data := vol["shop_data"]; data.Project != "shop" || fmt.Sprint(data.UsedBy) != "[shop-web-1]" || data.Unused || data.Size != -1 {
		t.Errorf("shop_data volume = %+v", data)
	}
	if old := vol["old_data"]; !old.Unused || len(old.UsedBy) != 0 || old.Project != "old" {
		t.Errorf("old_data volume = %+v, want unused", old)
	}
	if len(inv.Volumes) != 2 {
		t.Errorf("volumes = %+v, want shop_data and old_data only (a bind is not a volume)", inv.Volumes)
	}

	net := map[string]model.InvNetwork{}
	for _, n := range inv.Networks {
		net[n.Name] = n
	}
	if sn := net["shop_default"]; fmt.Sprint(sn.UsedBy) != "[shop-web-1]" || sn.Unused {
		t.Errorf("shop_default = %+v", sn)
	}
	if an := net["api_default"]; fmt.Sprint(an.UsedBy) != "[api-app-1]" || an.Unused {
		t.Errorf("api_default = %+v", an)
	}
	for _, v := range inv.Volumes {
		if v.Created.IsZero() || v.Created.After(time.Now()) {
			t.Errorf("volume %s made at %v", v.Name, v.Created)
		}
	}
	for _, n := range inv.Networks {
		if n.Created.IsZero() || n.Created.After(time.Now()) {
			t.Errorf("network %s made at %v", n.Name, n.Created)
		}
	}
	for _, name := range []string{"bridge", "host", "none"} {
		if n := net[name]; !n.Builtin || n.Unused {
			t.Errorf("builtin network %s = %+v, want builtin and never unused", name, n)
		}
	}
}

// TestContainerLogsByIDAcrossProjects: a compose container and a standalone
// one are both read by ID (or name), whatever project they belong to; a
// container the host lacks is model.ErrNoContainer.
func TestContainerLogsByIDAcrossProjects(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()
	rt.AddContainer(model.Container{ID: "loose1", Name: "loose", Image: "busybox:1.37", State: "running"})
	rt.AppendLog("loose", model.LogLine{Stream: "stdout", Text: "standalone line"})
	composed, err := rt.ListContainers(ctx, "lg")
	if err != nil || len(composed) != 1 {
		t.Fatalf("list lg: %v, %+v", err, composed)
	}

	lines, err := rt.ContainerLogs(ctx, composed[0].ID, 0)
	if err != nil {
		t.Fatalf("compose container by ID: %v", err)
	}
	if len(lines) != 3 || lines[0].Text != "starting lg-web-1" {
		t.Errorf("compose lines = %+v, want its three synthetic lines", lines)
	}
	lines, err = rt.ContainerLogs(ctx, "loose1", 0)
	if err != nil || len(lines) != 4 || lines[3].Text != "standalone line" {
		t.Errorf("standalone by ID: lines %+v, err %v; want the appended line last", lines, err)
	}
	if _, err := rt.ContainerLogs(ctx, "loose", 0); err != nil {
		t.Errorf("standalone by name: %v", err)
	}
	if _, err := rt.ContainerLogs(ctx, "nope", 0); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("missing: err = %v, want ErrNoContainer", err)
	}
}

// TestContainerStatsRunningAndStopped: a running container has the fixed
// sample, a paused one too, and a stopped one is model.ErrNotRunning.
func TestContainerStatsRunningAndStopped(t *testing.T) {
	rt := logsRuntime(t)
	ctx := context.Background()
	rt.AddContainer(model.Container{ID: "run1", Name: "run", State: "running"})
	rt.AddContainer(model.Container{ID: "pause1", Name: "paused", State: "paused"})
	rt.AddContainer(model.Container{ID: "stop1", Name: "stopped", State: "exited"})

	st, err := rt.ContainerStats(ctx, "run1")
	if err != nil {
		t.Fatalf("running: %v", err)
	}
	if st.CPUPercent != 1.5 || st.MemUsage != 64<<20 || st.MemLimit != 512<<20 || st.MemPercent != 12.5 ||
		st.PIDs != 3 || st.NetRx != 4096 || st.NetTx != 2048 || st.BlockRead != 8192 || st.BlockWrite != 0 {
		t.Errorf("sample = %+v, want the fixed one", st)
	}
	if st.At.IsZero() {
		t.Error("sample has no read time")
	}
	if _, err := rt.ContainerStats(ctx, "pause1"); err != nil {
		t.Errorf("paused: %v", err)
	}
	if _, err := rt.ContainerStats(ctx, "stop1"); !errors.Is(err, model.ErrNotRunning) {
		t.Errorf("stopped: err = %v, want ErrNotRunning", err)
	}
	if _, err := rt.ContainerStats(ctx, "nope"); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("missing: err = %v, want ErrNoContainer", err)
	}
}

// Up recreates a container when its compose keys differ from the ones it was
// made from, as compose does. A desired project without keys (unknown) is no
// change, so the container is kept.
func TestUpRecreatesOnSpecChangeOnly(t *testing.T) {
	ctx := context.Background()
	app := model.App{Name: "specs", Host: "test"}
	services := map[string]model.Service{"web": {Image: "busybox:1.37"}}
	r := New()
	first := &model.ComposeProject{Services: services, Specs: map[string]map[string]string{"web": {"image": "a"}}}
	if err := r.Up(ctx, app, first, "/x/compose.yaml"); err != nil {
		t.Fatal(err)
	}
	idOf := func() string {
		live, err := r.ListContainers(ctx, app.Name)
		if err != nil || len(live) != 1 {
			t.Fatalf("live %+v, %v", live, err)
		}
		return live[0].ID
	}
	id := idOf()

	if err := r.Up(ctx, app, &model.ComposeProject{Services: services}, "/x/compose.yaml"); err != nil {
		t.Fatal(err)
	}
	if idOf() != id {
		t.Fatal("unknown desired keys recreated the container")
	}
	if err := r.Up(ctx, app, first, "/x/compose.yaml"); err != nil {
		t.Fatal(err)
	}
	if idOf() != id {
		t.Fatal("unchanged keys recreated the container")
	}

	changed := &model.ComposeProject{Services: services, Specs: map[string]map[string]string{"web": {"image": "b"}}}
	if err := r.Up(ctx, app, changed, "/x/compose.yaml"); err != nil {
		t.Fatal(err)
	}
	if idOf() == id {
		t.Fatal("a changed compose key kept the container")
	}
}

// TestLifecycleRefusals: as docker does, start refuses a paused container and pause one
// that restarts or is paused; their state stays.
func TestLifecycleRefusals(t *testing.T) {
	ctx := context.Background()
	app := model.App{Name: "lg"}
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "nginx:1.27-alpine"}}}
	for _, c := range []struct{ action, state, want string }{
		{"start", "paused", `mem: start: service "web" is paused, unpause it instead`},
		{"pause", "restarting", `mem: pause: service "web" is restarting`},
		{"pause", "paused", `mem: pause: service "web" is already paused`},
	} {
		rt := New()
		rt.AddContainer(model.Container{Name: "lg-web-1", Project: "lg", Service: "web", State: c.state})
		run := rt.Start
		if c.action == "pause" {
			run = rt.Pause
		}
		if err := run(ctx, app, proj, "", []string{"web"}); err == nil || err.Error() != c.want {
			t.Errorf("%s with one %s: %v, want %s", c.action, c.state, err, c.want)
		}
		if live, _ := rt.ListContainers(ctx, "lg"); len(live) != 1 || live[0].State != c.state {
			t.Errorf("%s with one %s left %+v", c.action, c.state, live)
		}
	}
}

// TestUpRefusesPaused: as docker does, up refuses a paused container of
// unchanged config and leaves it, but handles the other services. One whose
// config changed is recreated.
func TestUpRefusesPaused(t *testing.T) {
	ctx := context.Background()
	app := model.App{Name: "lg"}
	proj := &model.ComposeProject{Services: map[string]model.Service{"a": {Image: "busybox:1.37"}, "b": {Image: "busybox:1.37"}}}
	rt := New()
	states := func() string {
		live, _ := rt.ListContainers(ctx, "lg")
		var out []string
		for _, c := range live {
			out = append(out, c.Service+" "+c.State)
		}
		return strings.Join(out, ", ")
	}
	if err := rt.Up(ctx, app, proj, ""); err != nil {
		t.Fatal(err)
	}
	if err := rt.Pause(ctx, app, proj, "", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Stop(ctx, app, proj, "", []string{"b"}); err != nil {
		t.Fatal(err)
	}
	const want = `mem: up: service "a" is paused, unpause it instead`
	if err := rt.Up(ctx, app, proj, ""); err == nil || err.Error() != want {
		t.Fatalf("up: %v, want %s", err, want)
	}
	if got := states(); got != "a paused, b running" {
		t.Fatalf("after the refused up: %s", got)
	}
	proj.Services["a"] = model.Service{Image: "busybox:1.38"}
	if err := rt.Up(ctx, app, proj, ""); err != nil {
		t.Fatalf("up of a changed service: %v", err)
	}
	if got := states(); got != "a running, b running" {
		t.Fatalf("after the up of a changed service: %s", got)
	}
}

// A container keeps the code it ended with: a stop and a kill leave what docker
// reports for a signal, a second stop changes nothing, and a new run clears it.
func TestExitCodes(t *testing.T) {
	ctx := context.Background()
	rt := New()
	app := model.App{Name: "a"}
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "nginx:1"}}}
	up := func() error { return rt.Up(ctx, app, proj, "") }
	do := func(f func(context.Context, model.App, *model.ComposeProject, string, []string) error) func() error {
		return func() error { return f(ctx, app, proj, "", []string{"web"}) }
	}
	end := func(code int) func() error { return func() error { return rt.EndContainer("a", "web", code) } }
	for i, step := range []struct {
		do    func() error
		state string
		code  int
	}{
		{up, "running", 0}, {do(rt.Stop), "exited", 143}, {up, "running", 0},
		{func() error { return rt.KillContainer(ctx, "a", "web") }, "exited", 137}, {do(rt.Start), "running", 0},
		{end(3), "exited", 3}, {do(rt.Stop), "exited", 3}, {do(rt.Restart), "running", 0}, {end(0), "exited", 0},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		live, err := rt.ListContainers(ctx, "a")
		if err != nil || len(live) != 1 || live[0].State != step.state || live[0].ExitCode != step.code {
			t.Errorf("step %d: %+v, %v; want %s with code %d", i, live, err, step.state, step.code)
		}
	}
	if err := rt.EndContainer("a", "none", 0); err == nil {
		t.Error("ending a container that does not exist worked")
	}
}

// The networks and volumes of the mock are those its inventory shows with a
// project: a network made outside compose, an external one and a bind are none.
func TestAllNetworksAndVolumes(t *testing.T) {
	ctx := context.Background()
	rt := New()
	proj := &model.ComposeProject{
		Services: map[string]model.Service{"web": {Image: "nginx:1", Networks: []string{"back", "edge"},
			Volumes: []string{"data:/data", "shared:/shared", "/srv/site:/site:ro"}}},
		Networks: map[string]model.NetworkSpec{"edge": {External: true, RealName: "proxy"}},
		Volumes:  map[string]model.VolumeSpec{"shared": {External: true}},
	}
	if err := rt.Up(ctx, model.App{Name: "shop"}, proj, ""); err != nil {
		t.Fatal(err)
	}
	rt.AddContainer(model.Container{Name: "loose", Image: "busybox:1", Networks: []string{"own"}, Volumes: []string{"own:/own"}})
	rt.AddVolume(model.Volume{Name: "old_data", Project: "old"})
	rt.AddVolume(model.Volume{Name: "bare"})
	check := func(when, wantNets, wantVols string) {
		t.Helper()
		nets, err := rt.AllNetworks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vols, err := rt.AllVolumes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(nets, func(a, b model.Network) int { return strings.Compare(a.Name, b.Name) })
		slices.SortFunc(vols, func(a, b model.Volume) int { return strings.Compare(a.Name, b.Name) })
		if got := fmt.Sprint(nets); got != wantNets {
			t.Errorf("%s: networks %s, want %s", when, got, wantNets)
		}
		if got := fmt.Sprint(vols); got != wantVols {
			t.Errorf("%s: volumes %s, want %s", when, got, wantVols)
		}
	}
	check("up", "[{shop_back shop} {shop_default shop}]", "[{old_data old local} {shop_data shop local}]")
	if err := rt.Down(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	check("down", "[]", "[{old_data old local}]")
}

// A network or volume keeps the project that made it while another project uses
// it as external, whichever came up first, and after that one is gone.
func TestExternalUseKeepsTheOwner(t *testing.T) {
	ctx := context.Background()
	owner := &model.ComposeProject{
		Services: map[string]model.Service{"proxy": {Image: "caddy:2", Networks: []string{"front"}, Volumes: []string{"certs:/certs"}}},
		Networks: map[string]model.NetworkSpec{"front": {RealName: "proxy"}},
		Volumes:  map[string]model.VolumeSpec{"certs": {RealName: "shared"}},
	}
	user := &model.ComposeProject{
		Services: map[string]model.Service{"web": {Image: "nginx:1", Networks: []string{"edge"}, Volumes: []string{"certs:/certs:ro"}}},
		Networks: map[string]model.NetworkSpec{"edge": {External: true, RealName: "proxy"}},
		Volumes:  map[string]model.VolumeSpec{"certs": {External: true, RealName: "shared"}},
	}
	for _, order := range [][]string{{"edge", "shop"}, {"shop", "edge"}} {
		rt := New()
		check := func(when string) {
			t.Helper()
			nets, _ := rt.AllNetworks(ctx)
			vols, _ := rt.AllVolumes(ctx)
			if !slices.ContainsFunc(nets, func(n model.Network) bool { return n.Name == "proxy" && n.Project == "edge" }) {
				t.Errorf("%v, %s: networks %v, want proxy of edge", order, when, nets)
			}
			if !slices.ContainsFunc(vols, func(v model.Volume) bool { return v.Name == "shared" && v.Project == "edge" }) {
				t.Errorf("%v, %s: volumes %v, want shared of edge", order, when, vols)
			}
		}
		for _, name := range order {
			proj := owner
			if name == "shop" {
				proj = user
			}
			if err := rt.Up(ctx, model.App{Name: name}, proj, ""); err != nil {
				t.Fatal(err)
			}
		}
		check("both up")
		if err := rt.Down(ctx, "shop"); err != nil {
			t.Fatal(err)
		}
		check("shop down")
	}
}

// Two projects that both declare a volume as their own: the first one's label stays.
func TestFirstOwnerStays(t *testing.T) {
	ctx := context.Background()
	rt := New()
	for _, name := range []string{"edge", "shop"} {
		proj := &model.ComposeProject{
			Services: map[string]model.Service{"web": {Image: "nginx:1", Volumes: []string{"data:/data"}}},
			Volumes:  map[string]model.VolumeSpec{"data": {RealName: "shared"}},
		}
		if err := rt.Up(ctx, model.App{Name: name}, proj, ""); err != nil {
			t.Fatal(err)
		}
	}
	if vols, err := rt.AllVolumes(ctx); err != nil || len(vols) != 1 || vols[0].Project != "edge" {
		t.Errorf("volumes %v, %v; want shared of edge", vols, err)
	}
}
