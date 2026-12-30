package scenarios

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/docker"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// recordedFixture is the app whose answers are recorded: its compose project,
// the directory it was deployed from and its first host port. The checks take
// every name and path from it, so they hold on a recording and on a live app.
type recordedFixture struct {
	project, dir string
	port         int
	// sizeOptional: a live daemon with big volumes may take too long to size
	// them, and the inventory then leaves every size unknown.
	sizeOptional bool
	// noMemory: the daemon does not account for memory (rootless without cgroup
	// delegation, as on the CI runner), so its stats have none.
	noMemory bool
}

// recordedPorts is the number of consecutive host ports the fixture binds.
const recordedPorts = 5

// recordedFiles are written next to the compose file.
var recordedFiles = map[string]string{"bind.txt": "bind\n", "app.conf": "conf\n", "token.txt": "token\n"}

// compose is one service per group of things the diff engine reads. SIGKILL
// and init only make the containers stop at once.
func (f recordedFixture) compose() string {
	return fmt.Sprintf(`services:
  web:
    image: nginx:1.27-alpine
    ports:
      - "127.0.0.1:%d:80"
      - "%d-%d:81-82"
      - "%d:83/udp"
    environment:
      FOO: bar
      EMPTY: ""
    labels:
      orc.recorded: "yes"
      orc.empty: ""
    restart: on-failure:3
    healthcheck:
      test: ["CMD", "true"]
      interval: 1s
    networks:
      front:
        aliases: [www]
      back: {}
  db:
    image: busybox:1.37
    entrypoint: ["sh", "-c"]
    command: ["echo out; echo err >&2; exec sleep infinity"]
    restart: unless-stopped
    stop_signal: SIGKILL
    networks: [back]
    volumes:
      - data:/data
      - ./bind.txt:/etc/bind.txt:ro
      - type: tmpfs
        target: /scratch
    tmpfs: [/run/scratch]
    configs:
      - source: app
        target: /etc/app.conf
    secrets: [token]
  workers:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    init: true
    deploy:
      replicas: 2
  job:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    stop_signal: SIGKILL
    ports:
      - "127.0.0.1:%d:80"
volumes:
  data: {}
networks:
  front: {}
  back: {}
configs:
  app:
    file: ./app.conf
secrets:
  token:
    file: ./token.txt
`, f.port, f.port+1, f.port+2, f.port+3, f.port+4)
}

func (f recordedFixture) app() model.App { return model.App{Name: f.project, Host: "test"} }

func (f recordedFixture) composePath() string { return filepath.Join(f.dir, "compose.yml") }

// oneoff is the name of the `docker compose run` container.
func (f recordedFixture) oneoff() string { return f.project + "-oneoff" }

func (f recordedFixture) proj(t *testing.T) *model.ComposeProject {
	t.Helper()
	proj, err := manifest.ParseCompose([]byte(f.compose()), f.project)
	must(t, err)
	return proj
}

// checkRecorded checks what rt reads of the fixture, which runs on the daemon
// behind it: the recorded one or a live one. Other projects on a live host are
// left out.
func checkRecorded(t *testing.T, rt *docker.Runtime, f recordedFixture) {
	ctx := context.Background()
	live, err := rt.ListContainers(ctx, f.project)
	must(t, err)
	byName := map[string]model.Container{}
	for _, c := range live {
		byName[c.Name] = c
	}
	db := byName[f.project+"-db-1"]

	t.Run("containers", func(t *testing.T) {
		var got []string
		for _, c := range live {
			got = append(got, strings.TrimSpace(strings.TrimPrefix(c.Name, f.project)+" "+c.State+" "+c.Health))
			if c.StartedAt.IsZero() {
				t.Errorf("%s has no start time", c.Name)
			}
			want := 0
			if c.Service == "job" { // its stop signal is SIGKILL
				want = 137
			}
			if c.ExitCode != want {
				t.Errorf("%s has exit code %d, want %d", c.Name, c.ExitCode, want)
			}
		}
		// The one-off container is not listed.
		wantEqual(t, "containers", got, []string{"-db-1 running", "-job-1 exited",
			"-web-1 running healthy", "-workers-1 running", "-workers-2 running"})
	})

	t.Run("no-drift", func(t *testing.T) {
		d := sync.Diff(f.project, f.proj(t), live, f.dir)
		var got []string
		for _, i := range d.Items {
			got = append(got, fmt.Sprintf("%s %s %s: %s", i.Service, i.Container, i.Type, i.Reason))
		}
		// deploy.replicas is not read: the diff wants one container per
		// service, so the second worker compose made is reported.
		wantEqual(t, "diff", got, []string{
			fmt.Sprintf("job %s-job-1 Start: container is exited, want running", f.project),
			fmt.Sprintf("workers %s-workers-2 Remove: extra replica", f.project),
		})
	})

	t.Run("mem-agrees", func(t *testing.T) { checkMemAgrees(t, f, maps.Clone(byName)) })

	t.Run("networks", func(t *testing.T) {
		want := []model.Network{{Name: f.project + "_back", Project: f.project},
			{Name: f.project + "_default", Project: f.project}, {Name: f.project + "_front", Project: f.project}}
		got, err := rt.ListNetworks(ctx, f.project)
		must(t, err)
		wantEqual(t, "ListNetworks", got, want)
		all, err := rt.AllNetworks(ctx)
		must(t, err)
		wantEqual(t, "AllNetworks", slices.DeleteFunc(all, func(n model.Network) bool { return n.Project != f.project }), want)
		for name, want := range map[string]bool{f.project + "_front": true, f.project + "_none": false} {
			got, err := rt.HasNetwork(ctx, name)
			must(t, err)
			wantEqual(t, "HasNetwork "+name, got, want)
		}
	})

	t.Run("volumes", func(t *testing.T) {
		all, err := rt.AllVolumes(ctx)
		must(t, err)
		wantEqual(t, "AllVolumes", slices.DeleteFunc(all, func(v model.Volume) bool { return v.Project != f.project }),
			[]model.Volume{{Name: f.project + "_data", Project: f.project, Driver: "local"}})
	})

	t.Run("mounts", func(t *testing.T) {
		binds, err := rt.AllBinds(ctx)
		must(t, err)
		var got []string
		for _, b := range binds {
			if b.Project == f.project {
				got = append(got, b.Container+" "+b.Source)
			}
		}
		slices.Sort(got)
		wantEqual(t, "AllBinds", got, []string{db.Name + " " + f.dir + "/app.conf",
			db.Name + " " + f.dir + "/bind.txt", db.Name + " " + f.dir + "/token.txt"})

		mounts, err := rt.ContainerMounts(ctx, db.ID)
		must(t, err)
		got = nil
		for _, m := range mounts {
			if m.Destination == "/data" { // where the daemon keeps volumes is its own business
				m.Source = filepath.Base(filepath.Dir(m.Source)) + "/" + filepath.Base(m.Source)
			}
			got = append(got, m.Destination+" "+m.Source)
		}
		slices.Sort(got)
		wantEqual(t, "ContainerMounts", got, []string{"/data " + f.project + "_data/_data",
			"/etc/app.conf " + f.dir + "/app.conf", "/etc/bind.txt " + f.dir + "/bind.txt",
			"/run/secrets/token " + f.dir + "/token.txt", "/scratch "})
		if _, err := rt.ContainerMounts(ctx, "orc-no-such"); !errors.Is(err, model.ErrNoContainer) {
			t.Errorf("mounts of a missing container: %v, want ErrNoContainer", err)
		}
	})

	t.Run("inventory", func(t *testing.T) { checkRecordedInventory(t, rt, f) })

	t.Run("image", func(t *testing.T) {
		img, err := rt.InspectImage(ctx, f.project, f.project+"-web-1")
		must(t, err)
		wantEqual(t, "entrypoint", img.Entrypoint, []string{"/docker-entrypoint.sh"})
		wantEqual(t, "cmd", img.Cmd, []string{"nginx", "-g", "daemon off;"})
		wantEqual(t, "exposed ports", img.ExposedPorts, []string{"80/tcp"})
		if !slices.Contains(img.EnvNames, "NGINX_VERSION") || !strings.HasPrefix(img.Digest, "nginx@sha256:") ||
			!strings.HasPrefix(img.ID, "sha256:") || img.Size == 0 || img.Created.IsZero() {
			t.Errorf("image = %+v", img)
		}
		if _, err := rt.InspectImage(ctx, f.project+"-other", f.project+"-web-1"); err == nil {
			t.Error("the image of another project's container was read")
		}
	})

	t.Run("logs", func(t *testing.T) {
		byProject, err := rt.Logs(ctx, f.project, db.Name, 0)
		must(t, err)
		byID, err := rt.ContainerLogs(ctx, db.ID, 10)
		must(t, err)
		for name, lines := range map[string][]model.LogLine{"Logs": byProject, "ContainerLogs": byID} {
			var got []string
			for _, l := range lines {
				got = append(got, l.Stream+" "+l.Text)
				if l.Time.IsZero() {
					t.Errorf("%s: line %q has no time", name, l.Text)
				}
			}
			slices.Sort(got) // the two streams race
			wantEqual(t, name, got, []string{"stderr err", "stdout out"})
		}
		if _, err := rt.ContainerLogs(ctx, "orc-no-such", 10); !errors.Is(err, model.ErrNoContainer) {
			t.Errorf("logs of a missing container: %v, want ErrNoContainer", err)
		}
	})

	t.Run("stats", func(t *testing.T) {
		s, err := rt.ContainerStats(ctx, byName[f.project+"-web-1"].ID)
		must(t, err)
		memory := s.MemUsage > 0 && s.MemLimit > s.MemUsage && s.MemPercent > 0 && s.MemPercent < 100
		if s.At.IsZero() || s.PIDs == 0 || !memory && !f.noMemory {
			t.Errorf("stats = %+v", s)
		}
		if _, err := rt.ContainerStats(ctx, byName[f.project+"-job-1"].ID); !errors.Is(err, model.ErrNotRunning) {
			t.Errorf("stats of a stopped container: %v, want ErrNotRunning", err)
		}
	})
}

// checkRecordedInventory: the Docker view lists every container of the
// project, the one-off too, and links images, volumes and networks to them.
func checkRecordedInventory(t *testing.T, rt *docker.Runtime, f recordedFixture) {
	inv, err := rt.Inventory(context.Background())
	must(t, err)
	p := f.project
	// The volume sizes are read in the background: a later read has them.
	unsized := func(v model.InvVolume) bool { return v.Project == p && v.Size < 0 }
	for deadline := time.Now().Add(10 * time.Second); !f.sizeOptional && slices.ContainsFunc(inv.Volumes, unsized) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		inv, err = rt.Inventory(context.Background())
		must(t, err)
	}
	var got []string
	usedImages := map[string]string{} // image ID -> the reference its containers name
	for _, c := range inv.Containers {
		if c.Project != p {
			continue
		}
		got = append(got, strings.Join([]string{c.Name, c.Service, c.State, c.Health,
			portText(c.Ports), strings.Join(c.Networks, ","), strings.Join(c.Volumes, ",")}, "|"))
		usedImages[c.ImageID] = c.Image
		if c.StartedAt.IsZero() {
			t.Errorf("%s has no start time", c.Name)
		}
	}
	for _, v := range inv.Volumes {
		if v.Created.IsZero() {
			t.Errorf("volume %s has no creation time", v.Name)
		}
	}
	for _, n := range inv.Networks {
		if n.Created.IsZero() {
			t.Errorf("network %s has no creation time", n.Name)
		}
	}
	slices.Sort(got)
	wantEqual(t, "containers", got, []string{
		p + "-db-1|db|running|||" + p + "_back|bind:/etc/app.conf,bind:/etc/bind.txt,bind:/run/secrets/token," + p + "_data",
		p + "-job-1|job|exited|||" + p + "_default|",
		fmt.Sprintf("%s-oneoff|workers|exited|||%s_default|", p, p),
		fmt.Sprintf("%s-web-1|web|running|healthy|127.0.0.1:%d:80/tcp, :%d:81/tcp, :%d:82/tcp, :%d:83/udp|%s_back,%s_front|",
			p, f.port, f.port+1, f.port+2, f.port+3, p, p),
		p + "-workers-1|workers|running|||" + p + "_default|",
		p + "-workers-2|workers|running|||" + p + "_default|",
	})
	for id, ref := range usedImages {
		i := slices.IndexFunc(inv.Images, func(img model.InvImage) bool { return img.ID == id })
		if i < 0 {
			t.Errorf("image %s of %s is not listed", id, ref)
		} else if img := inv.Images[i]; !slices.Contains(img.Tags, ref) || img.Unused || img.Size == 0 || img.Created.IsZero() {
			t.Errorf("image %s = %+v", ref, img)
		}
	}
	var vols, nets []string
	for _, v := range inv.Volumes {
		if v.Project == p {
			vols = append(vols, fmt.Sprintf("%s %s %v sized=%t", v.Name, v.Driver, v.UsedBy, v.Size >= 0 || f.sizeOptional))
		}
	}
	wantEqual(t, "volumes", vols, []string{fmt.Sprintf("%s_data local [%s-db-1] sized=true", p, p)})
	builtin := 0
	for _, n := range inv.Networks {
		if n.Builtin {
			builtin++
		}
		if n.Project == p {
			nets = append(nets, fmt.Sprintf("%s %s unused=%t", n.Name, n.Driver, n.Unused))
		}
	}
	slices.Sort(nets)
	wantEqual(t, "networks", nets, []string{p + "_back bridge unused=false",
		p + "_default bridge unused=false", p + "_front bridge unused=false"})
	wantEqual(t, "builtin networks", builtin, 3)
}

// memDifference is a field where mem and docker differ, with both values.
type memDifference struct{ mem, docker string }

// checkMemAgrees deploys the same compose file on the mock: every field the
// diff engine compares must read as docker's. Those are the ones the file sets
// (the engine's rule): the image's own env and command are not mocked. The
// known differences are pinned, so one that goes away must leave the list too.
func checkMemAgrees(t *testing.T, f recordedFixture, live map[string]model.Container) {
	ctx, rt, proj := context.Background(), mem.New(), f.proj(t)
	must(t, rt.Up(ctx, f.app(), proj, f.composePath()))
	must(t, rt.Stop(ctx, f.app(), proj, f.composePath(), []string{"job"}))
	mocked, err := rt.ListContainers(ctx, f.project)
	must(t, err)

	got := map[string]memDifference{}
	for _, m := range mocked {
		svc := sync.NormalizeService(f.project, f.dir, proj, proj.Services[m.Service])
		c, ok := live[m.Name]
		if !ok {
			t.Errorf("docker has no container %s", m.Name)
			continue
		}
		delete(live, m.Name)
		mf, cf := comparedFields(&svc, m), comparedFields(&svc, c)
		for _, field := range slices.Sorted(maps.Keys(mf)) {
			if mf[field] != cf[field] {
				got[m.Service+" "+field] = memDifference{mf[field], cf[field]}
			}
		}
	}
	for name := range live {
		got[strings.TrimPrefix(name, f.project+"-")] = memDifference{"", "exists"}
	}

	rest := fmt.Sprintf("%s/bind.txt:/etc/bind.txt:ro", f.dir)
	data := f.project + "_data:/data"
	wantEqual(t, "differences between mem and docker", got, map[string]memDifference{
		// The mock keeps one container per service, like the diff engine.
		"workers-2": {"", "exists"},
		// Docker drops the bindings of a stopped container; the mock keeps
		// them. Diff compares no ports then, so nothing sees it.
		"job ports": {fmt.Sprintf("127.0.0.1:%d:80/tcp", f.port+4), ""},
		// The mock mounts configs and secrets from the path as written, docker
		// from the resolved one. The engine matches these by target only.
		"db volumes": {
			strings.Join([]string{"./app.conf:/etc/app.conf:ro", "./token.txt:/run/secrets/token:ro", rest, data}, ", "),
			strings.Join([]string{f.dir + "/app.conf:/etc/app.conf:ro", rest, f.dir + "/token.txt:/run/secrets/token:ro", data}, ", "),
		},
	})
}

// comparedFields renders the fields of c that sync.ConfigChanges compares with
// svc, plus its state.
func comparedFields(svc *model.Service, c model.Container) map[string]string {
	out := map[string]string{"image": c.Image, "state": c.State}
	set := func(field string, isSet bool, v string) {
		if isSet {
			out[field] = v
		}
	}
	set("command", len(svc.Command) > 0, fmt.Sprintf("%q", c.Command))
	set("entrypoint", len(svc.Entrypoint) > 0, fmt.Sprintf("%q", c.Entrypoint))
	set("ports", len(svc.Ports) > 0, portText(c.Ports))
	set("restart", svc.Restart != "", c.RestartPolicy)
	set("volumes", len(svc.Volumes) > 0, strings.Join(c.Volumes, ", "))
	set("networks", len(svc.Networks) > 0, strings.Join(c.Networks, ", "))
	for what, m := range map[string][2]map[string]string{"env": {svc.Env, c.Env}, "label": {svc.Labels, c.Labels}} {
		for k := range m[0] {
			v, ok := m[1][k]
			out[what+" "+k] = fmt.Sprintf("%q %t", v, ok)
		}
	}
	return out
}

// portText is a container's published ports as the engine compares them: one
// entry per binding, no host IP for all interfaces (a daemon without IPv6
// reports 0.0.0.0 alone, which the engine accepts as well).
func portText(ports []model.Port) string {
	var out []string
	for _, p := range sync.NormalizeLivePorts(ports) {
		if p.HostIP == "0.0.0.0" {
			p.HostIP = ""
		}
		out = append(out, fmt.Sprintf("%s:%d:%d/%s", p.HostIP, p.Host, p.Ctl, p.Proto))
	}
	slices.Sort(out)
	slices.SortStableFunc(out, func(a, b string) int { return strings.Compare(a[strings.Index(a, ":"):], b[strings.Index(b, ":"):]) })
	return strings.Join(out, ", ")
}

func wantEqual(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}
