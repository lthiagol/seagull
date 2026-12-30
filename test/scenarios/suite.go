// Package scenarios holds the shared integration suite. Every scenario runs
// unchanged against the in-memory runtime (mock, default, no docker needed)
// and against the real docker runtime (skipped when no daemon). The suite is
// the contract between the mock and reality: if real docker diverges from
// mem, these tests catch it here.
package scenarios

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/docker"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/sync"
)

// twoService is the base app: web (nginx) + db (busybox sidecar).
func twoService(hostPort int) string {
	return fmt.Sprintf(`services:
  web:
    image: nginx:1.27-alpine
    ports:
      - "127.0.0.1:%d:80"
    environment:
      - FOO=bar
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`, hostPort)
}

// profileCompose has a service that runs only with the debug profile.
const profileCompose = `services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
  debug:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    profiles: [debug]
`

// wantServices checks that the live containers are one of each named service.
func wantServices(want ...string) func(*testing.T, []model.Container) {
	return func(t *testing.T, live []model.Container) {
		t.Helper()
		var got []string
		for _, c := range live {
			got = append(got, c.Service)
		}
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("live services %q, want %q", got, want)
		}
	}
}

type scenario struct {
	name       string
	compose    string            // desired state
	seed       string            // optional compose applied first (empty = fresh host)
	secretEnv  string            // if set, injected as .env next to the compose file
	extraFiles map[string]string // files written next to the compose file (bind fixtures)
	bindEdit   map[string]string // after convergence: replace extraFiles with this, expect bind drift
	kill       string            // service to force-stop before the no-sync reconcile
	dockerOnly bool              // scenario relies on real daemon behavior (e.g. healthchecks)
	// retryBind retries the sync up to twice on "address already in use": a
	// rootless daemon binds its automatic host ports where other sockets may
	// hold them, and a retry gets a fresh port.
	retryBind bool
	// missingExternal simulates an external network absent from the host
	// (mem only): apply must fail closed.
	missingExternal string
	// remote simulates a daemon on another machine (mem only): the plan
	// must fail closed before any observe or apply.
	remote   bool
	wantDiff []model.DiffItem
	// verifyDiff optionally asserts the structured changes of the pass-1 diff.
	verifyDiff func(t *testing.T, d *model.Diff)
	wantSync   model.SyncStatus
	wantHealth model.Health
	wantError  string // substring expected in status.Error
	// verify optionally asserts final live state.
	verify func(t *testing.T, live []model.Container)

	// specEdit, after convergence, replaces the compose file with this: the
	// check must report one Update of web naming specKeys, and a sync must
	// recreate web and converge.
	specEdit string
	specKeys []string
	// unverified: the seeded stack has no applied record. The first check
	// warns that web is not verified, and the sync keeps its container.
	unverified bool
}

// publishedSpan is the number of consecutive host ports the published-port
// scenario binds, from the base freePortRange finds.
const publishedSpan = 21

// publishedPortCompose binds the published-port forms from host port p:
// p..p+20 are used, so the window must be free as a whole.
func publishedPortCompose(p int) string {
	return fmt.Sprintf(`services:
  web:
    image: nginx:1.27-alpine
    ports:
      - "%d:80"
      - "80"
      - "%d-%d:9001-9002/udp"
      - "%d-%d:81"
      - "%d:81"
      - target: 443
        published: "%d"
        protocol: tcp
`, p, p+1, p+2, p+10, p+20, p+10, p+3)
}

// bothFamiliesSpan is the number of consecutive host ports
// bothFamiliesCompose may bind, from its base p.
const bothFamiliesSpan = 8

// bothFamiliesCompose binds host port fixed on an explicit 0.0.0.0 and ::
// pair, and two overlapping ranges, p+2..p+7 and p+3..p+4, to one container
// port. fixed is p or p+1.
func bothFamiliesCompose(p, fixed int) string {
	return fmt.Sprintf(`services:
  web:
    image: nginx:1.27-alpine
    ports:
      - target: 81
        published: "%d"
        host_ip: 0.0.0.0
      - target: 81
        published: "%d"
        host_ip: "::"
      - "%d-%d:80"
      - "%d-%d:80"
`, fixed, fixed, p+2, p+7, p+3, p+4)
}

// freePortRange returns the base of span consecutive host ports free for
// both TCP and UDP on all interfaces. It scans from a random base at 22000 or
// more, above the fixed ports the other scenarios use (parts of the suite run
// at the same time, see scripts/docker-suite.sh), and below the
// kernel's ephemeral range (32768 and up), where docker's own automatic
// ports and outgoing sockets come from.
func freePortRange(t *testing.T, span int) int {
	t.Helper()
	for try := 0; try < 200; try++ {
		base := 22000 + rand.Intn(10000-span)
		if portsFree(base, span) {
			return base
		}
	}
	t.Fatalf("no %d consecutive free host ports", span)
	return 0
}

func portsFree(base, span int) bool {
	for p := base; p < base+span; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err != nil {
			return false
		}
		l.Close()
		pc, err := net.ListenPacket("udp", fmt.Sprintf(":%d", p))
		if err != nil {
			return false
		}
		pc.Close()
	}
	return true
}

func scenariosList(t *testing.T) []scenario {
	publishedBase := freePortRange(t, publishedSpan)
	familiesBase := freePortRange(t, bothFamiliesSpan)
	return []scenario{
		{
			name:       "fresh-deploy",
			compose:    twoService(21001),
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				want := map[string]string{"web": "nginx:1.27-alpine", "db": "busybox:1.37"}
				if len(live) != 2 {
					t.Fatalf("want 2 containers, got %d", len(live))
				}
				for _, c := range live {
					if c.State != "running" || c.Image != want[c.Service] {
						t.Errorf("container %s: state=%s image=%s", c.Service, c.State, c.Image)
					}
				}
			},
		},
		{
			// Smoke F1: a binding without a host IP is reported per address
			// family (0.0.0.0 and ::), "80" gets an ephemeral host port.
			// None of it may read as drift after converging.
			name:       "published-port-is-stable",
			compose:    publishedPortCompose(publishedBase),
			retryBind:  true,
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// An explicit 0.0.0.0 and :: pair is one binding on all
			// interfaces, and overlapping ranges take any two free ports:
			// neither is drift once synced, but a new host port is.
			name:       "both-address-families-are-stable",
			compose:    bothFamiliesCompose(familiesBase, familiesBase),
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			specEdit:   bothFamiliesCompose(familiesBase, familiesBase+1),
			specKeys:   []string{"ports"},
		},
		{
			name:       "already-synced-is-noop",
			compose:    twoService(21002),
			seed:       twoService(21002),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			name:    "image-drift-is-recreated",
			compose: twoService(21003),
			seed: `
services:
  web:
    image: nginx:1.26-alpine
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			wantDiff:   items(item("web", model.DiffUpdate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Service == "web" && c.Image != "nginx:1.27-alpine" {
						t.Errorf("web image = %s, want nginx:1.27-alpine", c.Image)
					}
				}
			},
		},
		{
			name:    "env-drift-is-recreated",
			compose: twoService(21004),
			seed: `
services:
  web:
    image: nginx:1.27-alpine
    environment:
      - FOO=old
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			wantDiff:   items(item("web", model.DiffUpdate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Service == "web" && c.Env["FOO"] != "bar" {
						t.Errorf("web FOO = %q, want bar", c.Env["FOO"])
					}
				}
			},
		},
		{
			name:    "orphan-container-is-removed",
			compose: twoService(21005),
			seed: twoService(21005) + `
  sidecar:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			wantDiff:   items(item("sidecar", model.DiffRemove)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Service == "sidecar" {
						t.Errorf("sidecar still alive: %+v", c)
					}
				}
			},
		},
		{
			name:    "stopped-container-detects-and-heals",
			compose: twoService(21006),
			seed:    twoService(21006),
			kill:    "web",
			// First pass (no sync): diff says Start, app is OutOfSync/Degraded.
			wantDiff:   items(item("web", model.DiffStart)),
			wantSync:   model.SyncOutOfSync,
			wantHealth: model.HealthDegraded,
		},
		{
			// The seashore flow: secrets come from a per-app env file, compose
			// interpolates them, and the diff must compare interpolated values.
			name: "secret-env-interpolation",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    environment:
      - SECRET_TOKEN=${SECRET_TOKEN}
      - SECRET_DB_PASS=${SECRET_DB_PASS:-fallbackpass}
`,
			secretEnv:  "SECRET_TOKEN=t0k3n-123\n",
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Env["SECRET_TOKEN"] != "t0k3n-123" {
						t.Errorf("SECRET_TOKEN = %q, want injected+interpolated value", c.Env["SECRET_TOKEN"])
					}
					if c.Env["SECRET_DB_PASS"] != "fallbackpass" {
						t.Errorf("SECRET_DB_PASS = %q, want default fallbackpass", c.Env["SECRET_DB_PASS"])
					}
				}
			},
		},
		{
			// compose's dotenv rules: export prefix, inline comment, ${VAR}
			// expansion from earlier keys; a null mapping value takes the
			// variable from the environment (.env included).
			name: "dotenv-compose-rules",
			compose: `
services:
  web:
    image: nginx:${TAG}
    environment:
      EXPORTED: ${EXPORTED}
      URL: ${URL}
      FROM_ENV:
`,
			secretEnv:  "export EXPORTED=yes\nTAG=1.27-alpine  # pinned\nBASE=http://h\nURL=${BASE}/y\nFROM_ENV=dotenv\n",
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Image != "nginx:1.27-alpine" {
						t.Errorf("image = %q, want nginx:1.27-alpine", c.Image)
					}
					for k, want := range map[string]string{"EXPORTED": "yes", "URL": "http://h/y", "FROM_ENV": "dotenv"} {
						if c.Env[k] != want {
							t.Errorf("%s = %q, want %q", k, c.Env[k], want)
						}
					}
				}
			},
		},
		{
			// Forms compose rewrites before docker sees them: a command over
			// several lines, unquoted numbers, merge keys, a .env value over
			// several lines. Read any other way, they drift on every pass.
			name: "rewritten-forms-are-stable",
			compose: `
x-web: &web
  UMASK: 022
  RATIO: 1.10
services:
  web:
    image: nginx:1.27-alpine
    environment:
      <<: *web
      KEY: ${KEY}
    labels:
      build: 0x10
  db:
    image: busybox:1.37
    command: >
      sh -c "echo one two;
      exec sleep infinity"
  job:
    image: busybox:1.37
    command: |
      sleep
      infinity
`,
			secretEnv:  "KEY=\"line one\nline two\"\n",
			wantDiff:   items(item("db", model.DiffCreate), item("job", model.DiffCreate), item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Service != "web" {
						continue
					}
					for k, want := range map[string]string{"UMASK": "18", "RATIO": "1.1", "KEY": "line one\nline two"} {
						if c.Env[k] != want {
							t.Errorf("%s = %q, want %q", k, c.Env[k], want)
						}
					}
				}
			},
		},
		{
			// compose splits on-failure:N into name + retry count; the live
			// policy must compare equal or every pass drifts.
			name: "restart-on-failure-count",
			// on-failure:0 is reported by docker as plain on-failure.
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    restart: on-failure:3
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    restart: on-failure:0
`,
			wantDiff:   items(item("db", model.DiffCreate), item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// "." is a bind of the compose dir, not a named volume "<p>_.".
			name: "bind-compose-dir-dot",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    volumes:
      - .:/srv/app:ro
`,
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// External networks (traefik_network / proxy) are created outside
			// compose; apply must fail closed with a clear error when absent.
			name: "missing-external-network-fails-closed",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    networks: [ingress]
networks:
  ingress:
    external: true
`,
			missingExternal: "ingress",
			wantDiff:        items(item("web", model.DiffCreate)),
			wantSync:        model.SyncError,
			wantError:       `external network "ingress" does not exist`,
		},
		{
			// A remote endpoint (ssh://, tcp://) resolves bind sources on its
			// own disk: a checkout file would mount empty or stale. Refuse.
			name: "remote-checkout-bind-fails-closed",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    volumes:
      - ./site.conf:/etc/nginx/conf.d/default.conf:ro
      - web-data:/data
volumes:
  web-data:
`,
			extraFiles: map[string]string{"site.conf": "server { listen 80; }"},
			remote:     true,
			wantError:  `host "test" is a remote docker endpoint`,
		},
		{
			// A service behind an inactive profile is not wanted.
			name:       "inactive-profile-is-not-wanted",
			compose:    profileCompose,
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify:     wantServices("web"),
		},
		{
			// The profile is active through the .env beside the compose file.
			name:       "active-profile-from-env-file",
			compose:    profileCompose,
			secretEnv:  "COMPOSE_PROFILES=debug\n",
			wantDiff:   items(item("debug", model.DiffCreate), item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify:     wantServices("debug", "web"),
		},
		{
			// The container of a profile that was turned off is left alone, as
			// compose does: it is no pending change.
			name:       "profile-turned-off-is-in-sync",
			seed:       strings.ReplaceAll(profileCompose, "    profiles: [debug]\n", ""),
			compose:    profileCompose,
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify:     wantServices("debug", "web"),
		},
		{
			// Docker healthchecks: an unhealthy container degrades the app
			// even while running. Needs a real daemon (mem does not model
			// healthchecks).
			name: "unhealthy-container-degrades",
			compose: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    healthcheck:
      test: ["CMD-SHELL", "exit 1"]
      interval: 1s
      timeout: 1s
      retries: 1
      start_period: 0s
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			dockerOnly: true,
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthDegraded,
		},
		{
			// Env and labels: the keys the container lacks are told from the
			// changed ones, and those that the image or docker sets are in
			// neither. A create names its image.
			name: "added-keys-and-create-image",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    environment:
      - FOO=bar
      - SAME=1
      - ZED=
      - NEW_KEY=x
    labels:
      tier: web
      owner: ops
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			seed: `
services:
  web:
    image: nginx:1.27-alpine
    environment:
      - FOO=old
      - SAME=1
    labels:
      tier: old
`,
			wantDiff:   items(item("web", model.DiffUpdate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verifyDiff: func(t *testing.T, d *model.Diff) {
				want := []model.FieldChange{
					{Field: "env", Keys: []string{"FOO", "NEW_KEY", "ZED"}, Added: []string{"NEW_KEY", "ZED"}},
					{Field: "labels", Keys: []string{"owner", "tier"}, Added: []string{"owner"}},
				}
				for _, it := range d.Items {
					switch it.Service {
					case "web":
						if !reflect.DeepEqual(it.Changes, want) || it.Image != "" {
							t.Errorf("web: image %q, changes:\n got %+v\nwant %+v", it.Image, it.Changes, want)
						}
					case "db":
						if it.Image != "busybox:1.37" || it.Changes != nil {
							t.Errorf("db create = %+v, want its image alone", it)
						}
					}
				}
			},
		},
		{
			// Structured changes: an image bump lists old and new; an env
			// change lists only the changed keys, never their values.
			name: "field-changes-are-structured",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    environment:
      - FOO=bar
      - NEW_KEY=x
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			seed: `
services:
  web:
    image: nginx:1.26-alpine
    environment:
      - FOO=old
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			wantDiff:   items(item("web", model.DiffUpdate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verifyDiff: func(t *testing.T, d *model.Diff) {
				want := []model.FieldChange{
					{Field: "image", Old: "nginx:1.26-alpine", New: "nginx:1.27-alpine"},
					{Field: "env", Keys: []string{"FOO", "NEW_KEY"}, Added: []string{"NEW_KEY"}},
				}
				for _, it := range d.Items {
					if it.Service == "web" && it.Type == model.DiffUpdate {
						if !reflect.DeepEqual(it.Changes, want) {
							t.Errorf("web changes:\n got %+v\nwant %+v", it.Changes, want)
						}
						return
					}
				}
				t.Errorf("no web update in diff %+v", d.Items)
			},
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if c.Service == "web" && c.Env["FOO"] != "bar" {
						t.Errorf("web FOO = %q, want bar", c.Env["FOO"])
					}
				}
			},
		},
		{
			// The traefik.yml case: a bind-mounted config file changes on
			// disk; compose considers the container unchanged, so seagull
			// detects the edit (hash state) and force-recreates the service.
			name: "bind-file-change-triggers-recreate",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    volumes:
      - ./site.conf:/etc/nginx/conf.d/default.conf:ro
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			extraFiles: map[string]string{"site.conf": "server { listen 80; }"},
			bindEdit:   map[string]string{"site.conf": "server { listen 8080; }"},
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// Compose mounts a file config or secret like a bind and does not
			// look at its content.
			name: "config-file-change-is-applied",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    env_file: [app.env, {path: missing.env, required: false}]
    configs: [{source: site, target: /etc/nginx/conf.d/default.conf}]
    secrets: [key]
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
configs:
  site: {file: site.conf}
secrets:
  key: {file: ./key.txt}
`,
			extraFiles: map[string]string{"site.conf": "server { listen 80; }", "app.env": "A=1", "key.txt": "k"},
			bindEdit:   map[string]string{"site.conf": "server { listen 8080; }", "app.env": "A=1", "key.txt": "k"},
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// An env file is read only by an up, so its content is watched too.
			name: "env-file-change-is-applied",
			compose: `
services:
  web:
    image: nginx:1.27-alpine
    env_file: [app.env, {path: missing.env, required: false}]
    configs: [{source: site, target: /etc/nginx/conf.d/default.conf}]
    secrets: [key]
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
configs:
  site: {file: site.conf}
secrets:
  key: {file: ./key.txt}
`,
			extraFiles: map[string]string{"site.conf": "server { listen 8080; }", "app.env": "A=1", "key.txt": "k"},
			bindEdit:   map[string]string{"site.conf": "server { listen 8080; }", "app.env": "A=2", "key.txt": "k"},
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// A compose file with a top-level `name:` deploys under that
			// project; observe/destroy must target the same project or the
			// controller watches an empty one forever.
			name: "compose-name-project-observed",
			compose: fmt.Sprintf(`name: orc-named-%06d
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`, rand.Intn(1_000_000)),
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			verify: func(t *testing.T, live []model.Container) {
				for _, c := range live {
					if !strings.HasPrefix(c.Name, "orc-named-") {
						t.Errorf("container %s not under the compose-declared project", c.Name)
					}
				}
			},
		},
		{
			// Volume list changes are part of compose's config hash: adding
			// a mount must show as drift and be applied.
			name: "volume-change-is-recreated",
			compose: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes:
      - ./a.conf:/etc/a.conf:ro
      - ./b.conf:/etc/b.conf:ro
`,
			seed: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes:
      - ./a.conf:/etc/a.conf:ro
`,
			extraFiles: map[string]string{"a.conf": "a", "b.conf": "b"},
			wantDiff:   items(item("web", model.DiffUpdate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// Pins the volume comparison contract on real docker: named
			// volumes (project-prefixed by compose), :ro binds, and
			// image-injected anonymous volumes must all converge to Synced,
			// not flap as drift on every pass.
			name: "volume-contract-converges",
			compose: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes:
      - data:/var/lib/data
      - ./a.conf:/etc/a.conf:ro
volumes:
  data: {}
`,
			extraFiles: map[string]string{"a.conf": "a"},
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// Compose mounts file-backed configs and secrets like binds; next
			// to volumes: they are not drift.
			name: "configs-next-to-volumes-are-stable",
			compose: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes: ["data:/data", "./a.conf:/etc/a.conf:ro"]
    configs: [plain, {source: site, target: /etc/site.conf}, {source: site, target: sub/rel.conf}]
    secrets: [key, {source: key, target: other}, {source: key, target: /etc/key/}]
configs:
  plain: {file: ./a.conf}
  site: {file: a.conf}
secrets:
  key: {file: ./a.conf}
volumes:
  data: {}
`,
			extraFiles: map[string]string{"a.conf": "a"},
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// Long syntax mounts the same as short, and docker reports paths
			// without a trailing slash whichever way they are written.
			name: "volume-forms-are-stable",
			compose: `
services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes:
      - {type: bind, source: a.conf, target: /etc/a.conf, read_only: true}
      - {type: bind, source: ./a.conf, target: /etc/b.conf, bind: {propagation: rslave}}
      - {type: volume, source: data, target: /data/, volume: {nocopy: true}}
      - {type: tmpfs, target: /scratch, tmpfs: {size: 1048576}}
      - data:/short/
      - /usr/share/:/share/:ro
volumes:
  data: {}
`,
			extraFiles: map[string]string{"a.conf": "a"},
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			// A compose key git changes after convergence is applied, though
			// the diff compares only some keys: mem_limit and healthcheck are
			// both spec-only.
			name:       "spec-change-is-applied",
			compose:    twoService(21008),
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			specEdit: fmt.Sprintf(`services:
  web:
    image: nginx:1.27-alpine
    ports:
      - "127.0.0.1:%d:80"
    environment:
      - FOO=bar
    mem_limit: 128m
    healthcheck:
      test: ["CMD", "true"]
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`, 21008),
			specKeys: []string{"healthcheck", "mem_limit"},
		},
		{
			// Removing ports: from git is drift: the diff compares ports only
			// when the file sets some, so the applied record is what sees it.
			name:       "removed-ports-are-applied",
			compose:    twoService(21009),
			wantDiff:   items(item("web", model.DiffCreate), item("db", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			specEdit: `services:
  web:
    image: nginx:1.27-alpine
    environment:
      - FOO=bar
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`,
			specKeys: []string{"ports"},
		},
		{
			// Compose keeps a container whose top-level config changed: the
			// sync has to recreate it.
			name: "config-definition-change-is-applied",
			compose: `services:
  web:
    image: nginx:1.27-alpine
    configs:
      - source: motd
        target: /etc/motd
configs:
  motd:
    content: one
`,
			wantDiff:   items(item("web", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
			specEdit: `services:
  web:
    image: nginx:1.27-alpine
    configs:
      - source: motd
        target: /etc/motd
configs:
  motd:
    content: two
`,
			specKeys: []string{model.SpecConfigDefs},
		},
		{
			// A stack deployed before applied records existed: its first check
			// warns, and the sync verifies it without recreating web.
			name:       "unrecorded-stack-is-verified",
			compose:    twoService(21010),
			seed:       twoService(21010),
			unverified: true,
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
		{
			name:       "destroy-removes-everything",
			compose:    twoService(21007),
			seed:       twoService(21007),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		},
	}
}

// Run executes the whole suite against one runtime.
func Run(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	for _, sc := range scenariosList(t) {
		t.Run(rt.Name()+"/"+sc.name, func(t *testing.T) {
			runScenario(t, rt, sc)
		})
	}
	t.Run(rt.Name()+"/logs", func(t *testing.T) {
		runLogs(t, rt)
	})
	t.Run(rt.Name()+"/inventory", func(t *testing.T) {
		runInventory(t, rt)
	})
	t.Run(rt.Name()+"/lifecycle", func(t *testing.T) {
		runLifecycle(t, rt)
	})
	t.Run(rt.Name()+"/paused-container", func(t *testing.T) {
		runPausedContainer(t, rt)
	})
	t.Run(rt.Name()+"/one-shot-job", func(t *testing.T) {
		runOneShotJob(t, rt)
	})
	t.Run(rt.Name()+"/volumes", func(t *testing.T) {
		checkNoScenarioVolumes(t, rt)
	})
	t.Run(rt.Name()+"/draft-sealed", func(t *testing.T) {
		runDraftSealed(t, rt)
	})
	t.Run(rt.Name()+"/draft-published", func(t *testing.T) {
		runDraftPublished(t, rt)
	})
	t.Run(rt.Name()+"/draft-from-app", func(t *testing.T) {
		runDraftFromApp(t, rt)
	})
	t.Run(rt.Name()+"/preview-beside-app", func(t *testing.T) {
		runPreviewBeside(t, rt)
	})
	t.Run(rt.Name()+"/bind-edited-on-disk", func(t *testing.T) {
		runBindEditedOnDisk(t, rt)
	})
	t.Run(rt.Name()+"/bound-folder-writes", func(t *testing.T) {
		runBoundFolderWrites(t, rt)
	})
}

// containerFile, when set (real docker), reads path inside the running
// container of service in project. Nil for the mem runtime, which has no
// inodes to hold a stale copy.
var containerFile func(t *testing.T, project, service, path string) string

// runBindEditedOnDisk: a git-tracked bind file edited in place in the
// checkout is drift. The next load resets the file to git (a new inode) while
// the container keeps the edited copy, so the drift must outlive the reset
// until a sync recreates the service.
func runBindEditedOnDisk(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	repo := t.TempDir()
	scenarioGit(t, repo, "init", "-q", "-b", "main", ".")
	writeScenarioFile(t, repo, `services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    volumes:
      - ./hello.txt:/srv/hello.txt
`)
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scenarioGit(t, repo, "add", "-A")
	scenarioGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "main")

	cache := t.TempDir()
	git := source.NewGit(cache)
	rec := &sync.Reconciler{Source: git, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	app := model.App{Name: project, Host: "test", Repo: "file://" + repo, Path: "compose.yaml"}
	if st, err := rec.Reconcile(ctx, app, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("first sync: %+v, %v", st, err)
	}

	// Edit in place: same inode, so the container sees it.
	f, err := os.OpenFile(filepath.Join(cache, git.CheckoutKey(app), "hello.txt"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("tampered\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	const why = "file ./hello.txt was edited on disk; the container may still have the edited copy"
	for _, pass := range []string{"check", "second check"} {
		st, err := rec.Reconcile(ctx, app, false)
		if err != nil || st.Sync != model.SyncOutOfSync {
			t.Fatalf("%s: %+v, %v; want OutOfSync", pass, st, err)
		}
		if len(st.Diff.Items) != 1 || st.Diff.Items[0].Reason != why {
			t.Fatalf("%s: diff %+v, want %q", pass, st.Diff.Items, why)
		}
	}
	if containerFile != nil {
		if got := containerFile(t, project, "web", "/srv/hello.txt"); got != "tampered\n" {
			t.Fatalf("container before sync sees %q, want the edited copy", got)
		}
	}
	if st, err := rec.Reconcile(ctx, app, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v, %v", st, err)
	}
	if containerFile != nil {
		if got := containerFile(t, project, "web", "/srv/hello.txt"); got != "hello\n" {
			t.Fatalf("container after sync sees %q, want the git content", got)
		}
	}
}

// runBoundFolderWrites: what a container writes into its own bound folder in
// the checkout is not drift, and a commit to that folder recreates the service.
func runBoundFolderWrites(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	repo := t.TempDir()
	scenarioGit(t, repo, "init", "-q", "-b", "main", ".")
	writeScenarioFile(t, repo, `services:
  web:
    image: busybox:1.37
    command: ["sh", "-c", "hostname > /data/started; exec sleep infinity"]
    volumes:
      - ./data:/data
`)
	commit := func(seed string) {
		t.Helper()
		// Tracked, so the folder and what is written in it can be removed again.
		if err := os.MkdirAll(filepath.Join(repo, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "data", "seed"), []byte(seed), 0o644); err != nil {
			t.Fatal(err)
		}
		scenarioGit(t, repo, "add", "-A")
		scenarioGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "seed")
	}
	commit("1")

	cache := t.TempDir()
	git := source.NewGit(cache)
	rec := &sync.Reconciler{Source: git, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	app := model.App{Name: project, Host: "test", Repo: "file://" + repo, Path: "compose.yaml"}
	pass := func(what string) string {
		t.Helper()
		if st, err := rec.Reconcile(ctx, app, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
			t.Fatalf("%s: %+v, %v", what, st, err)
		}
		return scenarioContainerIDs(t, rt, project)
	}
	first := pass("first sync")
	for i := range 3 {
		// Beside the container's own file: the mem runtime runs nothing.
		if err := os.WriteFile(filepath.Join(cache, git.CheckoutKey(app), "data", "cache"), []byte{byte('0' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		if now := pass("poll"); now != first {
			t.Fatalf("poll %d recreated the container: %s -> %s", i, first, now)
		}
	}
	commit("2")
	second := pass("commit")
	if second == first {
		t.Fatal("a commit to the folder did not recreate the container")
	}
	if now := pass("poll after the commit"); now != second {
		t.Fatalf("recreated again: %s -> %s", second, now)
	}
}

// runPreviewBeside: a branch preview runs beside its app. Its project is its
// own name, whatever the compose file says, so both stacks run after the sync
// of each, with a renamed host port. A new commit on the preview's branch is
// a difference the check shows, and nothing is applied until a sync.
func runPreviewBeside(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	preview := project + "-feature"
	t.Cleanup(func() {
		_ = downWithVolumes(ctx, rt, project)
		_ = downWithVolumes(ctx, rt, preview)
	})

	span := freePortRange(t, 2)
	appPort, previewPort := span, span+1
	// Both branches name the same compose project, the app's. Only the
	// preview's own project name keeps the two stacks apart.
	compose := func(port int) string { return "name: " + project + "\n" + twoService(port) }
	repo := t.TempDir()
	scenarioGit(t, repo, "init", "-q", "-b", "main", ".")
	writeScenarioFile(t, repo, compose(appPort))
	scenarioGit(t, repo, "add", "-A")
	scenarioGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "main")
	scenarioGit(t, repo, "checkout", "-q", "-b", "feature")
	writeScenarioFile(t, repo, compose(previewPort))
	scenarioGit(t, repo, "add", "-A")
	scenarioGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "feature")
	scenarioGit(t, repo, "checkout", "-q", "main")

	url := "file://" + repo
	rec := &sync.Reconciler{Source: source.NewGit(t.TempDir()), Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	appApp := model.App{Name: project, Host: "test", Repo: url, Ref: "main", Path: "compose.yaml"}
	if st, err := rec.Reconcile(ctx, appApp, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("app deploy: %+v, %v", st, err)
	}
	prevApp := model.App{Name: preview, Host: "test", Repo: url, Ref: "feature", Path: "compose.yaml", Project: preview}
	if st, err := rec.Reconcile(ctx, prevApp, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("preview sync: %+v, %v", st, err)
	}
	for _, p := range []string{project, preview} {
		if live, err := rt.ListContainers(ctx, p); err != nil || len(live) != 2 {
			t.Fatalf("project %s: %d containers, want 2 (%v)", p, len(live), err)
		}
	}

	before := scenarioContainerIDs(t, rt, preview)
	scenarioGit(t, repo, "checkout", "-q", "feature")
	writeScenarioFile(t, repo, strings.Replace(compose(previewPort), "FOO=bar", "FOO=baz", 1))
	scenarioGit(t, repo, "add", "-A")
	scenarioGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "new commit")
	scenarioGit(t, repo, "checkout", "-q", "main")
	st, err := rec.Reconcile(ctx, prevApp, false)
	if err != nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("new commit on the branch: %+v, %v; want OutOfSync", st, err)
	}
	if after := scenarioContainerIDs(t, rt, preview); after != before {
		t.Fatalf("a check applied the new commit: containers %s -> %s", before, after)
	}
}

// scenarioGit runs git in dir, failing the test on error.
func scenarioGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// writeScenarioFile writes compose.yaml in dir.
func writeScenarioFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runDraftFromApp: a draft copied from a running app runs beside it. Its
// clash check passes with a renamed port, both stacks run after the seal, and
// the same port is a blocking clash that stops the seal.
func runDraftFromApp(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	draftName := project + "-draft"
	t.Cleanup(func() {
		_ = downWithVolumes(ctx, rt, project)
		_ = downWithVolumes(ctx, rt, draftName)
	})

	span := freePortRange(t, 2)
	appPort, draftPort := span, span+1
	appStore, err := draft.Init(filepath.Join(t.TempDir(), project+".git"))
	if err != nil {
		t.Fatalf("app store init: %v", err)
	}
	appFolder := draft.Folder{Root: filepath.Join(t.TempDir(), project), Perm: draft.DefaultPerm()}
	if err := appFolder.Init(); err != nil {
		t.Fatalf("app folder init: %v", err)
	}
	if _, err := appFolder.Write("compose.yaml", []byte(twoService(appPort)), ""); err != nil {
		t.Fatalf("write app compose: %v", err)
	}
	appFiles, err := appFolder.Snapshot()
	if err != nil {
		t.Fatalf("app snapshot: %v", err)
	}
	if _, err := appStore.Seal(appFiles, "app"); err != nil {
		t.Fatalf("app seal: %v", err)
	}
	appApp := model.App{Name: project, Host: "test", Repo: "file://" + appStore.Dir, Ref: draft.Branch, Path: "compose.yaml"}
	rec := &sync.Reconciler{Source: source.NewGit(t.TempDir()), Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	if st, err := rec.Reconcile(ctx, appApp, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("app deploy: %+v, %v", st, err)
	}

	// The copy: the app's compose with the port renamed.
	draftFolder := draft.Folder{Root: filepath.Join(t.TempDir(), draftName), Perm: draft.DefaultPerm()}
	if err := draftFolder.Init(); err != nil {
		t.Fatalf("draft folder init: %v", err)
	}
	copied := twoService(draftPort)
	if _, err := draftFolder.Write("compose.yaml", []byte(copied), ""); err != nil {
		t.Fatalf("write draft compose: %v", err)
	}
	draftStore, err := draft.Init(filepath.Join(t.TempDir(), draftName+".git"))
	if err != nil {
		t.Fatalf("draft store init: %v", err)
	}
	subject := func(compose string) sync.Deploy {
		t.Helper()
		proj, err := sync.ParseProject([]byte(compose), nil, draftName)
		if err != nil {
			t.Fatalf("parse draft: %v", err)
		}
		return sync.Deploy{Name: draftName, Host: "test", Project: proj}
	}
	appProj, err := sync.ParseProject([]byte(twoService(appPort)), nil, project)
	if err != nil {
		t.Fatalf("parse app: %v", err)
	}
	others := []sync.Deploy{{Name: project, Host: "test", Project: appProj}}
	liveApp, err := rt.ListContainers(ctx, project)
	if err != nil {
		t.Fatalf("list app: %v", err)
	}

	// The same port as the app is a blocking clash: the seal would refuse.
	// Both the compose and the live containers alone block the port: the
	// live data must show the clash on every runtime (rule 2).
	hasPortClash := func(cl []model.DraftClash) bool {
		for _, c := range cl {
			if c.Blocking && c.Kind == sync.ClashPort {
				return true
			}
		}
		return false
	}
	if !hasPortClash(sync.Clashes(subject(twoService(appPort)), others, liveApp)) {
		t.Fatalf("a draft on the app's port has no blocking port clash")
	}
	if !hasPortClash(sync.Clashes(subject(twoService(appPort)), nil, liveApp)) {
		t.Fatalf("live containers alone do not block the app's port: %+v", liveApp)
	}
	if blocked := blockingKinds(sync.Clashes(subject(copied), others, liveApp)); len(blocked) != 0 {
		t.Fatalf("renamed draft still clashes: %v", blocked)
	}
	files, err := draftFolder.Snapshot()
	if err != nil {
		t.Fatalf("draft snapshot: %v", err)
	}
	if _, err := draftStore.Seal(files, "copied from "+project); err != nil {
		t.Fatalf("draft seal: %v", err)
	}
	draftApp := model.App{Name: draftName, Host: "test", Repo: "file://" + draftStore.Dir, Ref: draft.Branch, Path: "compose.yaml"}
	st, err := rec.Reconcile(ctx, draftApp, true)
	if err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("draft deploy: %+v, %v", st, err)
	}
	for _, p := range []string{project, draftName} {
		live, err := rt.ListContainers(ctx, p)
		if err != nil {
			t.Fatalf("list %s: %v", p, err)
		}
		if len(live) == 0 {
			t.Errorf("%s has no containers after the seal", p)
		}
	}
}

// blockingKinds lists the blocking clashes' kinds, for failure messages.
func blockingKinds(cl []model.DraftClash) []string {
	var out []string
	for _, c := range cl {
		if c.Blocking {
			out = append(out, c.Kind+": "+c.Message)
		}
	}
	return out
}

// runDraftPublished: a sealed draft is published to a repo and an app runs
// that repo under the draft's name (the handover). The app's first pass has an
// empty diff, and no container is recreated.
func runDraftPublished(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	port := freePortRange(t, 1)
	folder := draft.Folder{Root: filepath.Join(t.TempDir(), project), Perm: draft.DefaultPerm()}
	if err := folder.Init(); err != nil {
		t.Fatalf("folder init: %v", err)
	}
	if _, err := folder.Write("compose.yaml", []byte(twoService(port)), ""); err != nil {
		t.Fatalf("write compose: %v", err)
	}
	store, err := draft.Init(filepath.Join(t.TempDir(), project+".git"))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	files, err := folder.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := store.Seal(files, "first cut"); err != nil {
		t.Fatalf("seal: %v", err)
	}
	draftApp := model.App{Name: project, Host: "test", Repo: "file://" + store.Dir, Ref: draft.Branch, Path: "compose.yaml"}
	rec := &sync.Reconciler{Source: source.NewGit(t.TempDir()), Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	if st, err := rec.Reconcile(ctx, draftApp, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("draft deploy: %+v, %v", st, err)
	}
	before := scenarioContainerIDs(t, rt, project)

	shared := filepath.Join(t.TempDir(), "shared.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", "--initial-branch=main", shared).CombinedOutput(); err != nil {
		t.Fatalf("init shared repo: %v: %s", err, out)
	}
	if _, err := store.Publish(ctx, draft.PublishOpts{URL: "file://" + shared, Branch: draft.Branch}, ""); err != nil {
		t.Fatalf("publish: %v", err)
	}

	app := model.App{Name: project, Host: "test", Repo: "file://" + shared, Ref: draft.Branch, Path: "compose.yaml"}
	rec = &sync.Reconciler{Source: source.NewGit(t.TempDir()), Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	st, err := rec.Reconcile(ctx, app, false)
	if err != nil {
		t.Fatalf("handed-over app: %v", err)
	}
	if st.Error != "" || st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("handed-over app's first pass: sync=%s error=%q diff=%+v, want Synced and empty", st.Sync, st.Error, st.Diff.Items)
	}
	if after := scenarioContainerIDs(t, rt, project); after != before {
		t.Errorf("handover recreated containers: %s -> %s", before, after)
	}
}

// scenarioServiceID is the container id of one service in a project, or ""
// when the service has no container.
func scenarioServiceID(t *testing.T, rt runtime.Runtime, project, service string) string {
	t.Helper()
	live, err := rt.ListContainers(context.Background(), project)
	if err != nil {
		t.Fatalf("list %s: %v", project, err)
	}
	for _, c := range live {
		if c.Service == service {
			return c.ID
		}
	}
	return ""
}

// scenarioWarns reports whether any warning contains text.
func scenarioWarns(warnings []string, text string) bool {
	for _, w := range warnings {
		if strings.Contains(w, text) {
			return true
		}
	}
	return false
}

// scenarioChangedFields lists, in order, the fields of a diff's first item's
// changes.
func scenarioChangedFields(d *model.Diff) []string {
	if d == nil || len(d.Items) == 0 {
		return nil
	}
	var out []string
	for _, ch := range d.Items[0].Changes {
		out = append(out, ch.Field)
	}
	return out
}

// scenarioContainerIDs lists the container ids of a project, sorted and joined.
func scenarioContainerIDs(t *testing.T, rt runtime.Runtime, project string) string {
	t.Helper()
	live, err := rt.ListContainers(context.Background(), project)
	if err != nil {
		t.Fatalf("list %s: %v", project, err)
	}
	var ids []string
	for _, c := range live {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// runDraftSealed: a draft reaches the host the way a repo app does. Its
// folder is sealed into a store (the draft's git store), and the store is the
// app's repo: the first seal syncs, an unsealed edit deploys nothing, and the
// next seal syncs its change.
func runDraftSealed(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	port := freePortRange(t, 1)
	folder := draft.Folder{Root: filepath.Join(t.TempDir(), "ledger"), Perm: draft.DefaultPerm()}
	if err := folder.Init(); err != nil {
		t.Fatalf("folder init: %v", err)
	}
	write := func(data string) string {
		t.Helper()
		_, version, err := folder.Read("compose.yaml")
		if err != nil && !errors.Is(err, draft.ErrNotFound) {
			t.Fatalf("read compose: %v", err)
		}
		v, err := folder.Write("compose.yaml", []byte(data), version)
		if err != nil {
			t.Fatalf("write compose: %v", err)
		}
		return v
	}
	seal := func(store *draft.Store, message string) {
		t.Helper()
		files, err := folder.Snapshot()
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if _, err := store.Seal(files, message); err != nil {
			t.Fatalf("seal: %v", err)
		}
	}

	store, err := draft.Init(filepath.Join(t.TempDir(), "ledger.git"))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	write(twoService(port))
	seal(store, "first cut")

	app := model.App{Name: project, Host: "test", Repo: "file://" + store.Dir, Ref: draft.Branch, Path: "compose.yaml"}
	rec := &sync.Reconciler{Source: source.NewGit(t.TempDir()), Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}

	st, err := rec.Reconcile(ctx, app, true)
	if err != nil {
		t.Fatalf("reconcile(first seal): %v", err)
	}
	if st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("first seal: sync=%s error=%q, want Synced", st.Sync, st.Error)
	}

	// An edit that is not sealed is not in the store: nothing to deploy.
	write(strings.Replace(twoService(port), "FOO=bar", "FOO=unsealed", 1))
	st, err = rec.Reconcile(ctx, app, false)
	if err != nil {
		t.Fatalf("reconcile(unsealed): %v", err)
	}
	if !st.Diff.Empty() {
		t.Errorf("unsealed edit reached the diff: %+v", st.Diff.Items)
	}

	// The second seal is the change that deploys.
	seal(store, "set FOO")
	st, err = rec.Reconcile(ctx, app, true)
	if err != nil {
		t.Fatalf("reconcile(second seal): %v", err)
	}
	if st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("second seal: sync=%s error=%q, want Synced", st.Sync, st.Error)
	}
	live, err := rt.ListContainers(ctx, project)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var web *model.Container
	for i := range live {
		if live[i].Service == "web" {
			web = &live[i]
		}
	}
	if web == nil || web.State != "running" {
		t.Fatalf("web not running after the seal: %+v", live)
	}
}

// checkNoScenarioVolumes fails when a scenario project left a volume behind:
// every scenario tears down with its volumes removed, so none may remain
// (the volume twin of the network check in destroy-removes-everything).
func checkNoScenarioVolumes(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ri, ok := rt.(runtime.ResourceInspector)
	if !ok {
		t.Skip("runtime does not list volumes")
	}
	vols, err := ri.AllVolumes(context.Background())
	if err != nil {
		t.Fatalf("list volumes: %v", err)
	}
	prefix := "orc-" + rt.Name() + "-" // the project prefix runScenario and runLogs use
	for _, v := range vols {
		if strings.HasPrefix(v.Project, prefix) {
			t.Errorf("volume %s of scenario project %s left behind (teardown leak)", v.Name, v.Project)
		}
	}
}

// runRemoteRefusal: a remote endpoint refuses checkout binds on both the
// observe and the sync pass, and creates nothing.
func runRemoteRefusal(t *testing.T, rt runtime.Runtime, sc scenario, project string, app model.App, rec *sync.Reconciler, src *source.Static) {
	t.Helper()
	ctx := context.Background()
	m, ok := rt.(*mem.Runtime)
	if !ok {
		t.Skip("remote endpoint is simulated by the mem runtime only")
	}
	m.RemoteEndpoint = true
	t.Cleanup(func() { m.RemoteEndpoint = false })
	upBefore := m.UPCalls // shared runtime: count only this scenario's applies

	src.Content = sc.compose
	for _, apply := range []bool{false, true} {
		st, err := rec.Reconcile(ctx, app, apply)
		if err != nil {
			t.Fatalf("reconcile(sync=%v): %v", apply, err)
		}
		if st.Sync != model.SyncError || !strings.Contains(st.Error, sc.wantError) {
			t.Errorf("reconcile(sync=%v): sync=%s error=%q, want Error containing %q", apply, st.Sync, st.Error, sc.wantError)
		}
		if !strings.Contains(st.Error, "service web binds ./site.conf") {
			t.Errorf("reconcile(sync=%v): error %q does not name the service and path", apply, st.Error)
		}
	}
	if n := m.UPCalls - upBefore; n != 0 {
		t.Errorf("Up called %d times on a remote endpoint", n)
	}
	live, err := rt.ListContainers(ctx, project)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(live) != 0 {
		t.Errorf("containers created despite refusal: %+v", live)
	}
}

// runLogs is the logs contract: a deployed container's log reads back, the
// tail is honoured, and containers outside the project or absent are refused.
func runLogs(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	lg, ok := rt.(runtime.Logger)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.Logger", rt.Name())
	}
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	app := model.App{Name: project, Host: "test", AutoSync: true}
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	src := &source.Static{Dir: t.TempDir(), Content: twoService(21011)}
	proj, path, err := src.Load(ctx, app)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := rt.Up(ctx, app, proj, path); err != nil {
		t.Fatalf("up: %v", err)
	}
	live, err := rt.ListContainers(ctx, project)
	if err != nil || len(live) == 0 {
		t.Fatalf("containers after up: %d, %v", len(live), err)
	}

	lines, err := lg.Logs(ctx, project, live[0].Name, 1)
	if err != nil {
		t.Fatalf("logs %s: %v", live[0].Name, err)
	}
	if len(lines) > 1 {
		t.Errorf("tail 1 returned %d lines", len(lines))
	}
	for _, ln := range lines {
		if ln.Stream != "stdout" && ln.Stream != "stderr" {
			t.Errorf("line stream %q, want stdout or stderr", ln.Stream)
		}
	}
	if _, err := lg.Logs(ctx, project+"-other", live[0].Name, 0); err == nil {
		t.Error("a container of another project was read")
	}
	if _, err := lg.Logs(ctx, project, "no-such-container-"+project, 0); err == nil {
		t.Error("a missing container read without error")
	}
}

// inventoryCompose is the app the inventory scenario runs: one service, no
// ports, so it never clashes with another scenario on the host.
const inventoryCompose = `services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`

// runLifecycle pins what each action does to a paused, a running and a stopped
// container: the TUI's actions menu offers an action by it.
func runLifecycle(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	lc, ok := rt.(runtime.Lifecycle)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.Lifecycle", rt.Name())
	}
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	app := model.App{Name: project, Host: "test", AutoSync: true}
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })
	const compose = `services:
  a: {image: "busybox:1.37", init: true, command: ["sleep", "infinity"]}
  b: {image: "busybox:1.37", init: true, command: ["sleep", "infinity"]}
`
	src := &source.Static{Dir: t.TempDir(), Content: compose}
	proj, path, err := src.Load(ctx, app)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := rt.Up(ctx, app, proj, path); err != nil {
		t.Fatalf("up: %v", err)
	}
	do := map[string]func(context.Context, model.App, *model.ComposeProject, string, []string) error{
		"stop": lc.Stop, "start": lc.Start, "pause": lc.Pause, "unpause": lc.Unpause, "restart": lc.Restart}
	both := []string{"a", "b"}
	for _, step := range []struct {
		action   string
		services []string
		refused  bool
		want     string // the states of a and b after it; "" when a refusal may leave either
	}{
		{"pause", []string{"a"}, false, "paused running"},
		{"start", both, true, "paused running"},
		{"pause", both, true, ""},
		{"stop", both, false, "exited exited"},
		{"start", both, false, "running running"},
		{"unpause", both, true, "running running"},
		{"stop", []string{"a"}, false, "exited running"},
		{"pause", both, false, "exited paused"},
		{"unpause", both, false, "exited running"},
		{"restart", both, false, "running running"},
	} {
		err := do[step.action](ctx, app, proj, path, step.services)
		if (err != nil) != step.refused {
			t.Fatalf("%s %v: error %v, want refused %v", step.action, step.services, err, step.refused)
		}
		live, err := rt.ListContainers(ctx, project)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		state := map[string]string{}
		for _, c := range live {
			state[c.Service] = c.State
		}
		if got := state["a"] + " " + state["b"]; step.want != "" && got != step.want {
			t.Fatalf("after %s %v: %q, want %q", step.action, step.services, got, step.want)
		}
	}
}

// runPausedContainer: an up refuses a paused container of unchanged config, so a
// sync unpauses it first and keeps every container.
func runPausedContainer(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	lc, ok := rt.(runtime.Lifecycle)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.Lifecycle", rt.Name())
	}
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	app := model.App{Name: project, Host: "test", AutoSync: true}
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })
	const compose = `services:
  a: {image: "busybox:1.37", init: true, command: ["sleep", "infinity"]}
  b: {image: "busybox:1.37", init: true, command: ["sleep", "infinity"]}
`
	src := &source.Static{Dir: t.TempDir(), Content: compose}
	rec := &sync.Reconciler{Source: src, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}, Applied: sync.FileAppliedState{Dir: t.TempDir()}}
	if st, err := rec.Reconcile(ctx, app, true); err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("first sync: %+v, %v", st, err)
	}
	before := scenarioContainerIDs(t, rt, project)

	proj, path, err := src.Load(ctx, app)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := lc.Pause(ctx, app, proj, path, []string{"a"}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := rt.Up(ctx, app, proj, path); err == nil || !strings.Contains(err.Error(), "unpause") {
		t.Fatalf("up with a paused container: %v, want a refusal that says to unpause", err)
	}

	st, err := rec.Reconcile(ctx, app, true)
	if err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v, %v; want Synced", st, err)
	}
	if len(st.Applied) != 1 || st.Applied[0].Service != "a" || st.Applied[0].Field != "started" {
		t.Errorf("applied %+v, want a started", st.Applied)
	}
	if len(st.Live) != 2 {
		t.Errorf("live %+v, want two containers", st.Live)
	}
	for _, c := range st.Live {
		if c.State != "running" {
			t.Errorf("%s is %s after the sync, want running", c.Service, c.State)
		}
	}
	if after := scenarioContainerIDs(t, rt, project); after != before {
		t.Errorf("the sync recreated containers: %s -> %s", before, after)
	}
}

// runOneShotJob: a job beside a service that ends with code 0 is finished: syncs
// leave it alone, and the app is Synced and healthy. With code 1 it is started
// again. A server that seagull stopped is started again though it ended with 0.
func runOneShotJob(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	lc, ok := rt.(runtime.Lifecycle)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.Lifecycle", rt.Name())
	}
	for _, code := range []int{0, 1} {
		t.Run(fmt.Sprintf("exit-%d", code), func(t *testing.T) {
			project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
			app := model.App{Name: project, Host: "test", AutoSync: true}
			t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })
			src := &source.Static{Dir: t.TempDir(), Content: fmt.Sprintf(`services:
  job: {image: "busybox:1.37", restart: "no", command: ["sh", "-c", "exit %d"], networks: [jobs], ports: ["127.0.0.1::80"], volumes: ["out:/out"]}
  web: {image: "busybox:1.37", command: ["sh", "-c", "trap 'exit 0' TERM; sleep infinity & wait"]}
networks: {jobs: {}}
volumes: {out: {}}
`, code)}
			applied := sync.FileAppliedState{Dir: t.TempDir()}
			rec := &sync.Reconciler{Source: src, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}, Applied: applied}
			pass := func(doSync bool) *model.AppStatus {
				t.Helper()
				st, err := rec.Reconcile(ctx, app, doSync)
				if err != nil || st.Error != "" {
					t.Fatalf("reconcile: %+v, %v", st, err)
				}
				return st
			}
			// ended waits for the end of the service's program, which the mock has to be told.
			ended := func(service string, code int) model.Container {
				t.Helper()
				if m, ok := rt.(*mem.Runtime); ok {
					must(t, m.EndContainer(project, service, code))
				}
				waitServiceNotRunning(t, rt, ctx, project, service, 20*time.Second)
				return scenarioService(t, rt, project, service)
			}

			pass(true)
			job := ended("job", code)
			if job.State != "exited" || job.ExitCode != code {
				t.Fatalf("job is %s with code %d, want exited with %d", job.State, job.ExitCode, code)
			}
			if code != 0 {
				st := pass(false)
				if !equalKeys(st.Diff.Items, items(item("job", model.DiffStart))) || st.Sync != model.SyncOutOfSync || st.Health != model.HealthDegraded {
					t.Errorf("check: %s %s %+v, want OutOfSync, Degraded and a Start of the job", st.Sync, st.Health, st.Diff.Items)
				}
				pass(true)
				if again := scenarioService(t, rt, project, "job"); again.ID != job.ID || !again.StartedAt.After(job.StartedAt) {
					t.Errorf("job %s started %s, then %s started %s; want the same one started again", job.ID, job.StartedAt, again.ID, again.StartedAt)
				}
				return
			}
			for i := range 2 {
				st := pass(true)
				if st.Sync != model.SyncSynced || st.Health != model.HealthHealthy || !st.Diff.Empty() || len(st.Applied) != 0 {
					t.Errorf("sync %d: %s %s, applied %+v; want Synced, Healthy and nothing applied", i, st.Sync, st.Health, st.Applied)
				}
				if again := scenarioService(t, rt, project, "job"); again.ID != job.ID || !again.StartedAt.Equal(job.StartedAt) {
					t.Errorf("sync %d: job %s started %s, then %s started %s; want it left alone", i, job.ID, job.StartedAt, again.ID, again.StartedAt)
				}
			}

			live, err := rt.ListContainers(ctx, project)
			must(t, err)
			must(t, sync.MarkStopped(applied, project, live))
			proj, path, err := src.Load(ctx, app)
			must(t, err)
			must(t, lc.Stop(ctx, app, proj, path, []string{"web"}))
			if web := ended("web", 0); web.ExitCode != 0 {
				t.Fatalf("web ended with code %d, want 0", web.ExitCode)
			}
			if st := pass(false); !equalKeys(st.Diff.Items, items(item("web", model.DiffStart))) || st.Health != model.HealthDegraded {
				t.Errorf("check of the stopped app: %s %+v, want Degraded and a Start of web", st.Health, st.Diff.Items)
			}
			pass(true)
			if web := scenarioService(t, rt, project, "web"); web.State != "running" {
				t.Errorf("web is %s after the sync, want running", web.State)
			}
		})
	}
}

// scenarioService is the only container of the service.
func scenarioService(t *testing.T, rt runtime.Runtime, project, service string) model.Container {
	t.Helper()
	live, err := rt.ListContainers(context.Background(), project)
	must(t, err)
	live = slices.DeleteFunc(live, func(c model.Container) bool { return c.Service != service })
	if len(live) != 1 {
		t.Fatalf("%d containers of %s, want 1", len(live), service)
	}
	return live[0]
}

// runInventory: the containers an app runs are listed under its project and
// service, running, and the image each runs is listed as used by them.
func runInventory(t *testing.T, rt runtime.Runtime) {
	t.Helper()
	ctx := context.Background()
	ir, ok := rt.(runtime.Inventorier)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.Inventorier", rt.Name())
	}
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	app := model.App{Name: project, Host: "test", AutoSync: true}
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) })

	src := &source.Static{Dir: t.TempDir(), Content: inventoryCompose}
	proj, path, err := src.Load(ctx, app)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := rt.Up(ctx, app, proj, path); err != nil {
		t.Fatalf("up: %v", err)
	}
	inv, err := ir.Inventory(ctx)
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	var web *model.InvContainer
	for i := range inv.Containers {
		if inv.Containers[i].Project == project {
			web = &inv.Containers[i]
		}
	}
	if web == nil {
		t.Fatalf("no container of project %s in the inventory", project)
	}
	if web.Service != "web" || web.State != "running" || web.ImageID == "" {
		t.Errorf("container = %+v, want service web, running, with its image ID", *web)
	}
	// The project's default network was made just now; the hosts' clocks may differ.
	made := slices.IndexFunc(inv.Networks, func(n model.InvNetwork) bool { return n.Name == project+"_default" })
	if made < 0 || inv.Networks[made].Created.IsZero() || time.Since(inv.Networks[made].Created).Abs() > time.Hour {
		t.Errorf("networks = %+v, want %s_default made just now", inv.Networks, project)
	}
	// The orphan report finds it by its project.
	ri, ok := rt.(runtime.ResourceInspector)
	if !ok {
		t.Fatalf("runtime %s does not implement runtime.ResourceInspector", rt.Name())
	}
	if nets, err := ri.AllNetworks(ctx); err != nil || !slices.Contains(nets, model.Network{Name: project + "_default", Project: project}) {
		t.Errorf("AllNetworks = %+v, %v; want %s_default of %s", nets, err, project, project)
	}
	for _, img := range inv.Images {
		if img.ID != web.ImageID {
			continue
		}
		// Other containers on the host may run the same image too.
		if img.Unused || !slices.Contains(img.UsedBy, web.Name) {
			t.Errorf("image %s = %+v, want used by %s", img.ID, img, web.Name)
		}
		return
	}
	t.Errorf("image %s of %s is not in the inventory", web.ImageID, web.Name)
}

func runScenario(t *testing.T, rt runtime.Runtime, sc scenario) {
	t.Helper()
	ctx := context.Background()
	if sc.dockerOnly && rt.Name() != "docker" {
		t.Skip("scenario requires real docker daemon behavior")
	}
	project := fmt.Sprintf("orc-%s-%06d", rt.Name(), rand.Intn(1_000_000))
	app := model.App{Name: project, Host: "test", AutoSync: true}
	t.Cleanup(func() { _ = downWithVolumes(ctx, rt, project) }) // isolate + never leak

	if sc.missingExternal != "" {
		if m, ok := rt.(*mem.Runtime); ok {
			m.MissingExternal = map[string]bool{sc.missingExternal: true}
			// One shared mem runtime runs the whole suite: the injection
			// must not leak into later scenarios.
			t.Cleanup(func() { m.MissingExternal = nil })
		}
	}

	src := &source.Static{Dir: t.TempDir(), SecretEnv: sc.secretEnv, ExtraFiles: sc.extraFiles}
	rec := &sync.Reconciler{Source: src, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}, Applied: sync.FileAppliedState{Dir: t.TempDir()}}

	if sc.remote {
		runRemoteRefusal(t, rt, sc, project, app, rec, src)
		return
	}

	// Seed the host with prior state, if the scenario has one.
	if sc.seed != "" {
		src.Content = sc.seed
		proj, path, err := src.Load(ctx, app)
		if err != nil {
			t.Fatalf("seed load: %v", err)
		}
		if err := rt.Up(ctx, app, proj, path); err != nil {
			t.Fatalf("seed up: %v", err)
		}
	}

	// Kill before the observing pass to test detection + healing.
	if sc.kill != "" {
		chaos, ok := rt.(runtime.Chaos)
		if !ok {
			t.Fatalf("runtime %s does not implement Chaos", rt.Name())
		}
		if err := chaos.KillContainer(ctx, project, sc.kill); err != nil {
			t.Fatalf("kill %s: %v", sc.kill, err)
		}
		waitServiceNotRunning(t, rt, ctx, project, sc.kill, 10*time.Second)
	}

	// Pass 1: observe only — diff and status must match expectations.
	src.Content = sc.compose
	st, err := rec.Reconcile(ctx, app, false)
	if err != nil {
		t.Fatalf("reconcile(no sync): %v", err)
	}
	if st.Error != "" {
		t.Fatalf("reconcile(no sync) error: %s", st.Error)
	}
	if got := diffKeys(st.Diff); !equalKeys(got, sc.wantDiff) {
		t.Errorf("pre-sync diff:\n got %+v\nwant %+v", got, sc.wantDiff)
	}
	if sc.verifyDiff != nil {
		sc.verifyDiff(t, st.Diff)
	}
	if sc.kill != "" && st.Sync != model.SyncOutOfSync {
		t.Errorf("pre-sync status = %s, want OutOfSync", st.Sync)
	}
	var unverifiedWeb string
	if sc.unverified {
		unverifiedWeb = scenarioServiceID(t, rt, project, "web")
		if !scenarioWarns(st.Warnings, "web not verified against git") {
			t.Errorf("pre-sync warnings %q, want web not verified", st.Warnings)
		}
	}
	if sc.kill != "" && st.Health != model.HealthDegraded {
		t.Errorf("pre-sync health = %s, want Degraded after killing %s", st.Health, sc.kill)
	}

	// A compose file may declare its own project name (`name:`); resources
	// then live under that project and every cleanup must target it too.
	if st.Desired != nil && st.Desired.Name != "" && st.Desired.Name != project {
		named := st.Desired.Name
		t.Cleanup(func() { _ = downWithVolumes(ctx, rt, named) })
	}

	if sc.kill != "" {
		// Pass 2: sync heals it.
		st, err = rec.Reconcile(ctx, app, true)
		if err != nil {
			t.Fatalf("reconcile(heal): %v", err)
		}
		if !st.Diff.Empty() {
			t.Errorf("post-heal diff not empty: %+v", st.Diff.Items)
		}
		if st.Sync != model.SyncSynced || st.Health != model.HealthHealthy {
			t.Errorf("post-heal sync=%s health=%s, want Synced/Healthy (error: %q)", st.Sync, st.Health, st.Error)
		}
	} else {
		// Pass 2: sync converges, then status must be Synced with empty diff.
		st, err = rec.Reconcile(ctx, app, true)
		if err != nil {
			t.Fatalf("reconcile(sync): %v", err)
		}
		for retry := 1; sc.retryBind && retry <= 2 && strings.Contains(st.Error, "address already in use"); retry++ {
			t.Logf("sync hit a host port in use, retry %d: %s", retry, st.Error)
			if err := downWithVolumes(ctx, rt, project); err != nil {
				t.Fatalf("down before retry: %v", err)
			}
			if st, err = rec.Reconcile(ctx, app, true); err != nil {
				t.Fatalf("reconcile(sync retry): %v", err)
			}
		}
		if sc.wantError != "" {
			// Fail-closed scenarios: apply must abort with the expected
			// error and leave nothing behind.
			if st.Sync != model.SyncError || !strings.Contains(st.Error, sc.wantError) {
				t.Errorf("post-sync: sync=%s error=%q, want Error containing %q", st.Sync, st.Error, sc.wantError)
			}
			live, listErr := rt.ListContainers(ctx, project)
			if listErr != nil {
				t.Fatalf("list after failed preflight: %v", listErr)
			}
			if len(live) != 0 {
				t.Errorf("containers created despite failed preflight: %+v", live)
			}
			return
		}
		if st.Error != "" {
			t.Fatalf("reconcile(sync) error: %s", st.Error)
		}
		if !st.Diff.Empty() {
			// Daemon eventual consistency: one delayed re-observe before
			// failing. Persistent drift still fails on the second read.
			time.Sleep(2 * time.Second)
			if st, err = rec.Reconcile(ctx, app, false); err != nil {
				t.Fatalf("reconcile(re-observe): %v", err)
			}
		}
		if !st.Diff.Empty() {
			t.Errorf("post-sync diff not empty: %+v", st.Diff.Items)
		}
		if st.Sync != sc.wantSync {
			t.Errorf("post-sync status = %s, want %s (error: %q)", st.Sync, sc.wantSync, st.Error)
		}
		// dockerOnly health scenarios settle asynchronously; the settle block
		// below re-asserts health.
		if sc.wantSync == model.SyncSynced && !sc.dockerOnly && st.Health != sc.wantHealth {
			t.Errorf("post-sync health = %s, want %s", st.Health, sc.wantHealth)
		}
		if sc.dockerOnly && sc.wantHealth == model.HealthDegraded {
			// Health transitions asynchronously after up; wait for the
			// daemon to report unhealthy, then re-observe.
			waitUnhealthy(t, rt, ctx, project, 20*time.Second)
			st, err = rec.Reconcile(ctx, app, false)
			if err != nil {
				t.Fatalf("reconcile(after health settle): %v", err)
			}
			if st.Sync != model.SyncSynced || st.Health != model.HealthDegraded {
				t.Errorf("after health settle: sync=%s health=%s, want Synced/Degraded", st.Sync, st.Health)
			}
		}
		if sc.verify != nil {
			sc.verify(t, st.Live)
		}
		if sc.unverified {
			if after := scenarioServiceID(t, rt, project, "web"); after != unverifiedWeb {
				t.Errorf("sync recreated the unrecorded web: container %s became %s", unverifiedWeb, after)
			}
			if scenarioWarns(st.Warnings, "not verified against git") {
				t.Errorf("post-sync warnings %q, want none", st.Warnings)
			}
		}
	}

	// specEdit: a compose key git changed after convergence is drift on a
	// check; a sync applies it through compose, which recreates web.
	if sc.specEdit != "" {
		src.Content = sc.specEdit
		st, err := rec.Reconcile(ctx, app, false)
		if err != nil {
			t.Fatalf("reconcile(check after spec edit): %v", err)
		}
		if st.Sync != model.SyncOutOfSync {
			t.Errorf("post-edit status = %s, want OutOfSync", st.Sync)
		}
		if got := diffKeys(st.Diff); !equalKeys(got, items(item("web", model.DiffUpdate))) {
			t.Fatalf("spec edit diff %+v, want one Update of web", got)
		}
		if got := scenarioChangedFields(st.Diff); !slices.Equal(got, sc.specKeys) {
			t.Errorf("spec edit changes %v, want %v", got, sc.specKeys)
		}

		before := scenarioServiceID(t, rt, project, "web")
		st, err = rec.Reconcile(ctx, app, true)
		if err != nil {
			t.Fatalf("reconcile(sync after spec edit): %v", err)
		}
		if st.Error != "" {
			t.Fatalf("reconcile(sync after spec edit) error: %s", st.Error)
		}
		if after := scenarioServiceID(t, rt, project, "web"); after == before {
			t.Errorf("spec edit sync did not recreate web: container %s kept", before)
		}
		if !st.Diff.Empty() {
			t.Errorf("post-spec-sync diff not empty: %+v", st.Diff.Items)
		}
		if st.Sync != model.SyncSynced {
			t.Errorf("post-spec-sync status = %s, want Synced", st.Sync)
		}
	}

	// bindEdit: simulate an edit to a bind-mounted file after convergence.
	// A check must report it as drift (compose alone cannot see it); a sync
	// must force-recreate and converge again.
	if len(sc.bindEdit) > 0 {
		src.ExtraFiles = sc.bindEdit
		st, err := rec.Reconcile(ctx, app, false)
		if err != nil {
			t.Fatalf("reconcile(check after bind edit): %v", err)
		}
		found := false
		if st.Diff != nil {
			for _, it := range st.Diff.Items {
				if it.Type == model.DiffUpdate && strings.Contains(it.Reason, "changed since last apply") {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("bind edit not detected in diff: %+v", st.Diff.Items)
		}
		if st.Sync != model.SyncOutOfSync {
			t.Errorf("post-edit status = %s, want OutOfSync", st.Sync)
		}

		// The sync must actually recreate the bound service: a recreate that
		// does nothing still leaves the hashes saved and the status Synced, so
		// the container id is what proves it ran. The mount path is this
		// scenario's own (web owns site.conf).
		before, db := scenarioServiceID(t, rt, project, "web"), scenarioServiceID(t, rt, project, "db")
		if before == "" {
			t.Fatalf("web has no container before the bind edit sync")
		}
		st, err = rec.Reconcile(ctx, app, true)
		if err != nil {
			t.Fatalf("reconcile(sync after bind edit): %v", err)
		}
		if st.Error != "" {
			t.Fatalf("reconcile(sync after bind edit) error: %s", st.Error)
		}
		if after := scenarioServiceID(t, rt, project, "web"); after == before {
			t.Errorf("bind edit sync did not recreate web: container %s kept", before)
		}
		if after := scenarioServiceID(t, rt, project, "db"); after != db {
			t.Errorf("bind edit sync replaced db, which does not use the file")
		}
		if containerFile != nil {
			const want = "server { listen 8080; }"
			if got := containerFile(t, project, "web", "/etc/nginx/conf.d/default.conf"); got != want {
				t.Errorf("web sees %q after the recreate, want %q", got, want)
			}
		}
		if !st.Diff.Empty() {
			t.Errorf("post-recreate diff not empty: %+v", st.Diff.Items)
		}
		if st.Sync != model.SyncSynced {
			t.Errorf("post-recreate status = %s, want Synced", st.Sync)
		}
	}

	// destroy-removes-everything: Down must leave nothing behind — containers
	// AND the project network (a leak here exhausts daemon address pools).
	// Down targets the effective project (the compose file's `name:` may
	// differ from the app name).
	if sc.name == "destroy-removes-everything" {
		if err := rt.Down(ctx, sync.EffectiveProject(app, st.Desired)); err != nil {
			t.Fatalf("destroy: %v", err)
		}
		live, err := rt.ListContainers(ctx, project)
		if err != nil {
			t.Fatalf("list after destroy: %v", err)
		}
		if len(live) != 0 {
			t.Errorf("containers left after destroy: %+v", live)
		}
		if insp, ok := rt.(runtime.EnvInspector); ok {
			nets, err := insp.ListNetworks(ctx, project)
			if err != nil {
				t.Fatalf("list networks after destroy: %v", err)
			}
			if len(nets) != 0 {
				t.Errorf("networks left after destroy (teardown leak): %+v", nets)
			}
		}
	}
}

func item(service string, typ model.DiffType) model.DiffItem {
	return model.DiffItem{Service: service, Type: typ}
}

// waitUnhealthy polls until any container in the project reports an unhealthy
// docker healthcheck.
func waitUnhealthy(t *testing.T, rt runtime.Runtime, ctx context.Context, project string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		live, err := rt.ListContainers(ctx, project)
		if err != nil {
			t.Fatalf("list while waiting for unhealthy: %v", err)
		}
		for _, c := range live {
			if c.Health == "unhealthy" {
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("no container unhealthy after %s", timeout)
}

// waitServiceNotRunning polls until the service's container leaves the
// running state. Real daemons transition state asynchronously after a kill;
// the reconciler tolerates that in production, so the suite does too.
func waitServiceNotRunning(t *testing.T, rt runtime.Runtime, ctx context.Context, project, service string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		live, err := rt.ListContainers(ctx, project)
		if err != nil {
			t.Fatalf("list while waiting for %s to stop: %v", service, err)
		}
		running := false
		for _, c := range live {
			if c.Service == service && c.State == "running" {
				running = true
			}
		}
		if !running {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("service %s still running after %s", service, timeout)
}

func items(is ...model.DiffItem) []model.DiffItem { return is }

// diffKeys reduces a diff to comparable (service, type) pairs.
func diffKeys(d *model.Diff) []model.DiffItem {
	if d == nil {
		return nil
	}
	out := append([]model.DiffItem(nil), d.Items...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Service != out[j].Service {
			return out[i].Service < out[j].Service
		}
		return out[i].Type < out[j].Type
	})
	return out
}

func equalKeys(got, want []model.DiffItem) bool {
	if len(got) != len(want) {
		return false
	}
	got = diffKeys(&model.Diff{Items: got})
	want = diffKeys(&model.Diff{Items: want})
	for i := range got {
		if got[i].Service != want[i].Service || got[i].Type != want[i].Type {
			return false
		}
	}
	return true
}

// downWithVolumes takes a scenario's project down and removes its volumes too.
// Down keeps them by design, so only this test helper removes any, with the
// docker CLI and by the project's compose label. A volume still in use is an
// error.
func downWithVolumes(ctx context.Context, rt runtime.Runtime, project string) error {
	if project == "" {
		return errors.New("no project to take down")
	}
	if err := rt.Down(ctx, project); err != nil {
		return err
	}
	d, ok := rt.(*docker.Runtime)
	if !ok {
		return nil // the mock's volumes go with their containers
	}
	// Always name the daemon the runtime talks to: without -H the CLI follows a
	// docker context, and would look for the volumes on another host.
	host := cmp.Or(d.DockerHost, os.Getenv("DOCKER_HOST"), "unix:///var/run/docker.sock")
	run := func(args ...string) (string, error) {
		args = append([]string{"-H", host}, args...)
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("docker %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return string(out), nil
	}
	names, err := run("volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(names) {
		if _, err := run("volume", "rm", name); err != nil {
			return err
		}
	}
	return nil
}
