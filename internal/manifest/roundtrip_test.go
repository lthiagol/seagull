package manifest

import (
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// rtNasty are values that stress YAML and compose syntax: indicators, quotes,
// words YAML 1.1 reads as bool, null or numbers, unicode and interpolation
// look-alikes. Each is valid text for every field the round trip renders.
var rtNasty = []string{
	"", "a=b", "=", "k: v", "# not a comment", " lead", "trail ", "tab\tin", "new\nline",
	`"dq"`, `'sq'`, `back\slash`, "yes", "No", "null", "~", "1e3", "0x1F", "true", "007",
	"héllo", "日本語", "🙂", "a,b", "[x]", "{y}", "*star", "&anchor", "!tag", "%pct", "@at",
	"|pipe", ">fold", "$HOME", "${X:-y}", "$$", "cost $5", "$1",
}

// rtAlpha is the byte set of random values: ASCII with every separator the
// renderer has to quote. rtIdent is the byte set of env and label names.
const (
	rtAlpha = "abcxyzABZ019_-./ =:#'\"\\$,[]{}*&!%@|>"
	rtIdent = "ABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789"
)

// rtService is one random service in the form the renderer needs. The
// expected model.Service is drawn alongside it, in randRoundTrip.
type rtService struct {
	image, restart, containerName string
	command, entrypoint           []string
	env, labels                   []rtPair
	ports                         []rtPort
	volumes                       []string
	networks                      []string
	dependsOn                     []string
	conditions                    []string // conditions[i] belongs to dependsOn[i]
}

type rtPair struct{ k, v string }

// rtPort is one port entry as both renderings spell it.
type rtPort struct {
	short     string // short syntax: [ip:]host:ctl[/proto]
	target    string // long syntax fields; "" leaves the field out
	published string
	hostIP    string
	protocol  string
}

// TestParseRoundTripRandom renders each random service in the short and the
// long syntax, and both must parse to exactly the service it was drawn from.
// A failure names the seed and prints the YAML. SEAGULL_RAND_SEED=N reruns
// one seed.
func TestParseRoundTripRandom(t *testing.T) {
	first, last := uint64(1), uint64(400)
	if s := os.Getenv("SEAGULL_RAND_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("SEAGULL_RAND_SEED=%q: %v", s, err)
		}
		first, last = n, n
	}
	for seed := first; ; seed++ {
		rt, want := randRoundTrip(rand.New(rand.NewPCG(seed, 1)))
		for _, long := range []bool{false, true} {
			data := rt.render(long)
			p, err := ParseComposeWithEnv([]byte(data), nil, "p")
			if err != nil {
				t.Fatalf("seed %d (long=%v): parse: %v\n%s", seed, long, err, data)
			}
			got := normalizeService(p.Services["svc"])
			if !reflect.DeepEqual(got, normalizeService(want)) {
				t.Fatalf("seed %d (long=%v) parsed to a different service\nwant %+v\ngot  %+v\nYAML:\n%s",
					seed, long, normalizeService(want), got, data)
			}
		}
		if seed == last {
			break
		}
	}
}

// normalizeService maps empty slices and maps to nil: the round trip does not
// tell a nil list from an empty one.
func normalizeService(s model.Service) model.Service {
	if len(s.Command) == 0 {
		s.Command = nil
	}
	if len(s.Entrypoint) == 0 {
		s.Entrypoint = nil
	}
	if len(s.Env) == 0 {
		s.Env = nil
	}
	if len(s.Ports) == 0 {
		s.Ports = nil
	}
	if len(s.Volumes) == 0 {
		s.Volumes = nil
	}
	if len(s.Networks) == 0 {
		s.Networks = nil
	}
	if len(s.DependsOn) == 0 {
		s.DependsOn = nil
	}
	if len(s.Labels) == 0 {
		s.Labels = nil
	}
	return s
}

// randRoundTrip draws one service. It returns the renderer's input and the
// model.Service the parser must produce for it, built here and not through
// the parser's helpers.
func randRoundTrip(r *rand.Rand) (rtService, model.Service) {
	var rt rtService
	rt.image = randValue(r)
	rt.restart = randValue(r)
	rt.containerName = randValue(r)
	rt.command = randList(r)
	rt.entrypoint = randList(r)
	for _, k := range randSet(r, r.IntN(4), randEnvName) {
		rt.env = append(rt.env, rtPair{k, randValue(r)})
	}
	for _, k := range randSet(r, r.IntN(3), randIdent) {
		rt.labels = append(rt.labels, rtPair{k, randValue(r)})
	}
	var ports []model.Port
	for range r.IntN(5) {
		rp, mp := randPort(r)
		rt.ports = append(rt.ports, rp)
		ports = append(ports, mp...)
	}
	for range r.IntN(4) {
		rt.volumes = append(rt.volumes, randVolume(r, len(rt.volumes)))
	}
	rt.networks = randSet(r, r.IntN(4), randValue)
	rt.dependsOn = randSet(r, r.IntN(3), randValue)
	for range rt.dependsOn {
		rt.conditions = append(rt.conditions, []string{
			"service_started", "service_healthy", "service_completed_successfully",
		}[r.IntN(3)])
	}

	want := model.Service{
		Image:         rt.image,
		Command:       rt.command,
		Entrypoint:    rt.entrypoint,
		Env:           map[string]string{},
		Ports:         ports,
		Volumes:       slices.Sorted(slices.Values(rt.volumes)),
		Networks:      slices.Sorted(slices.Values(rt.networks)),
		DependsOn:     slices.Sorted(slices.Values(rt.dependsOn)),
		Restart:       rt.restart,
		Labels:        map[string]string{},
		ContainerName: rt.containerName,
	}
	for _, kv := range rt.env {
		want.Env[kv.k] = kv.v
	}
	for _, kv := range rt.labels {
		want.Labels[kv.k] = kv.v
	}
	// The parser orders ports by host, container, protocol, host range, IP.
	// An entry drawn twice counts once.
	slices.SortFunc(want.Ports, comparePorts)
	want.Ports = slices.Compact(want.Ports)
	return rt, want
}

// randPortNum draws a port up to max, half the time from a small pool, so that
// entries of one service often share a port.
func randPortNum(r *rand.Rand, max int) int {
	if r.IntN(2) == 0 {
		return []int{53, 80, 8000}[r.IntN(3)]
	}
	return 1 + r.IntN(max)
}

// randPort draws one port entry and the model ports it expands to. Only the
// ranged forms expand to more than one port.
func randPort(r *rand.Rand) (rtPort, []model.Port) {
	proto := []string{"", "tcp", "TCP", "udp", "UDP"}[r.IntN(5)]
	lower := strings.ToLower(proto)
	if lower == "" {
		lower = "tcp"
	}
	ip := ""
	if r.IntN(3) == 0 {
		ip = []string{"127.0.0.1", "0.0.0.0", "10.0.0.5"}[r.IntN(3)]
	}
	var host, ctl string // host "" leaves the host part out
	var ports []model.Port
	switch r.IntN(5) {
	case 0: // container port only: the host port is ephemeral
		c := randPortNum(r, 65535)
		ctl = strconv.Itoa(c)
		ports = []model.Port{{Ctl: c, HostIP: ip, Proto: lower}}
	case 1: // explicit ephemeral host port
		c := randPortNum(r, 65535)
		host, ctl = "0", strconv.Itoa(c)
		ports = []model.Port{{Ctl: c, HostIP: ip, Proto: lower}}
	case 2: // one host port
		h, c := randPortNum(r, 65535), randPortNum(r, 65535)
		host, ctl = strconv.Itoa(h), strconv.Itoa(c)
		ports = []model.Port{{Host: h, Ctl: c, HostIP: ip, Proto: lower}}
	case 3: // a host range for one container port: any free port in it
		lo := randPortNum(r, 65534)
		hi := lo + 1 // the smallest range, half the time
		if r.IntN(2) == 0 {
			hi += r.IntN(65535 - lo)
		}
		c := randPortNum(r, 65535)
		host, ctl = fmt.Sprintf("%d-%d", lo, hi), strconv.Itoa(c)
		ports = []model.Port{{Host: lo, HostHi: hi, Ctl: c, HostIP: ip, Proto: lower}}
	default: // equal host and container ranges: one port per pair
		n := 1 + r.IntN(3)
		hlo := randPortNum(r, 65535-n)
		clo := randPortNum(r, 65535-n)
		host = fmt.Sprintf("%d-%d", hlo, hlo+n)
		ctl = fmt.Sprintf("%d-%d", clo, clo+n)
		for i := 0; i <= n; i++ {
			ports = append(ports, model.Port{Host: hlo + i, Ctl: clo + i, HostIP: ip, Proto: lower})
		}
	}
	parts := []string{}
	if ip != "" {
		parts = append(parts, ip, host)
	} else if host != "" {
		parts = append(parts, host)
	}
	parts = append(parts, ctl)
	short := strings.Join(parts, ":")
	if proto != "" {
		short += "/" + proto
	}
	return rtPort{short: short, target: ctl, published: host, hostIP: ip, protocol: proto}, ports
}

func comparePorts(a, b model.Port) int {
	switch {
	case a.Host != b.Host:
		return a.Host - b.Host
	case a.Ctl != b.Ctl:
		return a.Ctl - b.Ctl
	case a.Proto != b.Proto:
		return strings.Compare(a.Proto, b.Proto)
	case a.HostHi != b.HostHi:
		return a.HostHi - b.HostHi
	}
	return strings.Compare(a.HostIP, b.HostIP)
}

// randValue is a nasty value half the time, else random ASCII.
func randValue(r *rand.Rand) string {
	if r.IntN(2) == 0 {
		return rtNasty[r.IntN(len(rtNasty))]
	}
	b := make([]byte, r.IntN(9))
	for i := range b {
		b[i] = rtAlpha[r.IntN(len(rtAlpha))]
	}
	return string(b)
}

// randVolume is a short entry in the form the parser returns, each with its own
// target.
func randVolume(r *rand.Rand, i int) string {
	src := []string{"", randIdent(r) + ":", "./" + randIdent(r) + " x:", "/srv/" + randIdent(r) + ":", "~/a:", "../b:"}[r.IntN(6)]
	mode := ""
	if src != "" && r.IntN(3) == 0 {
		mode = ":ro"
	}
	return fmt.Sprintf("%s/t%d/%s%s", src, i, randIdent(r), mode)
}

// longVolumeYAML writes a randVolume in long syntax.
func longVolumeYAML(v string) string {
	v, ro := strings.CutSuffix(v, ":ro")
	src, target, ok := strings.Cut(v, ":")
	if !ok {
		return "{type: volume, target: " + quoteValue(v) + "}"
	}
	typ := "volume"
	if strings.ContainsAny(src, "/~") {
		typ = "bind"
	}
	return fmt.Sprintf("{type: %s, source: %s, target: %s, read_only: %v}", typ, quoteValue(src), quoteValue(target+"/"), ro)
}

func randIdent(r *rand.Rand) string {
	b := make([]byte, 1+r.IntN(6))
	for i := range b {
		b[i] = rtIdent[r.IntN(len(rtIdent))]
	}
	return string(b)
}

// randEnvName keeps env names clear of the process environment, which the
// parser merges in for interpolation.
func randEnvName(r *rand.Rand) string {
	return "SEAGULL_RT_" + randIdent(r)
}

func randList(r *rand.Rand) []string {
	out := make([]string, r.IntN(4))
	for i := range out {
		out[i] = randValue(r)
	}
	return out
}

// randSet draws n distinct values from gen.
func randSet(r *rand.Rand, n int, gen func(*rand.Rand) string) []string {
	seen := map[string]bool{}
	var out []string
	for len(out) < n {
		if s := gen(r); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// quoteValue is a double-quoted YAML scalar whose $ are doubled, as compose
// reads them back as one $.
func quoteValue(v string) string {
	return strconv.Quote(strings.ReplaceAll(v, "$", "$$"))
}

func quoteValues(vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = quoteValue(v)
	}
	return out
}

// render writes the service as compose YAML. The short form uses flow lists,
// "K=V" environment entries, short ports and plain names. The long form uses
// block lists, mapping environment and labels, long ports, and mapping
// networks and depends_on (with a condition). Keys are never interpolated, so
// only values and list entries get their $ doubled.
func (s rtService) render(long bool) string {
	var b strings.Builder
	b.WriteString("services:\n  svc:\n")
	seq := func(key string, items []string) {
		switch {
		case !long:
			fmt.Fprintf(&b, "    %s: [%s]\n", key, strings.Join(items, ", "))
		case len(items) == 0:
			fmt.Fprintf(&b, "    %s: []\n", key)
		default:
			fmt.Fprintf(&b, "    %s:\n", key)
			for _, it := range items {
				fmt.Fprintf(&b, "      - %s\n", it)
			}
		}
	}
	dict := func(key string, pairs []string) {
		if len(pairs) == 0 {
			fmt.Fprintf(&b, "    %s: {}\n", key)
			return
		}
		fmt.Fprintf(&b, "    %s:\n", key)
		for _, p := range pairs {
			fmt.Fprintf(&b, "      %s\n", p)
		}
	}
	pairs := func(kvs []rtPair) []string {
		out := make([]string, len(kvs))
		for i, kv := range kvs {
			out[i] = strconv.Quote(kv.k) + ": " + quoteValue(kv.v)
		}
		return out
	}
	entries := func(kvs []rtPair) []string {
		out := make([]string, len(kvs))
		for i, kv := range kvs {
			out[i] = quoteValue(kv.k + "=" + kv.v)
		}
		return out
	}

	fmt.Fprintf(&b, "    image: %s\n", quoteValue(s.image))
	fmt.Fprintf(&b, "    restart: %s\n", quoteValue(s.restart))
	fmt.Fprintf(&b, "    container_name: %s\n", quoteValue(s.containerName))
	seq("command", quoteValues(s.command))
	seq("entrypoint", quoteValues(s.entrypoint))
	if long {
		dict("environment", pairs(s.env))
		dict("labels", pairs(s.labels))
	} else {
		seq("environment", entries(s.env))
		seq("labels", entries(s.labels))
	}
	var ports []string
	for _, p := range s.ports {
		if !long {
			ports = append(ports, quoteValue(p.short))
			continue
		}
		fields := []string{"target: " + quoteValue(p.target)}
		if p.published != "" {
			fields = append(fields, "published: "+quoteValue(p.published))
		}
		if p.hostIP != "" {
			fields = append(fields, "host_ip: "+quoteValue(p.hostIP))
		}
		if p.protocol != "" {
			fields = append(fields, "protocol: "+quoteValue(p.protocol))
		}
		ports = append(ports, "{"+strings.Join(fields, ", ")+"}")
	}
	seq("ports", ports)
	volumes := quoteValues(s.volumes)
	if long {
		for i, v := range s.volumes {
			volumes[i] = longVolumeYAML(v)
		}
	}
	seq("volumes", volumes)
	if long {
		nets := make([]string, len(s.networks))
		for i, n := range s.networks {
			nets[i] = strconv.Quote(n) + ": {}"
		}
		dict("networks", nets)
		deps := make([]string, len(s.dependsOn))
		for i, d := range s.dependsOn {
			deps[i] = strconv.Quote(d) + ": {condition: " + quoteValue(s.conditions[i]) + "}"
		}
		dict("depends_on", deps)
	} else {
		seq("networks", quoteValues(s.networks))
		seq("depends_on", quoteValues(s.dependsOn))
	}
	return b.String()
}
