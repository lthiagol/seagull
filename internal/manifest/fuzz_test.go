package manifest

import (
	"cmp"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// composeSeeds are realistic compose files, then malformed ones. They run as
// plain tests in make ci and are the start of every fuzz run.
var composeSeeds = []string{
	`
x-base: &base
  restart: unless-stopped
  environment: &env
    TZ: UTC
    LOG_LEVEL: info
services:
  web:
    <<: *base
    image: nginx:1.27-alpine
    ports:
      - "8080:80"
      - "127.0.0.1:9090:90/udp"
      - "443"
      - "8000-8002:8000-8002"
      - "9000-9001"
      - target: 7000
        published: 70
        protocol: tcp
        host_ip: 0.0.0.0
    environment:
      <<: *env
      EXTRA: "${EXTRA:-fallback}"
    networks: [front, back]
    depends_on:
      db:
        condition: service_healthy
    volumes:
      - data:/var/lib/data
      - ./conf:/etc/app:ro
  db:
    image: postgres:16
    environment:
      - POSTGRES_PASSWORD=$$secret
      - PGDATA
      - EMPTY=
    networks:
      back: {}
    command: ["postgres", "-c", "max_connections=200"]
networks:
  front:
  back:
    external: true
    name: legacy_back
volumes:
  data:
`,
	`
name: shop
services:
  api:
    image: "${REGISTRY:-docker.io}/api:${TAG:-latest}"
    command: sh -c "echo ${MSG:-${FALLBACK:-hi}}; sleep 1"
    environment:
      DSN: "postgres://${DB_USER:-app}:$$pw@db/app"
      NOVALUE:
      LIT: 'single $$ quoted'
    ports:
      - "${HOST_PORT:-8080}:8080"
    depends_on: [db]
  db:
    image: busybox
    entrypoint: ["/bin/sh", "-c"]
`,
	`
services:
  proxy:
    image: traefik:v3
    networks:
      edge:
        aliases: [proxy]
      internal:
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - certs:/certs
networks:
  edge:
    external:
      name: web-edge
  internal: {}
volumes:
  certs:
    external: true
`,
	`
services:
  worker:
    image: alpine:3.20
    environment:
      A: 1
      B: null
      C: ""
      D:
    labels:
      com.example.team: core
      com.example.empty:
    restart: "no"
    container_name: worker-1
    command: "sh -c 'exit 0'"
`,
	`
services:
  app:
    image: app
    environment:
      - DEBUG
      - MODE=prod
      - "URL=http://x/?a=b#frag"
      - EMPTY=
    env_file: [.env]
`,
	`
services:
  media:
    image: plex
    ports:
      - "32400:32400/tcp"
      - "1900:1900/udp"
      - "10000-10010:10000-10010/udp"
      - "3478:3478/udp"
      - "49152-49155"
      - "127.0.0.1::8080"
      - target: 8080
        published: 0
      - target: 53
        published: "5300-5301"
        protocol: UDP
`,
	`
x-logging: &logging
  driver: json-file
  options: {max-size: "10m"}
services:
  app:
    image: app
    logging: *logging
    configs:
      - source: appcfg
        target: /etc/app.conf
    secrets: [dbpass]
configs:
  appcfg:
    file: ./app.conf
secrets:
  dbpass:
    external: true
`,
	`
services:
  a:
    image: x
`,
	`
name: legacy
services:
  cache:
    image: redis:7
    entrypoint: redis-server --appendonly yes
    restart: always
    depends_on:
      - sentinel
    networks: [default]
  sentinel:
    image: redis:7
`,
	"services:\n  web:\n    ports: [\"8000-8010:80/\", \"80:80\", \"80:80/tcp\"]\n    command: a 'b\n",
	"services:\n  web:\n    environment: {A: 022, B: 2024-01-02, C: .5}\n    labels: [a=b, a]\n",
	"services:\n  web:\n    ports: \"80:80\"\n",
	"services: {}\n",
	"services:\n  web:\n    depends_on: db\n",
	"services:\n  web:\n    image: ${MISSING:?need an image}\n",
	"services: [\n",
	"services:\n  a: &x {image: a}\n  b: *nope\n",
	"services:\n  web:\n    networks:\n      - \"a\"\n    ports:\n      - \"1-2:3\"\n",
}

// dotenvSeeds pair with composeSeeds (cycled): the .env forms compose reads.
var dotenvSeeds = []string{
	"A=1\nB=${A}-x\n",
	"export NAME=\"a\\\"b\\\\ \\$ \\n\"\n",
	"K='single $A'\nV=\"${K}\" # comment\nW=plain # tail\n",
	"",
	"=novalue\n  spaced  =  val  \n#c\nbad line\n",
	"X=${Y:-d}\nY=\n",
	"\ufeffA: 1\nPEM=\"l1\nl2\"\nS='it\\'s\n' B=2\n",
	"A=\"open\nB=\"x\"\nC='C:\\'\nD=${\n",
}

func FuzzParseCompose(f *testing.F) {
	for i, s := range composeSeeds {
		f.Add([]byte(s), []byte(dotenvSeeds[i%len(dotenvSeeds)]))
	}
	f.Fuzz(func(t *testing.T, data, dotenv []byte) {
		if len(data) > 64<<10 {
			t.Skip()
		}
		p1, err1 := ParseComposeWithEnv(data, ParseDotEnv(dotenv), "p")
		p2, err2 := ParseComposeWithEnv(data, ParseDotEnv(dotenv), "p")
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("parse twice: first error %v, second error %v", err1, err2)
		}
		if err1 != nil {
			return
		}
		if !reflect.DeepEqual(p1, p2) {
			t.Fatalf("two parses of the same bytes differ:\n%+v\n%+v", p1, p2)
		}
		checkComposeInvariants(t, p1)
	})
}

// checkComposeInvariants is what every successful parse must satisfy,
// whatever the input.
func checkComposeInvariants(t *testing.T, p *model.ComposeProject) {
	t.Helper()
	if len(p.Services) == 0 {
		t.Fatal("parsed project has no services")
	}
	if len(p.Specs) != len(p.Services) {
		t.Fatalf("Specs has %d services, want %d", len(p.Specs), len(p.Services))
	}
	for name, svc := range p.Services {
		if _, ok := p.Specs[name]; !ok {
			t.Fatalf("service %q has no Specs entry", name)
		}
		for i, port := range svc.Ports {
			if i > 0 && port == svc.Ports[i-1] {
				t.Fatalf("service %q: port %+v is listed twice", name, port)
			}
			if port.Ctl < 1 || port.Ctl > 65535 {
				t.Fatalf("service %q: container port %d out of range", name, port.Ctl)
			}
			if port.Host < 0 || port.Host > 65535 {
				t.Fatalf("service %q: host port %d out of range", name, port.Host)
			}
			if port.HostHi != 0 && port.HostHi <= port.Host {
				t.Fatalf("service %q: host range %d..%d is not ascending", name, port.Host, port.HostHi)
			}
			if port.Proto == "" {
				t.Fatalf("service %q: port %+v has no protocol", name, port)
			}
			if port.Proto != strings.ToLower(port.Proto) {
				t.Fatalf("service %q: protocol %q is not lower-case", name, port.Proto)
			}
		}
		if !sort.StringsAreSorted(svc.Volumes) {
			t.Fatalf("service %q: Volumes not sorted: %q", name, svc.Volumes)
		}
		if !sort.StringsAreSorted(svc.Networks) {
			t.Fatalf("service %q: Networks not sorted: %q", name, svc.Networks)
		}
		if !sort.StringsAreSorted(svc.DependsOn) {
			t.Fatalf("service %q: DependsOn not sorted: %q", name, svc.DependsOn)
		}
	}
}

func FuzzParseDotEnv(f *testing.F) {
	for _, s := range dotenvSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		a := ParseDotEnv(data)
		b := ParseDotEnv(data)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("two parses of the same bytes differ:\n%v\n%v", a, b)
		}
		for k := range a {
			if k == "" || strings.TrimSpace(k) != k {
				t.Fatalf("key %q is empty or has surrounding spaces", k)
			}
		}
	})
}

func FuzzInterpolate(f *testing.F) {
	for _, c := range [][2]string{
		{"", ""},
		{"plain text", "x"},
		{"$V", "x"},
		{"${V}", "a$b"},
		{"$$V", "$V"},
		{"a ${V:-d} b", ""},
		{"${V}-${V}", "${V}"},
		{"a:-b", "x"},
		{"a+b?c-d", ""},
	} {
		f.Add(c[0], c[1])
	}
	f.Fuzz(func(t *testing.T, s, val string) {
		env := map[string]string{"V": val}
		if !strings.Contains(s, "$") {
			got, err := interpolateString(s, env)
			if err != nil || got != s {
				t.Fatalf("interpolate(%q) = %q, %v; want unchanged", s, got, err)
			}
		}
		// Every literal $ doubled must come back as the original text.
		got, err := interpolateString(strings.ReplaceAll(s, "$", "$$"), env)
		if err != nil || got != s {
			t.Fatalf("escaped interpolate(%q) = %q, %v; want %q", s, got, err, s)
		}
		// The value is inserted as is: a $ in it is not expanded again.
		got, err = interpolateString("${V}", env)
		if err != nil || got != val {
			t.Fatalf("interpolate(${V}) with V=%q = %q, %v", val, got, err)
		}
		// Plain text after an operator is its argument whole, whatever other
		// operators it holds.
		if strings.ContainsAny(s, "${}\n") {
			return
		}
		for _, c := range []struct {
			expr, want string
			fails      bool
		}{
			{"${V-" + s + "}", val, false},
			{"${V:-" + s + "}", cmp.Or(val, s), false},
			{"${V+" + s + "}", s, false},
			{"${V?" + s + "}", val, false},
			{"${V:?" + s + "}", val, val == ""},
			{"${U-" + s + "}", s, false},
			{"${U:-" + s + "}", s, false},
			{"${U+" + s + "}", "", false},
			{"${U:+" + s + "}", "", false},
			{"${U?" + s + "}", "", true},
			{"${U:?" + s + "}", "", true},
		} {
			got, err := interpolateString(c.expr, env)
			if got != c.want || (err != nil) != c.fails {
				t.Fatalf("interpolate(%q) with V=%q = %q, %v; want %q, an error: %v", c.expr, val, got, err, c.want, c.fails)
			}
		}
	})
}
