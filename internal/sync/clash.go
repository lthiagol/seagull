package sync

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/lthiagol/seagull/internal/model"
)

// Deploy is one app or draft as a clash check sees it: its name, the host it
// deploys to and the compose project it deploys (nil when it has none yet).
type Deploy struct {
	Name    string
	Host    string
	Project *model.ComposeProject
	// Override is the project a preview deploys as, whatever the compose
	// file's name: says ("" for none). See model.App.Project.
	Override string
}

// projectName is the compose project d deploys as.
func (d Deploy) projectName() string {
	return model.ProjectOf(model.App{Name: d.Name, Project: d.Override}, d.Project)
}

// Clash kinds (model.DraftClash.Kind).
const (
	ClashContainerName = "container-name"
	ClashPort          = "port"
	ClashRouter        = "traefik-router"
	ClashHostRule      = "traefik-host"
	ClashBind          = "bind-mount"
	ClashVolume        = "external-volume"
	ClashNetwork       = "external-network"
)

// traefikRouter matches a router's rule label (http, tcp or udp routers).
var traefikRouter = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^traefik\.(http|tcp|udp)\.routers\.([^.]+)\.rule$`) })

// hostRule matches one Host(...) matcher of a Traefik rule; its group is the
// arguments (one or more hostnames, quoted or not).
var hostRule = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\bHost\(([^)]*)\)`) })

// Clashes lists what would make subject and the others fight. On subject's
// host: a fixed container_name, a published host port, an absolute bind
// source both write to, and an external volume that another app or a live container
// already uses. Everywhere: a Traefik router name or a Host(...) rule that
// another app's labels have, since one proxy serves every host. Shared
// external networks are listed without blocking. live holds the containers
// on subject's host; the containers of subject's own project are not a clash
// (it replaces them). Others with another host are not compared on the host
// rules. A clash that repeats a message is listed once.
func Clashes(subject Deploy, others []Deploy, live []model.Container) []model.DraftClash {
	if subject.Project == nil {
		return nil
	}
	sorted := append([]Deploy(nil), others...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var out []model.DraftClash
	seen := map[string]bool{}
	add := func(c clash) {
		if d := c.draftClash(); !seen[d.Message] {
			seen[d.Message] = true
			out = append(out, d)
		}
	}
	var here []Deploy // the others on subject's host, that have a compose project
	// owner names what holds a project: the app whose compose names it, or
	// the project itself (a live container nothing configured names). A live
	// container of an app's project is named like the app, so its clash and
	// the compose's clash of the same thing are listed once.
	owner := map[string]string{}
	for _, o := range sorted {
		if o.Name != subject.Name && o.Project != nil && o.Host == subject.Host {
			here = append(here, o)
			owner[o.projectName()] = "app " + o.Name
		}
	}
	var liveHere []model.Container
	for _, c := range live {
		if c.Project != subject.projectName() {
			liveHere = append(liveHere, c)
		}
	}
	clashContainerNames(subject, here, liveHere, owner, add)
	clashPorts(subject, here, liveHere, owner, add)
	clashBinds(subject, here, add)
	clashVolumes(subject, here, liveHere, owner, add)
	clashNetworks(subject, here, add)
	clashTraefik(subject, sorted, add)
	return out
}

// clash is one clash in the parts that both its message and its fields are made of.
type clash struct {
	kind     string
	blocking bool
	what     string // what the message calls the thing
	subject  string // what the field calls it
	verb     string // how the other has it: used, published, …
	owner    string // "app NAME" or "project NAME"
	at       string // where, after the owner in the message; "" to leave it out
	fix      string
	// hint is what the message says in place of fix; "" when it says fix.
	hint string
}

func (c clash) draftClash() model.DraftClash {
	hint := c.hint
	if hint == "" {
		hint = c.fix
	}
	return model.DraftClash{Kind: c.kind, Blocking: c.blocking,
		Message: fmt.Sprintf("%s is also %s by %s%s: %s", c.what, c.verb, c.owner, c.at, hint),
		Subject: c.subject, UsedBy: strings.TrimPrefix(c.owner, "app "), Fix: c.fix}
}

type clashAdd func(clash)

// ownerOf is the owner text of a project: its app, or the project itself.
func ownerOf(owner map[string]string, project string) string {
	if o, ok := owner[project]; ok {
		return o
	}
	return "project " + project
}

// clashContainerNames: a fixed container_name is one name per host.
func clashContainerNames(subj Deploy, here []Deploy, live []model.Container, owner map[string]string, add clashAdd) {
	for _, svc := range sortedServices(subj.Project) {
		name := subj.Project.Services[svc].ContainerName
		if name == "" {
			continue
		}
		taken := func(owner string) {
			add(clash{kind: ClashContainerName, blocking: true, what: fmt.Sprintf("container_name %q", name),
				subject: fmt.Sprintf("container name %q", name), verb: "used", owner: owner, at: " on host " + subj.Host,
				fix: "rename the container"})
		}
		for _, o := range here {
			for _, osvc := range sortedServices(o.Project) {
				if o.Project.Services[osvc].ContainerName == name {
					taken("app " + o.Name)
				}
			}
		}
		for _, c := range live {
			if c.Name == name {
				taken(ownerOf(owner, c.Project))
			}
		}
	}
}

// portSpan is a host port range one binding takes: its address, protocol and
// the owner that named it (an app, or a live project).
type portSpan struct {
	ip, proto, owner string
	lo, hi           int
}

// text is the binding as a person reads it, e.g. 127.0.0.1:8080/tcp.
func (p portSpan) text() string {
	s := fmt.Sprintf("%d", p.lo)
	if p.hi > p.lo {
		s = fmt.Sprintf("%d-%d", p.lo, p.hi)
	}
	if p.ip != "" {
		s = p.ip + ":" + s
	}
	return s + "/" + p.proto
}

// overlaps reports whether two bindings take the same host port: the same
// protocol, overlapping ranges, and addresses that meet.
func (p portSpan) overlaps(q portSpan) bool {
	return p.proto == q.proto && p.lo <= q.hi && q.lo <= p.hi &&
		addressesMeet(p.ip, q.ip)
}

// clashPorts: a published host port taken by a live container or claimed by
// another app's compose. A container-only port (host 0) takes no port.
func clashPorts(subj Deploy, here []Deploy, live []model.Container, owner map[string]string, add clashAdd) {
	var others []portSpan
	for _, o := range here {
		for _, svc := range sortedServices(o.Project) {
			others = appendSpans(others, o.Project.Services[svc].Ports, "app "+o.Name)
		}
	}
	for _, c := range live {
		others = appendSpans(others, c.Ports, ownerOf(owner, c.Project))
	}
	var mine []portSpan
	for _, svc := range sortedServices(subj.Project) {
		mine = appendSpans(mine, subj.Project.Services[svc].Ports, subj.Name)
	}
	for _, p := range mine {
		for _, q := range others {
			if p.overlaps(q) {
				port := "port " + p.text()
				add(clash{kind: ClashPort, blocking: true, what: port, subject: port, verb: "published", owner: q.owner,
					fix: "publish another host port"})
			}
		}
	}
}

// appendSpans adds the host bindings of ports (a container-only port adds
// nothing) with owner as their owner.
func appendSpans(out []portSpan, ports []model.Port, owner string) []portSpan {
	for _, p := range ports {
		if p.Host == 0 {
			continue
		}
		hi := p.Host
		if p.HostHi > p.Host {
			hi = p.HostHi
		}
		proto := p.Proto
		if proto == "" {
			proto = "tcp"
		}
		out = append(out, portSpan{ip: p.HostIP, proto: proto, owner: owner, lo: p.Host, hi: hi})
	}
	return out
}

// bindSource is the absolute host path of a short-syntax bind mount and
// whether it is read-only. "" for anything else (a named volume, a relative
// path, an anonymous volume).
func bindSource(mount string) (src string, readOnly bool) {
	if !strings.HasPrefix(mount, "/") {
		return "", false
	}
	parts := strings.SplitN(mount, ":", 3)
	if len(parts) < 2 {
		return "", false // an anonymous volume: the path is in the container
	}
	if len(parts) == 3 {
		for _, o := range strings.Split(parts[2], ",") {
			readOnly = readOnly || o == "ro"
		}
	}
	return path.Clean(parts[0]), readOnly
}

// clashBinds: an absolute bind source another app or draft also mounts on
// this host, when both write to it. When only subj writes it is listed without
// blocking, and a read-only mount of subj's can harm nobody.
func clashBinds(subj Deploy, here []Deploy, add clashAdd) {
	writer, reader := map[string]string{}, map[string]string{}
	for _, o := range here {
		for _, svc := range sortedServices(o.Project) {
			for _, v := range o.Project.Services[svc].Volumes {
				owner := writer
				src, ro := bindSource(v)
				if ro {
					owner = reader
				}
				if src != "" && owner[src] == "" {
					owner[src] = o.Name
				}
			}
		}
	}
	for _, svc := range sortedServices(subj.Project) {
		for _, v := range subj.Project.Services[svc].Volumes {
			src, ro := bindSource(v)
			switch {
			case src == "" || ro:
			case writer[src] != "":
				add(clash{kind: ClashBind, blocking: true, what: "bind source " + src, subject: src, verb: "mounted", owner: "app " + writer[src],
					fix: ownBind(subj)})
			case reader[src] != "":
				add(clash{kind: ClashBind, what: "bind source " + src, subject: src, verb: "read", owner: "app " + reader[src],
					fix: "make sure that it may see what this one writes", hint: "it sees what this one writes"})
			}
		}
	}
}

// ownBind is the fix of a bind that two write to. It names no path: the likely one may be
// the very folder that clashes. A folder in the checkout is no way out, as the checkout is
// thrown away and a remote host lacks it. A preview's change is on its branch, where a
// merge would move the data of the app itself.
func ownBind(subj Deploy) string {
	fix := "bind a folder of its own outside the checkout, or mount it read-only (:ro)"
	if subj.Override != "" {
		fix += ", on this branch only"
	}
	return fix
}

// mountedVolumes are the docker volume names d's services mount that d
// declares: an external volume under its real name, a named volume with an
// explicit name:. Other named volumes belong to the project alone.
func mountedVolumes(d Deploy) map[string]bool {
	out := map[string]bool{}
	for _, svc := range sortedServices(d.Project) {
		for _, v := range d.Project.Services[svc].Volumes {
			src, _, _ := strings.Cut(v, ":")
			if src == "" || strings.ContainsAny(src[:1], "/.~") {
				continue
			}
			spec, ok := d.Project.Volumes[src]
			switch {
			case ok && spec.External:
				out[volumeRealName(src, spec)] = true
			case ok && spec.RealName != "":
				out[spec.RealName] = true
			}
		}
	}
	return out
}

// volumeRealName is the docker name of a declared volume: its name:
// override, else its key.
func volumeRealName(key string, spec model.VolumeSpec) string {
	if spec.RealName != "" {
		return spec.RealName
	}
	return key
}

// clashVolumes: an external volume of subject that another app on this host
// mounts, or a live container of another project mounts.
func clashVolumes(subj Deploy, here []Deploy, live []model.Container, owner map[string]string, add clashAdd) {
	mine := mountedVolumes(subj)
	for _, key := range sortedKeys(subj.Project.Volumes) {
		spec := subj.Project.Volumes[key]
		name := volumeRealName(key, spec)
		if !spec.External || !mine[name] {
			continue
		}
		taken := func(owner string) {
			add(clash{kind: ClashVolume, blocking: true, what: "external volume " + name, subject: "volume " + name, verb: "used", owner: owner,
				fix: "use a volume of its own", hint: "give the draft its own volume"})
		}
		for _, o := range here {
			if mountedVolumes(o)[name] {
				taken("app " + o.Name)
			}
		}
		for _, c := range live {
			for _, v := range c.Volumes {
				if src, _, _ := strings.Cut(v, ":"); src == name {
					taken(ownerOf(owner, c.Project))
				}
			}
		}
	}
}

// clashNetworks lists the external networks subject shares with another app
// on this host. They are a fact to know, not a block.
func clashNetworks(subj Deploy, here []Deploy, add clashAdd) {
	mine := subj.Project.ExternalNetworksUsed()
	for _, o := range here {
		theirs := map[string]bool{}
		for _, n := range o.Project.ExternalNetworksUsed() {
			theirs[n] = true
		}
		for _, n := range mine {
			if theirs[n] {
				add(clash{kind: ClashNetwork, what: "external network " + n, subject: "network " + n, verb: "used", owner: "app " + o.Name,
					fix: "nothing to fix: shared on purpose", hint: "shared on purpose, not blocked"})
			}
		}
	}
}

// routerLabel is one Traefik router of a project: its kind and name, and the
// hostnames its rule's Host(...) matchers name (lower case, unquoted).
type routerLabel struct {
	kind, name string
	hosts      []string
}

// routerLabels are the routers of a project's services, in a fixed order.
func routerLabels(proj *model.ComposeProject) []routerLabel {
	var out []routerLabel
	for _, svc := range sortedServices(proj) {
		labels := proj.Services[svc].Labels
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			m := traefikRouter().FindStringSubmatch(k)
			if m == nil {
				continue
			}
			var hosts []string
			for _, h := range hostRule().FindAllStringSubmatch(labels[k], -1) {
				for _, arg := range strings.Split(h[1], ",") {
					if host := hostName(arg); host != "" {
						hosts = append(hosts, host)
					}
				}
			}
			out = append(out, routerLabel{kind: m[1], name: m[2], hosts: hosts})
		}
	}
	return out
}

// hostName is one argument of a Host(...) matcher as a hostname: spaces and
// the quotes (backtick, double, single) removed, lower case (DNS names are
// case-insensitive).
func hostName(arg string) string {
	return strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(arg), "`\"'")))
}

// clashTraefik: a router name or a Host(...) matcher another app's labels
// already have. The proxy is one for every host, so every app is compared.
func clashTraefik(subj Deploy, others []Deploy, add clashAdd) {
	routers := map[string]string{}
	hosts := map[string]string{}
	for _, o := range others {
		if o.Name == subj.Name || o.Project == nil {
			continue
		}
		for _, r := range routerLabels(o.Project) {
			routers[r.kind+"/"+r.name] = o.Name
			for _, h := range r.hosts {
				hosts[h] = o.Name
			}
		}
	}
	for _, r := range routerLabels(subj.Project) {
		if owner, ok := routers[r.kind+"/"+r.name]; ok {
			add(clash{kind: ClashRouter, blocking: true, what: fmt.Sprintf("traefik router %s (%s)", r.name, r.kind),
				subject: fmt.Sprintf("router %s (%s)", r.name, r.kind), verb: "used", owner: "app " + owner, fix: "rename the router"})
		}
		for _, h := range r.hosts {
			if owner, ok := hosts[h]; ok {
				add(clash{kind: ClashHostRule, blocking: true, what: "traefik host " + h, subject: "host " + h, verb: "routed", owner: "app " + owner,
					fix: "change the host name"})
			}
		}
	}
}

// sortedKeys is the keys of a volume declaration map, sorted.
func sortedKeys(m map[string]model.VolumeSpec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
