// Package manifest parses desired-state manifests. Today: docker-compose
// files (the subset compose users actually rely on). The parser is pure —
// bytes in, model out — so it needs no runtime and is trivial to test.
package manifest

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mattn/go-shellwords"
	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/model"
)

// ParseCompose parses compose file bytes into a ComposeProject without
// interpolation from a .env file (tests and simple files). Production paths
// use ParseComposeFile / ParseComposeWithEnv.
func ParseCompose(data []byte, projectName string) (*model.ComposeProject, error) {
	return ParseComposeWithEnv(data, nil, projectName)
}

// plainName is what compose accepts as the name of a service, network, volume,
// config or secret.
var plainName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// checkNames refuses the names in defs that compose refuses. The error shows a
// name only up to the bad character: the rest may be a value.
func checkNames[T any](kind string, defs map[string]T) error {
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		if !plainName.MatchString(name) {
			good := strings.IndexFunc(name, func(r rune) bool { return !plainName.MatchString(string(r)) })
			return fmt.Errorf("parse compose: the name of a %s may have only letters, digits, dots, dashes and underscores (one starts with %q)", kind, name[:max(good, 0)])
		}
	}
	return nil
}

func buildProject(cf *composeFile, env map[string]string, projectName string) (*model.ComposeProject, error) {
	if len(cf.Services) == 0 {
		return nil, fmt.Errorf("parse compose: no services defined")
	}
	if err := cmp.Or(checkNames("service", cf.Services), checkNames("network", cf.Networks), checkNames("volume", cf.Volumes),
		checkNames("config", cf.Configs), checkNames("secret", cf.Secrets)); err != nil {
		return nil, err
	}
	if cf.Name != "" {
		projectName = cf.Name
	}
	proj := &model.ComposeProject{
		Name:     projectName,
		Services: map[string]model.Service{},
		Networks: map[string]model.NetworkSpec{},
		Volumes:  map[string]model.VolumeSpec{},
	}
	for name, cn := range cf.Networks {
		spec := model.NetworkSpec{
			External: cn.External.Set && (cn.External.Bool || cn.External.Aliased != ""),
		}
		// RealName is set only by explicit overrides (name: on the network,
		// or the external alias); plain internal networks get the compose
		// default <project>_<name> in normalization.
		if cn.Name != "" {
			spec.RealName = cn.Name
		} else if cn.External.Aliased != "" {
			spec.RealName = cn.External.Aliased
		}
		proj.Networks[name] = spec
	}
	for name, cv := range cf.Volumes {
		spec := model.VolumeSpec{
			External: cv.External.Set && (cv.External.Bool || cv.External.Aliased != ""),
		}
		// RealName stays empty unless the declaration overrides it
		// explicitly (`name: custom`, or an external alias); plain named
		// volumes get the compose default <project>_<name> in normalization.
		if cv.Name != "" {
			spec.RealName = cv.Name
		} else if cv.External.Aliased != "" {
			spec.RealName = cv.External.Aliased
		}
		proj.Volumes[name] = spec
	}
	active, err := activeServices(cf.Services, env[profilesVar])
	if err != nil {
		return nil, err
	}
	if len(active) == 0 {
		if !emptyValue(cf.Include) {
			return nil, fmt.Errorf("parse compose: nothing to deploy: the profiles of every service in the file are inactive (%s sets the active ones), and seagull does not read the files of include:", profilesVar)
		}
		return nil, fmt.Errorf("parse compose: the profiles of every service are inactive (%s sets the active ones)", profilesVar)
	}
	if err := checkPorts(active); err != nil {
		return nil, err
	}
	for name, cs := range active {
		svc, err := cs.toService(env)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		svc.Files = cs.files(cf)
		svc.FileMounts = append(fileMounts(cs.Configs, cf.Configs, "/"), fileMounts(cs.Secrets, cf.Secrets, "/run/secrets")...)
		proj.Services[name] = svc
	}
	return proj, nil
}

// profilesVar is the variable compose takes the active profiles from.
const profilesVar = "COMPOSE_PROFILES"

// activeServices leaves out the services whose profiles are all inactive; active
// is a comma-separated list, where "*" is every profile. As in compose, a service
// does not activate the ones it depends on: that is an error, unless the entry
// says required: false, which is then ignored.
func activeServices(all map[string]composeService, active string) (map[string]composeService, error) {
	profiles := strings.Split(active, ",")
	for i := range profiles {
		profiles[i] = strings.TrimSpace(profiles[i])
	}
	out := map[string]composeService{}
	for name, cs := range all {
		if len(cs.Profiles) == 0 || slices.ContainsFunc(profiles, func(p string) bool { return p == "*" || slices.Contains(cs.Profiles, p) }) {
			out[name] = cs
		}
	}
	for _, name := range slices.Sorted(maps.Keys(out)) {
		cs := out[name]
		var deps []string
		for _, dep := range cs.DependsOn.v {
			_, defined := all[dep]
			if _, ok := out[dep]; ok || !defined {
				deps = append(deps, dep)
			} else if !cs.DependsOn.optional[dep] {
				return nil, fmt.Errorf("service %q depends on %q, whose profiles are inactive (%s sets the active ones)", name, dep, profilesVar)
			}
		}
		cs.DependsOn.v = deps
		out[name] = cs
	}
	return out, nil
}

type composeFile struct {
	Include  any                       `yaml:"include"`
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
	Networks map[string]composeNetwork `yaml:"networks"`
	Volumes  map[string]composeVolume  `yaml:"volumes"`
	Configs  map[string]any            `yaml:"configs"`
	Secrets  map[string]any            `yaml:"secrets"`
}

// composeVolume captures what volume normalization needs from a top-level
// named-volume declaration: whether it is external (created outside compose)
// and an explicit name override.
type composeVolume struct {
	External extOrBool `yaml:"external"`
	Name     string    `yaml:"name"`
}

// composeNetwork captures what the diff/preflight needs from a top-level
// network declaration: whether it is external (created outside compose).
type composeNetwork struct {
	External extOrBool `yaml:"external"`
	Name     string    `yaml:"name"`
}

// extOrBool accepts `external: true`/`false`, the legacy `external: name=x`
// alias, quoted booleans, and the modern mapping form `external: {name: x}`.
type extOrBool struct {
	Set     bool
	Bool    bool
	Aliased string
}

func (e *extOrBool) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		e.Set = true
		switch strings.ToLower(n.Value) {
		case "true":
			e.Bool = true
		case "false":
			e.Bool = false
		default:
			e.Aliased = strings.TrimPrefix(n.Value, "name=")
		}
	case yaml.MappingNode:
		var m struct {
			Name string `yaml:"name"`
		}
		if err := n.Decode(&m); err != nil {
			return err
		}
		e.Set = true
		e.Bool = true
		e.Aliased = m.Name
	default:
		return fmt.Errorf("external: expected a bool, a name= alias, or a mapping with name:")
	}
	return nil
}

type composeService struct {
	Image         string     `yaml:"image"`
	Command       strOrList  `yaml:"command"`
	Entrypoint    strOrList  `yaml:"entrypoint"`
	Environment   envOrMap   `yaml:"environment"`
	Ports         portList   `yaml:"ports"`
	Volumes       volumeList `yaml:"volumes"`
	Networks      keyOrMap   `yaml:"networks"`
	DependsOn     keyOrMap   `yaml:"depends_on"`
	Restart       string     `yaml:"restart"`
	Labels        envOrMap   `yaml:"labels"`
	ContainerName string     `yaml:"container_name"`
	EnvFile       any        `yaml:"env_file"`
	LabelFile     any        `yaml:"label_file"`
	Configs       any        `yaml:"configs"`
	Secrets       any        `yaml:"secrets"`
	Profiles      []string   `yaml:"profiles"`
}

// files lists, sorted, the files compose reads for the service.
func (cs composeService) files(cf *composeFile) []string {
	out := append(filePaths(cs.EnvFile), filePaths(cs.LabelFile)...)
	for _, def := range usedDefs(sourceNames(cs.Configs), cf.Configs) {
		out = append(out, defFile(def)...)
	}
	for _, def := range usedDefs(sourceNames(cs.Secrets), cf.Secrets) {
		out = append(out, defFile(def)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// fileMounts lists, as "file:target", the entries of a service's configs or
// secrets whose definition has a file:. A target that is not absolute, or the
// name when there is none, is under dir, as in compose.
func fileMounts(v any, defs map[string]any, dir string) []string {
	list, _ := v.([]any)
	var out []string
	for _, item := range list {
		name, target := fmt.Sprint(item), ""
		if m, ok := item.(map[string]any); ok {
			name = fmt.Sprint(m["source"])
			target, _ = m["target"].(string)
		}
		if target == "" {
			target = name
		}
		if !path.IsAbs(target) {
			target = path.Join(dir, target)
		}
		for _, f := range defFile(defs[name]) {
			out = append(out, f+":"+path.Clean(target))
		}
	}
	return out
}

// filePaths reads an env_file or label_file value: a path, or a list of paths
// and {path: ...} entries.
func filePaths(v any) []string {
	switch t := v.(type) {
	case string:
		if t != "" {
			return []string{t}
		}
	case map[string]any:
		return filePaths(t["path"])
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, filePaths(e)...)
		}
		return out
	}
	return nil
}

// defFile is the file: of a top-level config or secret.
func defFile(def any) []string {
	m, _ := def.(map[string]any)
	return filePaths(m["file"])
}

func (cs composeService) toService(env map[string]string) (model.Service, error) {
	svc := model.Service{
		Image:         cs.Image,
		Command:       cs.Command.v,
		Entrypoint:    cs.Entrypoint.v,
		Volumes:       cs.Volumes.v,
		Networks:      cs.Networks.v,
		DependsOn:     cs.DependsOn.v,
		Restart:       cs.Restart,
		ContainerName: cs.ContainerName,
	}
	if cs.Labels.m != nil {
		svc.Labels = make(map[string]string, len(cs.Labels.m))
		for k, v := range cs.Labels.m {
			svc.Labels[k] = v.text() // a label without a value is ""
		}
	}
	// Compose pass-through: a bare `- DEBUG` entry injects the variable's
	// value from the environment; unset variables are simply not set.
	if cs.Environment.m != nil {
		svc.Env = make(map[string]string, len(cs.Environment.m))
		for k, v := range cs.Environment.m {
			if v != nil {
				svc.Env[k] = v.text()
			} else if val, ok := env[k]; ok {
				svc.Env[k] = val
			}
		}
	}
	for _, p := range cs.Ports.short {
		ports, err := parsePort(p)
		if err != nil {
			return svc, err
		}
		svc.Ports = append(svc.Ports, ports...)
	}
	for _, lp := range cs.Ports.long {
		ports, err := lp.expand()
		if err != nil {
			return svc, err
		}
		svc.Ports = append(svc.Ports, ports...)
	}
	sortPorts(svc.Ports)
	svc.Ports = slices.Compact(svc.Ports) // compose keeps one of equal entries
	sort.Strings(svc.Volumes)
	sort.Strings(svc.Networks)
	sort.Strings(svc.DependsOn)
	return svc, nil
}

// parsePort expands one short-syntax entry: "80", "8080:80",
// "127.0.0.1:8080:80", ranges ("8000-8002:8000-8002", "9000-9001") and a
// "/udp" suffix. A range yields one Port per container port.
func parsePort(s string) ([]model.Port, error) {
	spec, proto := cutProto(s)
	// IPv6 literals unsupported in v0
	parts := strings.Split(spec, ":")
	var hostIP, host, ctl string
	switch len(parts) {
	case 1:
		ctl = parts[0] // container-only: ephemeral host port
	case 2:
		host, ctl = parts[0], parts[1]
	case 3:
		hostIP, host, ctl = parts[0], parts[1], parts[2]
	default:
		return nil, fmt.Errorf("unsupported port form %q (IPv6 host literals not supported)", s)
	}
	ports, err := expandPorts(hostIP, host, ctl, proto)
	if err != nil {
		return nil, fmt.Errorf("parse port %q: %w", s, err)
	}
	return ports, nil
}

// cutProto splits a short-syntax port at its "/udp" suffix.
func cutProto(s string) (spec, proto string) {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// expandPorts builds the Port entries for a (possibly ranged) mapping. An
// empty host means an ephemeral host port (Host 0), an empty proto tcp.
func expandPorts(hostIP, host, ctl, proto string) ([]model.Port, error) {
	if proto == "" {
		proto = "tcp"
	}
	proto = strings.ToLower(proto)
	clo, chi, err := portRange(ctl)
	if err != nil {
		return nil, fmt.Errorf("invalid container port")
	}
	hlo, hhi := 0, 0
	if host == "0" {
		host = "" // explicit ephemeral host port
	}
	if host != "" {
		if hlo, hhi, err = portRange(host); err != nil {
			return nil, fmt.Errorf("invalid host port")
		}
		if clo == chi && hhi > hlo {
			// "8000-8010:80": any free host port in the range
			return []model.Port{{Host: hlo, HostHi: hhi, HostIP: hostIP, Ctl: clo, Proto: proto}}, nil
		}
		if hhi-hlo != chi-clo {
			return nil, fmt.Errorf("host and container port ranges differ in size")
		}
	}
	var out []model.Port
	for i := 0; i <= chi-clo; i++ {
		p := model.Port{HostIP: hostIP, Ctl: clo + i, Proto: proto}
		if host != "" {
			p.Host = hlo + i
		}
		out = append(out, p)
	}
	return out, nil
}

func portRange(s string) (int, int, error) {
	lo, hi, ranged := strings.Cut(s, "-")
	a, err := strconv.Atoi(lo)
	if err != nil {
		return 0, 0, err
	}
	b := a
	if ranged {
		if b, err = strconv.Atoi(hi); err != nil {
			return 0, 0, err
		}
	}
	if a <= 0 || b < a || b > 65535 {
		return 0, 0, fmt.Errorf("bad range %q", s)
	}
	return a, b, nil
}

// longPort is compose's long port syntax.
type longPort struct {
	Target    string `yaml:"target"`
	Published string `yaml:"published"`
	HostIP    string `yaml:"host_ip"`
	Protocol  string `yaml:"protocol"`
}

func (lp longPort) expand() ([]model.Port, error) {
	ports, err := expandPorts(lp.HostIP, lp.Published, lp.Target, lp.Protocol)
	if err != nil {
		return nil, fmt.Errorf("parse port (target %q, published %q): %w", lp.Target, lp.Published, err)
	}
	return ports, nil
}

// portList accepts short-syntax strings and long-syntax mappings mixed.
type portList struct {
	short []string
	long  []longPort
}

// count is how many ports the list expands to: one per container port. An entry
// that does not parse counts as one, and is an error when it is expanded.
func (pl portList) count() int {
	n := 0
	add := func(ctl string) {
		n++
		if lo, hi, err := portRange(ctl); err == nil {
			n += hi - lo
		}
	}
	for _, s := range pl.short {
		spec, _ := cutProto(s)
		add(spec[strings.LastIndex(spec, ":")+1:])
	}
	for _, lp := range pl.long {
		add(lp.Target)
	}
	return n
}

func (pl *portList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("ports: want a list")
	}
	for _, e := range n.Content {
		if e.Kind == yaml.AliasNode {
			e = e.Alias
		}
		switch e.Kind {
		case yaml.ScalarNode:
			pl.short = append(pl.short, e.Value)
		case yaml.MappingNode:
			var lp longPort
			if err := e.Decode(&lp); err != nil {
				return err
			}
			pl.long = append(pl.long, lp)
		default:
			return fmt.Errorf("ports: unsupported entry")
		}
	}
	return nil
}

func sortPorts(ps []model.Port) {
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].Host != ps[j].Host {
			return ps[i].Host < ps[j].Host
		}
		if ps[i].Ctl != ps[j].Ctl {
			return ps[i].Ctl < ps[j].Ctl
		}
		if ps[i].Proto != ps[j].Proto {
			return ps[i].Proto < ps[j].Proto
		}
		if ps[i].HostHi != ps[j].HostHi {
			return ps[i].HostHi < ps[j].HostHi
		}
		return ps[i].HostIP < ps[j].HostIP
	})
}

// strOrList accepts either a scalar or a sequence of scalars. A scalar is
// split by the splitter compose uses ("nginx -g \"daemon off;\"" becomes three
// tokens), so it matches the container's real Cmd. Like compose, that drops
// everything from an unquoted ; & | < or > on.
type strOrList struct{ v []string }

func (s *strOrList) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		words, err := shellwords.Parse(n.Value)
		if err != nil {
			// The text is interpolated by now and may hold a secret.
			return fmt.Errorf("line %d: invalid command line string (unclosed quote or bracket?)", n.Line)
		}
		if len(words) > 0 {
			s.v = words
		}
	case yaml.SequenceNode:
		return n.Decode(&s.v)
	}
	return nil
}

// envOrMap accepts a mapping or a list of "KEY=VAL" strings. A nil value is a
// name without one: a bare list entry (`- FOO`) or a null in a mapping
// (`FOO:`). For environment compose takes it from the interpolation
// environment; for labels it is "".
type envOrMap struct{ m map[string]*envValue }

func (e *envOrMap) UnmarshalYAML(n *yaml.Node) error {
	e.m = map[string]*envValue{}
	switch n.Kind {
	case yaml.MappingNode:
		// The decoder resolves merge keys (`<<: *a`, `<<: [*a, *b]`) with
		// YAML precedence; a null value decodes to a nil pointer.
		return n.Decode(&e.m)
	case yaml.SequenceNode:
		var kv []string
		if err := n.Decode(&kv); err != nil {
			return err
		}
		// The last entry of a name wins, also when it is the bare one.
		for _, item := range kv {
			k, v, hasVal := strings.Cut(item, "=")
			if !hasVal {
				e.m[k] = nil
				continue
			}
			val := envValue(v)
			e.m[k] = &val
		}
	}
	return nil
}

// envValue is one value of an environment or labels mapping, as the text the
// container gets. Compose resolves an unquoted number, bool or date first and
// prints the result: 022 is "18", 1.10 is "1.1". Text, which includes anything
// a variable was expanded in, stays as written.
type envValue string

func (v *envValue) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expected a single value, got a list or a mapping", n.Line)
	}
	if n.ShortTag() == "!!str" || n.Value == "-0" { // compose keeps the sign of -0
		*v = envValue(n.Value)
		return nil
	}
	var x any
	if err := n.Decode(&x); err != nil {
		return err
	}
	*v = envValue(fmt.Sprint(x))
	return nil
}

// text is the value, "" for a name without one.
func (v *envValue) text() string {
	if v == nil {
		return ""
	}
	return string(*v)
}

// isFalse reports whether compose reads v as false. By its text, in any case: a
// variable expands to a string, and compose knows the YAML 1.1 words too.
func isFalse(v any) bool {
	switch strings.ToLower(fmt.Sprint(v)) {
	case "false", "n", "no", "off":
		return true
	}
	return false
}

// keyOrMap accepts a list of keys or a mapping whose keys we keep
// (depends_on conditions, network config). Anything else is a parse error —
// silently dropping `depends_on: db` would deploy a different topology than
// the author wrote.
type keyOrMap struct {
	v        []string
	optional map[string]bool // the keys with required: false (depends_on)
}

func (k *keyOrMap) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.SequenceNode:
		return n.Decode(&k.v)
	case yaml.MappingNode:
		var m map[string]any // the decoder resolves merge keys
		if err := n.Decode(&m); err != nil {
			return err
		}
		k.optional = map[string]bool{}
		for key, val := range m {
			k.v = append(k.v, key) // toService sorts them
			opts, _ := val.(map[string]any)
			k.optional[key] = isFalse(opts["required"])
		}
	default:
		return fmt.Errorf("expected a list or a mapping, got %s", tagText(n.ShortTag()))
	}
	return nil
}
