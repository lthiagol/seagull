package sync

import (
	"net/netip"
	"sort"
	"strings"

	"github.com/lthiagol/seagull/internal/model"
)

// Normalization makes desired-state volume/network specs comparable with
// what the docker daemon reports, mirroring compose's own rewriting:
//
//   - relative bind sources resolve against the compose file directory
//   - named volumes get the name compose gives them: the explicit `name:`
//     override, the literal name when declared external, otherwise
//     <project>_<name>
//   - volume modes collapse to the RW bit: relabel (z/Z) and propagation
//     (rshared/rslave) flags change daemon-side behavior the daemon does not
//     report back per-mount, and comparing them would fabricate drift
//   - internal networks are attached under their project-prefixed name,
//     external networks keep their (possibly aliased) name
//
// Both sides of every comparison go through these helpers (desired state in
// the diff engine, live state in the mem simulator), so the mock and the
// reconciler cannot disagree.

// NormalizeVolumes rewrites a service's volume list to comparable form.
func NormalizeVolumes(project, composeDir string, proj *model.ComposeProject, volumes []string) []string {
	out := make([]string, 0, len(volumes))
	for _, v := range volumes {
		parts := strings.SplitN(v, ":", 3)
		if len(parts) < 2 {
			continue // malformed / anonymous: nothing to compare
		}
		src, dst := parts[0], parts[1]
		mode := ""
		if len(parts) == 3 {
			mode = volumeMode(parts[2])
		}
		if isBindPath(src) {
			// bind: ~ expands to home, relative (., .., ./x) resolves
			// against the compose file dir, absolute is kept as-is
			src = resolveBindSource(composeDir, src)
		} else {
			// named volume: compose names it per the top-level declaration
			src = namedVolumeName(project, proj, src)
		}
		out = append(out, src+":"+dst+mode)
	}
	sort.Strings(out)
	return out
}

// volumeMode reduces a mode string to what the daemon reports per mount:
// the RW bit. Relabel (z/Z) and propagation (rshared/rslave/private) flags
// are not visible in Mount RW, so comparing them would fabricate drift.
func volumeMode(mode string) string {
	if mode == "" || mode == "rw" {
		return ""
	}
	for _, f := range strings.Split(mode, ",") {
		if f == "ro" {
			return ":ro"
		}
	}
	return ""
}

func namedVolumeName(project string, proj *model.ComposeProject, name string) string {
	if proj != nil {
		if spec, ok := proj.Volumes[name]; ok {
			if spec.RealName != "" {
				return spec.RealName
			}
			if spec.External {
				return name
			}
		}
	}
	return project + "_" + name
}

// NormalizeNetworks rewrites a service's network list to the names the
// daemon attaches. A declared RealName (explicit `name:` or external alias)
// always wins; external networks without one keep their key; internal
// networks get the compose default <project>_<name> prefix. Services with
// no networks are left empty: compose may attach the project default or use
// network_mode (e.g. host), which the diff deliberately does not guess
// about.
func NormalizeNetworks(project string, proj *model.ComposeProject, svc model.Service) []string {
	if len(svc.Networks) == 0 {
		return nil
	}
	out := make([]string, 0, len(svc.Networks))
	for _, n := range svc.Networks {
		if proj != nil {
			if spec, ok := proj.Networks[n]; ok {
				if spec.RealName != "" {
					out = append(out, spec.RealName)
					continue
				}
				if spec.External {
					out = append(out, n)
					continue
				}
			}
		}
		out = append(out, project+"_"+n)
	}
	sort.Strings(out)
	return out
}

// NormalizeRestart canonicalizes a restart policy to what the docker runtime
// reports: compose splits "on-failure:N" into a name and a retry count, and a
// count of 0 means unlimited, i.e. plain "on-failure".
func NormalizeRestart(policy string) string {
	if name, n, ok := strings.Cut(policy, ":"); ok && name == "on-failure" {
		if n == "" || strings.TrimLeft(n, "0") == "" {
			return name
		}
		return name + ":" + strings.TrimLeft(n, "0")
	}
	return policy
}

// NormalizeService returns a copy of svc with volumes and networks in
// comparable form.
func NormalizeService(project, composeDir string, proj *model.ComposeProject, svc model.Service) model.Service {
	svc.Volumes = NormalizeVolumes(project, composeDir, proj, svc.Volumes)
	svc.Networks = NormalizeNetworks(project, proj, svc)
	svc.Restart = NormalizeRestart(svc.Restart)
	return svc
}

// isWildcardIP reports whether a host IP means "all interfaces" (the
// daemon reports 0.0.0.0 and/or :: for a binding without a host IP).
func isWildcardIP(ip string) bool {
	switch ip {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}

// plainIP drops the brackets compose allows around the IPv6 wildcard; the
// daemon reports it without them.
func plainIP(ip string) string {
	if ip == "[::]" {
		return "::"
	}
	return ip
}

// familyTwins finds the desired entries that differ only in host IP 0.0.0.0
// and ::. It returns for each entry the index of its twin, or -1.
func familyTwins(ports []model.Port) []int {
	twins := func(a, b model.Port) bool {
		ipA, ipB := plainIP(a.HostIP), plainIP(b.HostIP)
		a.HostIP, b.HostIP = "", ""
		return a == b && (ipA == "0.0.0.0" && ipB == "::" || ipA == "::" && ipB == "0.0.0.0")
	}
	twin := make([]int, len(ports))
	for i := range ports {
		twin[i] = -1
		for j := range i {
			if twin[j] < 0 && twins(ports[i], ports[j]) {
				twin[i], twin[j] = j, i
				break
			}
		}
	}
	return twin
}

// NormalizeLivePorts collapses the daemon's per-family entries for one
// all-interfaces binding (0.0.0.0 and :: for the same host port, container
// port and protocol) into a single entry. A lone wildcard keeps its IP; a
// v4+v6 pair becomes HostIP "". Explicit addresses pass through.
func NormalizeLivePorts(ports []model.Port) []model.Port {
	type key struct {
		host, ctl int
		proto     string
	}
	seen := map[key]int{}
	var out []model.Port
	for _, p := range ports {
		if !isWildcardIP(p.HostIP) {
			out = append(out, p)
			continue
		}
		p.HostIP = plainIP(p.HostIP)
		k := key{p.Host, p.Ctl, p.Proto}
		if i, ok := seen[k]; ok {
			if out[i].HostIP != p.HostIP {
				out[i].HostIP = ""
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, p)
	}
	return out
}

// ReportedPorts renders desired ports the way the daemon reports them
// (runtime/mem uses it): a binding without a host IP appears once per
// address family, a container-only port gets an ephemeral host port from
// next, and a host range binds the lowest port in its span not already
// used on the same address (exact ports are placed first). An ephemeral
// 0.0.0.0 and :: pair shares one host port.
func ReportedPorts(ports []model.Port, next func() int) []model.Port {
	var bound []model.Port
	free := func(p model.Port) bool {
		for _, b := range bound {
			if b.Host == p.Host && b.Proto == p.Proto && addressesMeet(b.HostIP, p.HostIP) {
				return false
			}
		}
		return true
	}
	twin := familyTwins(ports)
	host := make([]int, len(ports)) // the host port each entry got
	var out []model.Port
	bind := func(i int, p model.Port) {
		host[i] = p.Host
		p.HostIP = plainIP(p.HostIP)
		bound = append(bound, p)
		if p.HostIP == "" {
			v4, v6 := p, p
			v4.HostIP, v6.HostIP = "0.0.0.0", "::"
			out = append(out, v4, v6)
			return
		}
		out = append(out, p)
	}
	for i, p := range ports {
		if p.HostHi != 0 {
			continue
		}
		if p.Host == 0 {
			if j := twin[i]; j >= 0 && j < i {
				p.Host = host[j]
			} else {
				p.Host = next()
			}
		}
		bind(i, p)
	}
	for i, p := range ports {
		if p.HostHi == 0 {
			continue
		}
		hi := p.HostHi
		p.HostHi = 0
		for lo := p.Host; !free(p); p.Host++ {
			if p.Host == hi {
				p.Host = lo // all taken: the daemon would refuse
				break
			}
		}
		bind(i, p)
	}
	return out
}

// boundIP is a host IP in one form: without brackets, and an IPv4 address written
// as IPv6 (::ffff:127.0.0.1) as the IPv4 address that it binds.
func boundIP(ip string) string {
	ip = strings.TrimSuffix(strings.TrimPrefix(ip, "["), "]")
	if a, err := netip.ParseAddr(ip); err == nil {
		return a.Unmap().String()
	}
	return ip
}

// addressesMeet reports whether two host IPs cannot both bind one port: the
// same address, or a wildcard and an address of its family. No host IP is the
// wildcard of both families.
func addressesMeet(a, b string) bool {
	a, b = boundIP(a), boundIP(b)
	if a == b || a == "" || b == "" {
		return true
	}
	v6 := strings.Contains(a, ":")
	return v6 == strings.Contains(b, ":") && (isWildcardIP(a) || isWildcardIP(b))
}
