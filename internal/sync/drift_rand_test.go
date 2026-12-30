package sync_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// Randomised tests of the drift check: no false drift, no missed change, and
// inputs left alone. A failure prints its seed; SEAGULL_RAND_SEED reruns it.

const randComposeDir = "/srv/checkout/app"

var (
	randImages    = []string{"nginx:1.27", "redis:7", "ghcr.io/acme/web:v2", "postgres"}
	randServices  = []string{"web", "db", "cache", "worker"}
	randEnvKeys   = []string{"A", "DB_HOST", "TOKEN", "Z_9"}
	randLabelKeys = []string{"traefik.enable", "tier", "owner", "x.y"}
	randArgs      = []string{"serve", "--port", "80", "--password", "hunter2", "-c", "a b"}
	randHostIPs   = []string{"", "", "127.0.0.1", "192.168.1.10", "0.0.0.0", "::"}
	randModes     = []string{"", "ro", "rw", "z", "ro,Z"}
	randNamedVols = []string{"data", "ext", "ren", "extren"}
	randNetKeys   = []string{"front", "back", "proxy", "shared", "named"}
	// Spellings of one class are the same policy to docker.
	randRestarts = [][]string{{"no"}, {"always"}, {"unless-stopped"},
		{"on-failure", "on-failure:0", "on-failure:00"}, {"on-failure:3", "on-failure:03"}, {"on-failure:12"}}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

// projGen makes random compose projects. n numbers everything that must not
// collide: host ports, container names, mount targets, secret values. seen
// counts what was generated.
type projGen struct {
	r    *rand.Rand
	n    int
	seen map[string]int
}

func (g *projGen) serial() int { g.n++; return g.n }

// hostPort is the start of a block of ten ports of its own, below the
// ephemeral range.
func (g *projGen) hostPort() int { return 1000 + 10*g.serial() }

func (g *projGen) hostRange(p *model.Port) {
	p.Host = g.hostPort()
	p.HostHi = p.Host + 1 + g.r.IntN(4)
}

func (g *projGen) port() model.Port {
	p := model.Port{Ctl: pick(g.r, []int{80, 443, 53}), Proto: "tcp", HostIP: pick(g.r, randHostIPs)}
	if g.r.IntN(4) == 0 {
		p.Proto = "udp"
		g.seen["port udp"]++
	}
	if p.HostIP != "" {
		g.seen["port host IP"]++
	}
	switch g.r.IntN(3) {
	case 0:
		p.Host = g.hostPort()
		g.seen["port exact"]++
	case 1:
		g.hostRange(&p)
		g.seen["port range"]++
	default:
		g.seen["port ephemeral"]++
	}
	return p
}

// sibling is a second binding on p's host port that is valid next to it: the
// other protocol, or another address (p then gets a specific one too).
func (g *projGen) sibling(p *model.Port) model.Port {
	q := *p
	if g.r.IntN(2) == 0 {
		q.Proto = map[string]string{"tcp": "udp", "udp": "tcp"}[p.Proto]
		g.seen["port tcp and udp"]++
		return q
	}
	ips := []string{"127.0.0.1", "192.168.1.10"}
	i := g.r.IntN(2)
	p.HostIP, q.HostIP = ips[i], ips[1-i]
	g.seen["port two host IPs"]++
	return q
}

// families makes p the 0.0.0.0 half of an explicit all-interfaces pair and
// returns the :: half.
func (g *projGen) families(p *model.Port) model.Port {
	p.HostIP = "0.0.0.0"
	q := *p
	q.HostIP = "::"
	kind := "exact"
	switch {
	case p.HostHi != 0:
		kind = "range"
	case p.Host == 0:
		kind = "ephemeral"
	}
	g.seen["port both families "+kind]++
	return q
}

func (g *projGen) volume() string {
	var src, kind string
	switch g.r.IntN(4) {
	case 0:
		src, kind = fmt.Sprintf("./rel%d", g.serial()), "relative"
	case 1:
		src, kind = fmt.Sprintf("~/home%d", g.serial()), "home"
	case 2:
		src, kind = fmt.Sprintf("/srv/abs%d", g.serial()), "absolute"
	default:
		src = pick(g.r, randNamedVols)
		kind = src
	}
	v := fmt.Sprintf("%s:/mnt/t%d", src, g.serial())
	mode := pick(g.r, randModes)
	g.seen["volume "+kind]++
	g.seen["mode "+mode]++
	if mode != "" {
		v += ":" + mode
	}
	return v
}

func (g *projGen) keyValues(keys []string) map[string]string {
	n := g.r.IntN(len(keys))
	if n == 0 {
		return nil
	}
	m := map[string]string{}
	for _, i := range g.r.Perm(len(keys))[:n] {
		m[keys[i]] = pick(g.r, []string{"", "1", "a=b c", fmt.Sprintf("s3cr3t-%d", g.serial())})
	}
	return m
}

func (g *projGen) argv(name string) []string {
	if g.r.IntN(2) == 0 {
		return nil
	}
	g.seen[name]++
	out := make([]string, 1+g.r.IntN(3))
	for i := range out {
		out[i] = pick(g.r, randArgs)
	}
	return out
}

func (g *projGen) service() model.Service {
	svc := model.Service{
		Image:      pick(g.r, randImages),
		Env:        g.keyValues(randEnvKeys),
		Labels:     g.keyValues(randLabelKeys),
		Command:    g.argv("command"),
		Entrypoint: g.argv("entrypoint"),
	}
	if g.r.IntN(3) != 0 {
		svc.Restart = pick(g.r, pick(g.r, randRestarts))
		g.seen["restart "+svc.Restart]++
	}
	if g.r.IntN(4) == 0 {
		svc.ContainerName = fmt.Sprintf("cn-%d", g.serial())
		g.seen["container name"]++
	}
	for _, i := range g.r.Perm(len(randNetKeys))[:g.r.IntN(4)] {
		svc.Networks = append(svc.Networks, randNetKeys[i])
		g.seen["network "+randNetKeys[i]]++
	}
	for range g.r.IntN(5) {
		svc.Volumes = append(svc.Volumes, g.volume())
	}
	for range g.r.IntN(5) {
		p := g.port()
		switch {
		case g.r.IntN(4) == 0:
			q := g.families(&p)
			svc.Ports = append(svc.Ports, q)
		case p.Host != 0 && p.HostHi == 0 && g.r.IntN(2) == 0:
			q := g.sibling(&p)
			svc.Ports = append(svc.Ports, q)
		}
		svc.Ports = append(svc.Ports, p)
	}
	return svc
}

func (g *projGen) project() *model.ComposeProject {
	p := &model.ComposeProject{
		Services: map[string]model.Service{},
		Networks: map[string]model.NetworkSpec{
			"front": {}, "back": {},
			"proxy":  {External: true},
			"shared": {External: true, RealName: "edge"},
			"named":  {RealName: "corp-net"},
		},
		Volumes: map[string]model.VolumeSpec{
			"data": {}, "ext": {External: true},
			"ren":    {RealName: "real-vol"},
			"extren": {External: true, RealName: "real-ext"},
		},
	}
	if g.r.IntN(3) == 0 {
		p.Name = "custom"
		g.seen["project name"]++
	}
	n := 1 + g.r.IntN(len(randServices))
	g.seen[fmt.Sprintf("%d services", n)]++
	for _, name := range randServices[:n] {
		p.Services[name] = g.service()
	}
	return p
}

func cloneService(s model.Service) model.Service {
	s.Command = slices.Clone(s.Command)
	s.Entrypoint = slices.Clone(s.Entrypoint)
	s.Env = maps.Clone(s.Env)
	s.Ports = slices.Clone(s.Ports)
	s.Volumes = slices.Clone(s.Volumes)
	s.Networks = slices.Clone(s.Networks)
	s.DependsOn = slices.Clone(s.DependsOn)
	s.Labels = maps.Clone(s.Labels)
	return s
}

func cloneProject(p *model.ComposeProject) *model.ComposeProject {
	c := *p
	c.Services = map[string]model.Service{}
	for name, s := range p.Services {
		c.Services[name] = cloneService(s)
	}
	c.Networks = maps.Clone(p.Networks)
	c.Volumes = maps.Clone(p.Volumes)
	return &c
}

func cloneContainer(c model.Container) model.Container {
	c.Command = slices.Clone(c.Command)
	c.Entrypoint = slices.Clone(c.Entrypoint)
	c.Env = maps.Clone(c.Env)
	c.Ports = slices.Clone(c.Ports)
	c.Labels = maps.Clone(c.Labels)
	c.Volumes = slices.Clone(c.Volumes)
	c.Networks = slices.Clone(c.Networks)
	return c
}

func dump(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// bringUp is the project running on a fresh mem runtime, as the reconciler
// would observe it.
func bringUp(t *testing.T, seed uint64, proj *model.ComposeProject) (string, []model.Container) {
	t.Helper()
	ctx := context.Background()
	app := model.App{Name: "app"}
	rt := mem.New()
	if err := rt.Up(ctx, app, proj, randComposeDir+"/compose.yaml"); err != nil {
		t.Fatalf("seed %d: up: %v\nproject: %s", seed, err, dump(proj))
	}
	project := orc.EffectiveProject(app, proj)
	live, err := rt.ListContainers(ctx, project)
	if err != nil || len(live) != len(proj.Services) {
		t.Fatalf("seed %d: %d containers (%v)\nproject: %s", seed, len(live), err, dump(proj))
	}
	return project, live
}

func wantSeen(t *testing.T, seen map[string]int, min int, names ...string) {
	t.Helper()
	for _, n := range names {
		if seen[n] < min {
			t.Errorf("generator: %q seen %d times, want at least %d", n, seen[n], min)
		}
	}
}

func TestRandNoFalseDrift(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	seen := map[string]int{}
	full := orc.EachSeed(t, 500, func(r *rand.Rand, seed uint64) {
		g := &projGen{r: r, seen: seen}
		proj := g.project()
		project, live := bringUp(t, seed, proj)
		check := func(when string) {
			t.Helper()
			if d := orc.Diff(project, proj, live, randComposeDir); !d.Empty() {
				t.Fatalf("seed %d: false drift %s: %+v\nproject: %s\nlive: %s",
					seed, when, d.Items, dump(proj), dump(live))
			}
		}
		check("after up")

		// The live side as an image and a daemon may leave it.
		for i := range live {
			c := cloneContainer(live[i])
			svc := proj.Services[c.Service]
			if c.Env == nil {
				c.Env = map[string]string{}
			}
			c.Env["PATH"], c.Env["IMG_VERSION"] = "/usr/bin", "9"
			c.Labels["org.opencontainers.image.title"] = "from the image"
			if len(svc.Command) == 0 {
				c.Command = []string{"image-cmd", "--default"}
				seen["image command"]++
			}
			if len(svc.Entrypoint) == 0 {
				c.Entrypoint = []string{"/image-entrypoint.sh"}
				seen["image entrypoint"]++
			}
			// Unset in compose, so whatever docker fills in is correct.
			if svc.Restart == "" {
				c.RestartPolicy = "no"
				seen["daemon restart"]++
			}
			if len(svc.Networks) == 0 {
				c.Networks = []string{project + "_default"}
				seen["daemon network"]++
			}
			if len(svc.Volumes) == 0 {
				c.Volumes = []string{"9f8e7d6c:/var/lib/image-data"}
				seen["image volume"]++
			}
			if len(svc.Ports) == 0 {
				c.Ports = []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp", HostIP: "0.0.0.0"}}
				seen["daemon port"]++
			}
			before := slices.Clone(c.Ports)
			r.Shuffle(len(c.Ports), func(a, b int) { c.Ports[a], c.Ports[b] = c.Ports[b], c.Ports[a] })
			if !slices.Equal(before, c.Ports) {
				seen["ports reordered"]++
			}
			live[i] = c
		}
		check("with image values and reordered ports")
	})
	if !full {
		return
	}
	wantSeen(t, seen, 10, "1 services", "2 services", "3 services", "4 services", "project name",
		"command", "entrypoint", "container name",
		"restart no", "restart always", "restart unless-stopped", "restart on-failure", "restart on-failure:0",
		"restart on-failure:00", "restart on-failure:3", "restart on-failure:03", "restart on-failure:12",
		"network front", "network back", "network proxy", "network shared", "network named",
		"volume relative", "volume home", "volume absolute", "volume data", "volume ext", "volume ren", "volume extren",
		"mode ", "mode ro", "mode rw", "mode z", "mode ro,Z",
		"port exact", "port range", "port ephemeral", "port host IP", "port udp",
		"port tcp and udp", "port two host IPs",
		"port both families exact", "port both families range", "port both families ephemeral",
		"image command", "image entrypoint", "ports reordered",
		"daemon restart", "daemon network", "image volume", "daemon port")
}

// change is one edit of a service's desired config and what the diff must say
// about it.
type change struct {
	variant string
	keys    []string // env and labels: the changed keys
	secrets []string // values that must not be in the diff
}

func (g *projGen) changeKeys(m *map[string]string, keys []string) change {
	old := slices.Sorted(maps.Keys(*m))
	if *m == nil {
		*m = map[string]string{}
	}
	value := fmt.Sprintf("n3w-%d", g.serial())
	c := change{variant: "add", secrets: []string{value}}
	var key string
	if len(old) > 0 && g.r.IntN(2) == 0 {
		c.variant, key = "value", pick(g.r, old)
		if v := (*m)[key]; strings.HasPrefix(v, "s3cr3t-") {
			c.secrets = append(c.secrets, v)
		}
	} else {
		// One of keys is always free: keyValues never uses them all.
		for key = pick(g.r, keys); slices.Contains(old, key); key = pick(g.r, keys) {
		}
		if g.r.IntN(4) == 0 {
			c.variant, value, c.secrets = "add empty", "", nil
		}
	}
	(*m)[key] = value
	c.keys = []string{key}
	return c
}

func (g *projGen) changeArgv(argv *[]string) change {
	fresh := fmt.Sprintf("arg-%d", g.serial())
	if len(*argv) == 0 {
		*argv = []string{fresh}
		return change{variant: "set"}
	}
	a := *argv
	last := len(a) - 1
	switch v := pick(g.r, []string{"append", "replace", "truncate", "reorder"}); {
	case v == "append":
		*argv = append(a, fresh)
		return change{variant: v}
	case v == "truncate" && last > 0:
		*argv = a[:last]
		return change{variant: v}
	case v == "reorder" && a[0] != a[last]:
		a[0], a[last] = a[last], a[0]
		return change{variant: v}
	}
	a[g.r.IntN(len(a))] = fresh
	return change{variant: "replace"}
}

func (g *projGen) changePorts(svc *model.Service) change {
	v := pick(g.r, []string{"add", "remove", "container port", "protocol", "host port", "host range", "host IP"})
	// Removing the only port unsets the field, which is not drift.
	if len(svc.Ports) == 0 || (v == "remove" && len(svc.Ports) == 1) {
		v = "add"
	}
	if v == "add" {
		p := g.port()
		// The second family of an ephemeral port can pair with the binding of
		// one without a host IP, which in turn takes the lone family: no drift.
		for p.Host == 0 && (p.HostIP == "0.0.0.0" || p.HostIP == "::") {
			p = g.port()
		}
		svc.Ports = append(svc.Ports, p)
		return change{variant: v}
	}
	i := g.r.IntN(len(svc.Ports))
	p := &svc.Ports[i]
	switch v {
	case "remove":
		svc.Ports = slices.Delete(svc.Ports, i, i+1)
	case "container port":
		p.Ctl = 10000 + g.serial()
	case "protocol":
		p.Proto = map[string]string{"tcp": "udp", "udp": "tcp"}[p.Proto]
	case "host port":
		p.Host, p.HostHi = g.hostPort(), 0
	case "host range":
		g.hostRange(p)
	case "host IP":
		ips := []string{"10.9.9.9", "127.0.0.1", "0.0.0.0", "::"}
		// From all-interfaces to no host IP unsets it: not drift.
		if p.HostIP != "" && p.HostIP != "0.0.0.0" && p.HostIP != "::" {
			ips = append(ips, "")
		}
		ips = slices.DeleteFunc(ips, func(ip string) bool { return ip == p.HostIP })
		p.HostIP = pick(g.r, ips)
	}
	return change{variant: v}
}

func (g *projGen) changeVolumes(svc *model.Service) change {
	v := pick(g.r, []string{"add", "remove", "source", "target", "mode"})
	if len(svc.Volumes) == 0 || (v == "remove" && len(svc.Volumes) == 1) {
		v = "add"
	}
	if v == "add" {
		svc.Volumes = append(svc.Volumes, g.volume())
		return change{variant: v}
	}
	i := g.r.IntN(len(svc.Volumes))
	parts := strings.Split(svc.Volumes[i], ":")
	switch v {
	case "remove":
		svc.Volumes = slices.Delete(svc.Volumes, i, i+1)
		return change{variant: v}
	case "source":
		n := g.serial()
		srcs := append([]string{fmt.Sprintf("./new%d", n), fmt.Sprintf("~/new%d", n), fmt.Sprintf("/srv/new%d", n)},
			randNamedVols...)
		srcs = slices.DeleteFunc(srcs, func(s string) bool { return s == parts[0] })
		parts[0] = pick(g.r, srcs)
	case "target":
		parts[1] = fmt.Sprintf("/mnt/new%d", g.serial())
	case "mode":
		// Only the read-only bit is compared, so that is what flips.
		to := []string{"ro", "ro,Z"}
		if len(parts) == 3 && strings.HasPrefix(parts[2], "ro") {
			to = []string{"", "rw", "z"}
		}
		parts = append(parts[:2], pick(g.r, to))
		if parts[2] == "" {
			parts = parts[:2]
		}
	}
	svc.Volumes[i] = strings.Join(parts, ":")
	return change{variant: v}
}

func (g *projGen) changeNetworks(svc *model.Service) change {
	unused := slices.DeleteFunc(slices.Clone(randNetKeys), func(n string) bool { return slices.Contains(svc.Networks, n) })
	v := pick(g.r, []string{"add", "remove", "replace"})
	if len(svc.Networks) == 0 || (v == "remove" && len(svc.Networks) == 1) {
		v = "add"
	}
	switch v {
	case "add":
		svc.Networks = append(svc.Networks, pick(g.r, unused))
	case "remove":
		i := g.r.IntN(len(svc.Networks))
		svc.Networks = slices.Delete(svc.Networks, i, i+1)
	case "replace":
		svc.Networks[g.r.IntN(len(svc.Networks))] = pick(g.r, unused)
	}
	return change{variant: v}
}

func (g *projGen) change(svc *model.Service, field string) change {
	switch field {
	case "image":
		svc.Image += fmt.Sprintf("-%d", g.serial())
	case "command":
		return g.changeArgv(&svc.Command)
	case "entrypoint":
		return g.changeArgv(&svc.Entrypoint)
	case "env":
		return g.changeKeys(&svc.Env, randEnvKeys)
	case "labels":
		return g.changeKeys(&svc.Labels, randLabelKeys)
	case "ports":
		return g.changePorts(svc)
	case "container name":
		svc.ContainerName = fmt.Sprintf("cn-new-%d", g.serial())
	case "restart policy":
		others := slices.DeleteFunc(slices.Clone(randRestarts), func(class []string) bool {
			return slices.Contains(class, svc.Restart)
		})
		svc.Restart = pick(g.r, pick(g.r, others))
	case "volumes":
		return g.changeVolumes(svc)
	case "networks":
		return g.changeNetworks(svc)
	}
	return change{variant: "set"}
}

var driftFields = []string{"image", "command", "entrypoint", "env", "labels", "ports",
	"container name", "restart policy", "volumes", "networks"}

func TestRandNoMissedDrift(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	seen := map[string]int{}
	full := orc.EachSeed(t, 800, func(r *rand.Rand, seed uint64) {
		g := &projGen{r: r, seen: map[string]int{}}
		proj := g.project()
		project, live := bringUp(t, seed, proj)

		field := driftFields[seed%uint64(len(driftFields))]
		name := pick(r, slices.Sorted(maps.Keys(proj.Services)))
		edited := cloneProject(proj)
		svc := edited.Services[name]
		c := g.change(&svc, field)
		edited.Services[name] = svc

		d := orc.Diff(project, edited, live, randComposeDir)
		fail := func(why string) {
			t.Helper()
			t.Fatalf("seed %d: %s (%s) of %s: %s\ndiff: %+v\nbefore: %s\nafter: %s", seed, field, c.variant,
				name, why, d.Items, dump(proj.Services[name]), dump(svc))
		}
		if len(d.Items) != 1 || d.Items[0].Service != name || d.Items[0].Type != model.DiffUpdate {
			fail("want one update of that service")
		}
		got := d.Items[0].Changes
		if len(got) != 1 || got[0].Field != field {
			fail("want that field only")
		}
		if field == "env" || field == "labels" {
			if !slices.Equal(got[0].Keys, c.keys) || got[0].Old != "" || got[0].New != "" {
				fail(fmt.Sprintf("want keys %v and no values", c.keys))
			}
			shown := fmt.Sprintf("%+v", d.Items[0])
			for _, s := range c.secrets {
				if strings.Contains(shown, s) {
					fail("the diff shows the value " + s)
				}
			}
		}
		seen[field]++
		seen[field+": "+c.variant]++
	})
	if !full {
		return
	}
	wantSeen(t, seen, 10, driftFields...)
	want := []string{"env: add", "env: add empty", "env: value", "labels: add", "labels: add empty", "labels: value",
		"ports: add", "ports: remove", "ports: container port", "ports: protocol", "ports: host port",
		"ports: host range", "ports: host IP",
		"volumes: add", "volumes: remove", "volumes: source", "volumes: target", "volumes: mode",
		"networks: add", "networks: remove", "networks: replace"}
	for _, f := range []string{"command: ", "entrypoint: "} {
		want = append(want, f+"set", f+"append", f+"replace", f+"truncate", f+"reorder")
	}
	wantSeen(t, seen, 3, want...)
}

// rawLivePorts is what a daemon might list, both families and spellings of the
// all-interfaces address included.
func rawLivePorts(r *rand.Rand) []model.Port {
	var out []model.Port
	for range r.IntN(7) {
		out = append(out, model.Port{Host: 8000 + r.IntN(2), Ctl: 80, Proto: pick(r, []string{"tcp", "udp"}),
			HostIP: pick(r, []string{"", "0.0.0.0", "::", "[::]", "127.0.0.1"})})
	}
	return out
}

func TestRandInputsUntouched(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	seen := map[string]int{}
	full := orc.EachSeed(t, 500, func(r *rand.Rand, seed uint64) {
		g := &projGen{r: r, seen: map[string]int{}}
		proj := g.project()
		name := pick(r, slices.Sorted(maps.Keys(proj.Services)))
		untouched := cloneProject(proj)
		norm := orc.NormalizeService("p", randComposeDir, proj, proj.Services[name])
		if !reflect.DeepEqual(proj, untouched) {
			t.Fatalf("seed %d: NormalizeService changed its input\nbefore: %s\nafter: %s", seed, dump(untouched), dump(proj))
		}

		raw := rawLivePorts(r)
		rawBefore := slices.Clone(raw)
		once := orc.NormalizeLivePorts(raw)
		if !slices.Equal(raw, rawBefore) {
			t.Fatalf("seed %d: NormalizeLivePorts changed its input %+v to %+v", seed, rawBefore, raw)
		}
		onceBefore := slices.Clone(once)
		if twice := orc.NormalizeLivePorts(once); !slices.Equal(twice, onceBefore) || !slices.Equal(once, onceBefore) {
			t.Fatalf("seed %d: NormalizeLivePorts of %+v: once %+v, twice %+v", seed, rawBefore, onceBefore, twice)
		}
		if len(once) < len(raw) {
			seen["ports merged"]++
		}

		// Another project's container, so that most fields differ.
		_, live := bringUp(t, seed, g.project())
		c := pick(r, live)
		c.Ports = append(c.Ports, raw...)
		svc := cloneService(norm)
		svcBefore, cBefore := cloneService(svc), cloneContainer(c)
		for _, ch := range orc.ConfigChanges(&svc, &c) {
			seen[ch.Field]++
		}
		if !reflect.DeepEqual(svc, svcBefore) || !reflect.DeepEqual(c, cBefore) {
			t.Fatalf("seed %d: ConfigChanges changed its input\nservice: %s\nwas: %s\ncontainer: %s\nwas: %s",
				seed, dump(svc), dump(svcBefore), dump(c), dump(cBefore))
		}

		var policy strings.Builder
		policy.WriteString(pick(r, []string{"", "on-failure", "on-failure:"}))
		for range r.IntN(5) {
			policy.WriteString(pick(r, []string{"on-failure", "always", ":", ":", "0", "3"}))
		}
		p := orc.NormalizeRestart(policy.String())
		if again := orc.NormalizeRestart(p); again != p {
			t.Fatalf("seed %d: NormalizeRestart(%q) = %q, again %q", seed, policy.String(), p, again)
		}
		if p != policy.String() {
			seen["restart rewritten"]++
		}
	})
	if !full {
		return
	}
	wantSeen(t, seen, 10, append([]string{"ports merged", "restart rewritten"}, driftFields...)...)
}
