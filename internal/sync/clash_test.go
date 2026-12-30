package sync

import (
	"strconv"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// parseDeploy parses a compose text as a deploy of host, named name.
func parseDeploy(t *testing.T, name, host, compose string) Deploy {
	t.Helper()
	proj, err := ParseProject([]byte(compose), nil, name)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return Deploy{Name: name, Host: host, Project: proj}
}

// kinds lists the kinds of the clashes, blocking ones marked with "!".
func kinds(cl []model.DraftClash) []string {
	var out []string
	for _, c := range cl {
		k := c.Kind
		if c.Blocking {
			k = "!" + k
		}
		out = append(out, k)
	}
	return out
}

func wantKinds(t *testing.T, got []model.DraftClash, want ...string) {
	t.Helper()
	g := strings.Join(kinds(got), ",")
	w := strings.Join(want, ",")
	if g != w {
		t.Errorf("clashes = %s, want %s\n%+v", g, w, got)
	}
}

func TestClashContainerName(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    container_name: site\n")
	draftSame := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    container_name: site\n")
	draftOther := parseDeploy(t, "web-draft", "other", "services:\n  web:\n    image: nginx\n    container_name: site\n")
	draftFree := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    container_name: site2\n")

	wantKinds(t, Clashes(draftSame, []Deploy{app}, nil), "!container-name")
	wantKinds(t, Clashes(draftOther, []Deploy{app}, nil))
	wantKinds(t, Clashes(draftFree, []Deploy{app}, nil))
	live := []model.Container{{Name: "site", Project: "legacy"}}
	wantKinds(t, Clashes(draftFree, nil, live))
	// The subject's own project replaces its containers: not a clash.
	wantKinds(t, Clashes(draftSame, nil, []model.Container{{Name: "site", Project: "web-draft"}}))
}

func TestClashPorts(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	subj := func(ports string) Deploy {
		return parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    ports: "+ports+"\n")
	}
	cases := []struct {
		name  string
		ports string
		live  []model.Container
		want  string
	}{
		{"same port", `["8080:80"]`, nil, "!port"},
		{"other port", `["8081:80"]`, nil, ""},
		{"other protocol", `["8080:80/udp"]`, nil, ""},
		{"range over it", `["8000-8100:80-180"]`, nil, "!port"},
		{"container-only port", `["80"]`, nil, ""},
		{"wildcard against an address", `["10.0.0.1:8080:80"]`, nil, "!port"},
		{"wildcard meets an address", `["127.0.0.1:8080:80"]`, nil, "!port"},
		{"live container", `["9000:80"]`, []model.Container{{Name: "x", Project: "legacy",
			Ports: []model.Port{{Host: 9000, Ctl: 80, Proto: "tcp"}}}}, "!port"},
		{"own live container", `["9000:80"]`, []model.Container{{Name: "x", Project: "web-draft",
			Ports: []model.Port{{Host: 9000, Ctl: 80, Proto: "tcp"}}}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Clashes(subj(c.ports), []Deploy{app}, c.live)
			if c.want == "" {
				wantKinds(t, got)
				return
			}
			wantKinds(t, got, c.want)
		})
	}
}

func TestClashPortsOtherAddresses(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    ports: [\"127.0.0.1:8080:80\"]\n")
	draft := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    ports: [\"10.0.0.1:8080:80\"]\n")
	wantKinds(t, Clashes(draft, []Deploy{app}, nil))
}

func TestClashLiveOfAComposeNamedProjectIsListedOnce(t *testing.T) {
	app := parseDeploy(t, "web", "h", "name: shop\nservices:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	draft := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	live := []model.Container{{Name: "shop-web-1", Project: "shop", Ports: []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp"}}}}
	wantKinds(t, Clashes(draft, []Deploy{app}, live), "!port")
	wantKinds(t, Clashes(draft, nil, live), "!port")
}

// The two address families do not meet: a wildcard takes only its own.
func TestClashPortsFamilies(t *testing.T) {
	deploy := func(name, ip string) Deploy {
		return parseDeploy(t, name, "h", "services:\n  web:\n    image: nginx\n    ports: [{target: 80, published: \"8080\", host_ip: \""+ip+"\"}]\n")
	}
	for _, c := range []struct{ a, b, want string }{
		{"[::]", "127.0.0.1", ""},
		{"::", "0.0.0.0", ""},
		{"[::]", "::1", "!port"},
		{"[::]", "::", "!port"},
		{"[::]", "", "!port"},
		{"0.0.0.0", "127.0.0.1", "!port"},
		// An IPv4 address written as IPv6 binds the IPv4 one.
		{"0.0.0.0", "[::ffff:127.0.0.1]", "!port"},
		{"127.0.0.1", "::ffff:127.0.0.1", "!port"},
		{"::ffff:0.0.0.0", "127.0.0.1", "!port"},
		{"[::]", "::ffff:127.0.0.1", ""},
		{"[::1]", "::1", "!port"},
	} {
		got := Clashes(deploy("draft", c.a), []Deploy{deploy("web", c.b)}, nil)
		if k := strings.Join(kinds(got), ","); k != c.want {
			t.Errorf("%q against %q: %q, want %q", c.a, c.b, k, c.want)
		}
	}
}

func TestClashPortMessageNamesOwner(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	draft := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	cl := Clashes(draft, []Deploy{app}, nil)
	if len(cl) != 1 || !strings.Contains(cl[0].Message, "app web") || !strings.Contains(cl[0].Message, "8080/tcp") {
		t.Errorf("message = %+v, want the owner app web and the port", cl)
	}
}

func TestClashTraefik(t *testing.T) {
	app := parseDeploy(t, "web", "h", `services:
  web:
    image: nginx
    labels:
      traefik.http.routers.site.rule: "Host(`+"`a.example`"+`)"
`)
	cases := []struct {
		name, labels string
		want         string
	}{
		{"router name", "traefik.http.routers.site.rule: \"Host(`b.example`)\"", "!traefik-router"},
		{"host rule", "traefik.http.routers.other.rule: \"Host(`a.example`)\"", "!traefik-host"},
		{"host rule with spaces", "traefik.http.routers.other.rule: \"Host( `a.example` )\"", "!traefik-host"},
		{"other host", "traefik.http.routers.other.rule: \"Host(`c.example`)\"", ""},
		{"tcp router of the same name is another router", "traefik.tcp.routers.site.rule: \"HostSNI(`a.example`)\"", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			draft := parseDeploy(t, "web-draft", "other", "services:\n  web:\n    image: nginx\n    labels:\n      "+c.labels+"\n")
			got := Clashes(draft, []Deploy{app}, nil)
			if c.want == "" {
				wantKinds(t, got)
				return
			}
			wantKinds(t, got, c.want)
		})
	}
}

func TestClashBindSources(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    volumes: [\"/srv/data:/var/lib/data\"]\n")
	subj := func(host, vol string) Deploy {
		return parseDeploy(t, "web-draft", host, "services:\n  web:\n    image: nginx\n    volumes: [\""+vol+":/data\"]\n")
	}
	wantKinds(t, Clashes(subj("h", "/srv/data"), []Deploy{app}, nil), "!bind-mount")
	wantKinds(t, Clashes(subj("h", "/srv/data/"), []Deploy{app}, nil), "!bind-mount")
	wantKinds(t, Clashes(subj("h", "/srv/other"), []Deploy{app}, nil))
	wantKinds(t, Clashes(subj("h", "./data"), []Deploy{app}, nil))
	wantKinds(t, Clashes(subj("other", "/srv/data"), []Deploy{app}, nil))
	// The path of an anonymous volume is in the container, not on the host.
	anon := parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    volumes: [/srv/data]\n")
	wantKinds(t, Clashes(anon, []Deploy{app}, nil))
	wantKinds(t, Clashes(subj("h", "/srv/data"), []Deploy{anon}, nil))
	cl := Clashes(subj("h", "/srv/data"), []Deploy{app}, nil)
	if len(cl) != 1 || !strings.Contains(cl[0].Message, "outside the checkout, or mount it read-only (:ro)") || strings.Contains(cl[0].Message, "branch") {
		t.Errorf("message = %+v, want the way out", cl)
	}
	preview := subj("h", "/srv/data")
	preview.Override = preview.Name
	if cl = Clashes(preview, []Deploy{app}, nil); len(cl) != 1 || !strings.HasSuffix(cl[0].Fix, ", on this branch only") {
		t.Errorf("a preview's clash = %+v, want the branch named", cl)
	}
}

// TestClashBindSourcesReadOnly: only two writers fight over a folder. A media
// folder one app fills and another reads, or docker's socket, is shared freely.
func TestClashBindSourcesReadOnly(t *testing.T) {
	mounts := map[string]string{
		"rw":      `"/srv/media:/media"`,
		"ro":      `"/srv/media:/media:ro"`,
		"ro,z":    `"/srv/media:/media:z,ro"`,
		"long ro": `{type: bind, source: /srv/media, target: /media, read_only: true}`,
		"ro path": `"/srv/media:/ro"`, // writes: only the mode counts
	}
	deploy := func(name, mount string) Deploy {
		return parseDeploy(t, name, "h", "services:\n  web:\n    image: nginx\n    volumes: ["+mounts[mount]+"]\n")
	}
	for _, c := range []struct {
		subj, other string
		want        []string
	}{
		{"ro", "ro", nil},
		{"ro", "rw", nil},
		{"ro,z", "rw", nil},
		{"long ro", "rw", nil},
		{"rw", "ro", []string{"bind-mount"}},
		{"rw", "rw", []string{"!bind-mount"}},
		{"ro path", "rw", []string{"!bind-mount"}},
	} {
		t.Run(c.subj+" with "+c.other, func(t *testing.T) {
			wantKinds(t, Clashes(deploy("new", c.subj), []Deploy{deploy("old", c.other)}, nil), c.want...)
		})
	}
	// A reader listed first must not hide the writer.
	wantKinds(t, Clashes(deploy("new", "rw"), []Deploy{deploy("a", "ro"), deploy("b", "rw")}, nil), "!bind-mount")
}

func TestClashExternalVolumes(t *testing.T) {
	app := parseDeploy(t, "web", "h", `services:
  web:
    image: nginx
    volumes: ["shared:/data"]
volumes:
  shared:
    external: true
    name: shared_data
`)
	subj := func(decl string) Deploy {
		return parseDeploy(t, "web-draft", "h", "services:\n  web:\n    image: nginx\n    volumes: [\"data:/data\"]\nvolumes:\n  data:\n"+decl)
	}
	ext := "    external: true\n    name: shared_data\n"
	wantKinds(t, Clashes(subj(ext), []Deploy{app}, nil), "!external-volume")
	// A draft's own volume is not the app's: no clash.
	wantKinds(t, Clashes(subj("    external: true\n    name: mine\n"), []Deploy{app}, nil))
	live := []model.Container{{Name: "x", Project: "legacy", Volumes: []string{"shared_data:/data"}}}
	wantKinds(t, Clashes(subj(ext), nil, live), "!external-volume")
}

func TestClashExternalNetworksAreListed(t *testing.T) {
	const proxy = "services:\n  web:\n    image: nginx\n    networks: [proxy]\nnetworks:\n  proxy:\n    external: true\n"
	app := parseDeploy(t, "web", "h", proxy)
	draft := parseDeploy(t, "web-draft", "h", proxy)
	wantKinds(t, Clashes(draft, []Deploy{app}, nil), "external-network")
	if cl := Clashes(draft, []Deploy{app}, nil); cl[0].Blocking {
		t.Errorf("a shared external network must not block: %+v", cl)
	}
	wantKinds(t, Clashes(parseDeploy(t, "web-draft", "other", proxy), []Deploy{app}, nil))
}

func TestClashNoProjectNoClash(t *testing.T) {
	app := parseDeploy(t, "web", "h", "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n")
	wantKinds(t, Clashes(Deploy{Name: "web-draft", Host: "h"}, []Deploy{app}, nil))
	// An app without a loaded project is not compared (nothing deploys yet).
	wantKinds(t, Clashes(app, []Deploy{{Name: "x", Host: "h"}}, nil))
}

// TestClashTraefikHosts: every hostname of a Host(...) matcher is compared, on
// its own, case-insensitively and whatever quotes it has; the clash names it.
func TestClashTraefikHosts(t *testing.T) {
	compose := func(name, rule string) Deploy {
		t.Helper()
		labels := "[" + strconv.Quote("traefik.http.routers."+name+".rule="+rule) + "]"
		return parseDeploy(t, name, "h", "services:\n  web:\n    image: nginx\n    labels: "+labels+"\n")
	}
	cases := []struct {
		name, app, draft string
		host             string // the hostname the clash names, "" for none
	}{
		{"one of several hosts", "Host(`shop.example.com`,`www.shop.example.com`)", "Host(`www.shop.example.com`)", "www.shop.example.com"},
		{"double quotes, other case", "Host(`shop.example.com`)", `Host("Shop.example.com")`, "shop.example.com"},
		{"single quotes", "Host('shop.example.com')", "Host(`shop.example.com`)", "shop.example.com"},
		{"joined matchers", "Host(`shop.example.com`) || Host(`blog.example.com`)", "Host(`blog.example.com`)", "blog.example.com"},
		{"other hosts", "Host(`shop.example.com`,`www.shop.example.com`)", "Host(`other.example.com`)", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			app := compose("shop", c.app)
			draft := compose("draft", c.draft)
			cl := Clashes(draft, []Deploy{app}, nil)
			if c.host == "" {
				wantKinds(t, cl)
				return
			}
			wantKinds(t, cl, "!traefik-host")
			if len(cl) == 1 && !strings.Contains(cl[0].Message, c.host) {
				t.Errorf("message %q does not name host %s", cl[0].Message, c.host)
			}
		})
	}
}

// TestClashFields: every kind of clash, its message as older clients read it and the same
// in fields.
func TestClashFields(t *testing.T) {
	shop := parseDeploy(t, "shop", "h", `services:
  web:
    image: nginx
    container_name: x
    ports: ["3000:80"]
    volumes: ["/srv/data:/data", "/srv/conf:/conf:ro", "cache:/cache"]
    networks: [proxy]
    labels:
      traefik.http.routers.x.rule: Host(`+"`x.example.net`"+`)
volumes:
  cache: {external: true}
networks:
  proxy: {external: true}
`)
	draft := shop
	draft.Name = "shop-draft"
	draft.Project = parseDeploy(t, "shop-draft", "h", `services:
  web:
    image: nginx
    container_name: x
    ports: ["3000:80", "4000:81"]
    volumes: ["/srv/data:/data", "/srv/conf:/conf", "cache:/cache"]
    networks: [proxy]
    labels:
      traefik.http.routers.x.rule: Host(`+"`x.example.net`"+`)
volumes:
  cache: {external: true}
networks:
  proxy: {external: true}
`).Project
	live := []model.Container{{Name: "x", Project: "legacy", Volumes: []string{"cache:/c"}, Ports: []model.Port{{Host: 4000, Ctl: 81, Proto: "tcp"}}}}
	want := []model.DraftClash{
		{Kind: ClashContainerName, Blocking: true, Message: `container_name "x" is also used by app shop on host h: rename the container`,
			Subject: `container name "x"`, UsedBy: "shop", Fix: "rename the container"},
		{Kind: ClashContainerName, Blocking: true, Message: `container_name "x" is also used by project legacy on host h: rename the container`,
			Subject: `container name "x"`, UsedBy: "project legacy", Fix: "rename the container"},
		{Kind: ClashPort, Blocking: true, Message: "port 3000/tcp is also published by app shop: publish another host port",
			Subject: "port 3000/tcp", UsedBy: "shop", Fix: "publish another host port"},
		{Kind: ClashPort, Blocking: true, Message: "port 4000/tcp is also published by project legacy: publish another host port",
			Subject: "port 4000/tcp", UsedBy: "project legacy", Fix: "publish another host port"},
		{Kind: ClashBind, Message: "bind source /srv/conf is also read by app shop: it sees what this one writes",
			Subject: "/srv/conf", UsedBy: "shop", Fix: "make sure that it may see what this one writes"},
		{Kind: ClashBind, Blocking: true, Message: "bind source /srv/data is also mounted by app shop: bind a folder of its own outside the checkout, or mount it read-only (:ro)",
			Subject: "/srv/data", UsedBy: "shop", Fix: "bind a folder of its own outside the checkout, or mount it read-only (:ro)"},
		{Kind: ClashVolume, Blocking: true, Message: "external volume cache is also used by app shop: give the draft its own volume",
			Subject: "volume cache", UsedBy: "shop", Fix: "use a volume of its own"},
		{Kind: ClashVolume, Blocking: true, Message: "external volume cache is also used by project legacy: give the draft its own volume",
			Subject: "volume cache", UsedBy: "project legacy", Fix: "use a volume of its own"},
		{Kind: ClashNetwork, Message: "external network proxy is also used by app shop: shared on purpose, not blocked",
			Subject: "network proxy", UsedBy: "shop", Fix: "nothing to fix: shared on purpose"},
		{Kind: ClashRouter, Blocking: true, Message: "traefik router x (http) is also used by app shop: rename the router",
			Subject: "router x (http)", UsedBy: "shop", Fix: "rename the router"},
		{Kind: ClashHostRule, Blocking: true, Message: "traefik host x.example.net is also routed by app shop: change the host name",
			Subject: "host x.example.net", UsedBy: "shop", Fix: "change the host name"},
	}
	got := Clashes(draft, []Deploy{shop}, live)
	if len(got) != len(want) {
		t.Fatalf("%d clashes, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("clash %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}
