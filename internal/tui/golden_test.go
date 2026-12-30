package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// stripANSI removes escape sequences for golden comparison.
func stripANSI(s string) string { return ansi.Strip(s) }

var updateGoldens = os.Getenv("SEAGULL_UPDATE_GOLDENS") == "1"

// goldenSizes are the terminals the goldens keep: minimum and wide.
var goldenSizes = []struct {
	name string
	w, h int
}{{"80x24", 80, 24}, {"120x32", 120, 32}}

// bigGoldenSizes are a tall page and a wide terminal. Their files are big, so
// only the screens in bigGoldens are kept at them.
var bigGoldenSizes = []struct {
	name string
	w, h int
}{{"154x87", 154, 87}, {"310x87", 310, 87}}

// bigGoldens names the goldens kept at bigGoldenSizes too.
var bigGoldens = map[string]bool{"overview": true, "app-detail": true, "diff": true, "container-view": true,
	"host-screen": true, "host-page": true, "docker": true, "events-focused": true, "filter-active": true, "draft-detail": true, "draft-seal": true,
	"preview-detail": true, "toasts": true, "confirm": true, "actions": true, "event-modal": true, "palette": true,
	"keymap": true, "multi-healthy": true, "app-containers": true, "app-ok": true, "app-failed": true, "app-syncing": true,
	"compose": true, "compose-raw": true, "compose-mark": true, "compose-search": true,
	"activity": true, "log": true}

// goldenSizesOf are the sizes the named golden is kept at.
func goldenSizesOf(name string) []struct {
	name string
	w, h int
} {
	if name == "docker-images" || name == "docker-volumes" || name == "docker-networks" {
		return bigGoldenSizes[:1]
	}
	if bigGoldens[name] {
		return slices.Concat(goldenSizes, bigGoldenSizes)
	}
	return goldenSizes
}

// goldenCases are the screens the goldens keep.
var goldenCases = []struct {
	name string
	keys []string
}{
	{"overview", nil},
	{"host-screen", []string{"right"}},
	{"host-page", []string{"enter", "o", "x"}},
	{"app-detail", []string{"down", "enter"}},
	{"app-ok", []string{"down", "down", "enter"}},
	{"app-failed", []string{"down", "enter"}},
	{"app-syncing", []string{"down", "enter"}},
	{"diff", []string{"down", "3"}},
	{"activity", []string{"down", "enter", "s", "x", "2", "down"}},
	{"log", []string{"down", "down", "enter", "5", "tab"}},
	{"orphans", []string{"o", "x"}},
	{"events-focused", []string{"tab", "tab", "down"}},
	{"confirm", []string{"down", "enter", "a", "s"}},
	{"actions", []string{"down", "enter", "a"}},
	{"keymap", []string{"?"}},
	{"draft-detail", []string{"down", "down", "down", "down", "enter"}},
	{"draft-seal", []string{"down", "down", "down", "down", "S"}},
	{"draft-new", []string{"n"}},
	{"draft-from", []string{"down", "F"}},
	{"draft-clashes", []string{"down", "F", "enter"}},
	{"draft-seal-clashes", []string{"down", "down", "down", "down", "S"}},
	{"draft-seal-clashes-list", []string{"down", "down", "down", "down", "S", "c"}},
	{"draft-seal-clashes-list-scrolled", []string{"down", "down", "down", "down", "S", "c", "down", "down", "down", "down"}},
	{"draft-clashes-many", []string{"down", "F", "enter"}},
	{"draft-clashes-many-scrolled", []string{"down", "F", "enter", "down", "down", "down", "down"}},
	{"draft-publish", []string{"down", "down", "down", "down", "B"}},
	{"draft-handed", []string{"down", "down", "down", "down", "enter"}},
	{"draft-orphan", []string{"down", "down", "down", "down", "enter"}},
	{"draft-orphan-discard", []string{"down", "down", "down", "down", "D"}},
	{"preview-new", []string{"down", "W"}},
	{"preview-clashes", []string{"down", "W", "f", "e", "a", "t", "u", "r", "e", "/", "x", "enter"}},
	{"preview-detail", []string{"down", "down", "enter"}},
	{"preview-expiry", []string{"down", "down", "E"}},
	{"preview-discard", []string{"down", "down", "D"}},
	{"preview-sync-refused", []string{"down", "down", "s"}},
	{"in-flight", []string{"down", "enter"}},
	{"toasts", []string{"down", "enter", "s"}},
	{"ops-tab", []string{"down", "enter", "s", "x", "0", "5"}},
	{"filter-active", []string{"/", "b"}},
	{"filter-status", []string{"f"}},
	{"palette", []string{"down", "ctrl+p", "g", "i"}},
	{"diff-rich", []string{"down", "3"}},
	{"app-containers", []string{"down", "down", "enter"}},
	{"container-view", []string{"down", "down", "enter", "enter"}},
	{"compose", []string{"down", "enter", "6"}},
	{"compose-raw", []string{"down", "enter", "6", "v"}},
	{"compose-mark", []string{"down", "enter", "6", "j", "j", "j"}},
	{"compose-search", []string{"down", "enter", "6", "/", "i", "m", "a"}},
	{"warnings", []string{"down", "enter"}},
	{"updates", nil},
	{"app-updates", []string{"down", "down", "enter"}},
	{"add-form", goldenAddKeys},
	{"add-checked", append(append([]string{}, goldenAddKeys...), "enter")},
	{"add-refused", append(append([]string{}, goldenAddKeys...), "enter")},
	{"add-adopts", append(append([]string{}, goldenAddKeys...), "enter")},
	{"add-early-refusal", append(append([]string{}, goldenAddNoPathKeys...), "enter")},
	{"remove-confirm", []string{"down", "X"}},
	{"git-interval", []string{"down", "i"}},
	// The Docker view: d, then down to ops-agent-1; its detail, on the terminals with no
	// room for it beside the table.
	{"docker", []string{"d", "down", "down", "down", "down", "down"}},
	{"docker-detail", []string{"d", "down", "down", "down", "down", "down", "enter"}},
	{"docker-images", []string{"d", "right", "down"}},
	{"docker-volumes", []string{"d", "right", "right"}},
	{"docker-networks", []string{"d", "left"}},
}

// goldenAddKeys fill the add-app form in tab order: name, repo, ref, path, the
// host (left as it opens), secretEnv.
var goldenAddKeys = []string{"I", "ledger", "tab", "https://git.example/ledger.git", "tab", "main", "tab", "deploy", "tab", "tab", "LEDGER_TOKEN"}

// goldenAddNoPathKeys fill the add-app form with the path left blank: the
// server refuses it before any clone.
var goldenAddNoPathKeys = []string{"I", "ledger", "tab", "https://git.example/ledger.git", "tab", "main", "tab", "tab", "tab", "LEDGER_TOKEN"}

// goldenAppChecks are what CheckApp answers for the goldens that check an app.
var goldenAppChecks = map[string]*model.AppCheck{
	"add-checked": {OK: true, Revision: "9f2c4ab1e0d7c3b5a8e6f4d2c1b0a9e8f7d6c5b4", Services: []string{"web", "db"},
		Diff: &model.Diff{App: "ledger", Items: []model.DiffItem{
			{Service: "web", Type: model.DiffCreate, Reason: "service not running"},
			{Service: "db", Type: model.DiffCreate, Reason: "service not running"},
		}}},
	"add-refused": {OK: false, Revision: "9f2c4ab1e0d7c3b5a8e6f4d2c1b0a9e8f7d6c5b4", Services: []string{"web", "db"},
		Clashes:  []string{"port 8080 is published by shop-web-1 on demo"},
		Problems: []string{"clash: port 8080 is published by shop-web-1 on demo", "container name shop-db-1 is taken on demo"}},
	"add-early-refusal": {OK: false,
		Problems: []string{"path is required: the compose file inside the repo, e.g. docker-compose.yml"}},
	"add-adopts": {OK: true, Revision: "9f2c4ab1e0d7c3b5a8e6f4d2c1b0a9e8f7d6c5b4", Services: []string{"web", "db"},
		Notes: []string{"project ledger is already running on demo: adding adopts it"},
		Diff: &model.Diff{App: "ledger", Items: []model.DiffItem{
			{Service: "web", Type: model.DiffUpdate, Reason: "image differs"},
		}}},
}

// goldenInFlight names the goldens whose app blog is mid-reconcile.
var goldenInFlight = map[string]bool{"in-flight": true}

// goldenRichDiff names the goldens whose app blog has field-level changes.
var goldenRichDiff = map[string]bool{"diff-rich": true, "compose-mark": true}

// goldenDrafts names the goldens that have the draft ledger on host demo (see
// goldenDraftFixture); the draft keys select it, so the sidebar has four
// moves to reach it from the host row.
var goldenDrafts = map[string]bool{"draft-detail": true, "draft-seal": true, "draft-seal-clashes": true, "draft-new": true,
	"draft-seal-clashes-list": true, "draft-seal-clashes-list-scrolled": true,
	"draft-publish": true, "draft-handed": true, "draft-orphan": true, "draft-orphan-discard": true}

// goldenCreateClashes is what a draft made from app shop clashes with: a
// blocking port and container name of its app, and a shared network listed.
func goldenCreateClashes() []model.DraftClash {
	return []model.DraftClash{
		{Kind: "port", Blocking: true, Message: "port 8080/tcp is also published by app shop: publish another host port",
			Subject: "port 8080/tcp", UsedBy: "shop", Fix: "publish another host port"},
		{Kind: "container-name", Blocking: true, Message: `container_name "shop-web" is also used by app shop on host demo: rename the container`,
			Subject: `container name "shop-web"`, UsedBy: "shop", Fix: "rename the container"},
		{Kind: "external-network", Blocking: false, Message: "external network proxy is also used by app blog: shared on purpose, not blocked",
			Subject: "network proxy", UsedBy: "blog", Fix: "nothing to fix: shared on purpose"},
	}
}

// goldenManyClashes is a draft that clashes with seven things: more than the
// seal preview lists, so the clash list scrolls.
func goldenManyClashes() []model.DraftClash {
	return append(goldenCreateClashes(),
		model.DraftClash{Kind: "port", Blocking: true, Message: "port 8443/tcp is also published by app shop: publish another host port",
			Subject: "port 8443/tcp", UsedBy: "shop", Fix: "publish another host port"},
		model.DraftClash{Kind: "bind-mount", Blocking: true, Message: "bind source /srv/shop/data is also mounted by app shop: bind a folder of its own outside the checkout, or mount it read-only (:ro)",
			Subject: "/srv/shop/data", UsedBy: "shop", Fix: "bind a folder of its own outside the checkout, or mount it read-only (:ro)"},
		model.DraftClash{Kind: "traefik-host", Blocking: true, Message: "traefik host shop.example.net is also routed by app shop: change the host name",
			Subject: "host shop.example.net", UsedBy: "shop", Fix: "change the host name"},
		model.DraftClash{Kind: "external-volume", Blocking: true, Message: "external volume cache is also used by app blog: give the draft its own volume",
			Subject: "volume cache", UsedBy: "blog", Fix: "use a volume of its own"},
	)
}

// goldenBlockedPreview is the seal preview of a draft whose clashes block the
// seal (seven of them, six blocking), over a diff longer than the preview window.
func goldenBlockedPreview() model.SealPreview {
	return model.SealPreview{
		Error:   "6 clash(es) block the seal: see CLASHES",
		Clashes: goldenManyClashes(),
		Changes: []model.DraftChange{{Path: "compose.yaml", Kind: "changed"}},
		Diffs: []model.DraftDiff{{Path: "compose.yaml", Kind: "changed",
			Text: "@@ -1,12 +1,12 @@\n" + strings.TrimSuffix(strings.Repeat("+    ports: [\"8081:80\"]\n", 12), "\n")}},
	}
}

// goldenDraftFixture adds the draft ledger: sealed once, with two files changed
// since, and a seal preview of those changes with their diffs. handed makes it
// published and taken over by the app ledger.
func goldenDraftFixture(b *fake.Backend, handed bool) {
	b.Drafts = append(b.Drafts, model.DraftInfo{Name: "ledger", Host: "demo", Folder: "/srv/seagull/drafts/ledger",
		Path: "/srv/seagull/drafts/ledger", Seals: 1, LastSeal: goldenNow.Add(-2 * time.Hour), LastMessage: "first cut"})
	if handed {
		info := &b.Drafts[len(b.Drafts)-1]
		info.HandedOver = true
		info.Published = &model.DraftPublished{URL: "ssh://git@git.example.net/ops/ledger.git", Branch: "main",
			Commit: "9c2e7a1d4b6f80a3c5e7d9b1f2a4c6e8d0b2f4a6", At: goldenNow.Add(-time.Hour)}
	}
	const seal = "4f1c2a9e8b7d6c5b4a3928170615243c2d1e0f9a"
	b.Apps = append(b.Apps, model.AppStatus{App: "ledger", Host: "demo", Sync: model.SyncSynced, Health: model.HealthHealthy,
		LastSync: goldenNow, Revision: seal})
	b.DraftDetails = map[string]model.DraftDetail{"ledger": {
		Info:    b.Drafts[len(b.Drafts)-1],
		Files:   []model.DraftEntry{{Path: "compose.yaml", Size: 312}, {Path: "web", Dir: true}, {Path: "web/index.html", Size: 96}},
		Lines:   map[string]int{"compose.yaml": 18, "web/index.html": 2},
		Seals:   []model.DraftSeal{{Hash: seal, Time: goldenNow.Add(-2 * time.Hour), Message: "first cut"}},
		Pending: []model.DraftChange{{Path: "compose.yaml", Kind: "changed"}, {Path: "web/index.html", Kind: "added"}},
	}}
	if handed {
		d := b.DraftDetails["ledger"]
		d.Snippet = "apps:\n  - name: ledger\n    repo: ssh://git@git.example.net/ops/ledger.git\n    ref: main\n    path: compose.yaml\n    host: demo\n    autoSync: false\n"
		b.DraftDetails["ledger"] = d
	}
	b.Preview = model.SealPreview{Token: "tok", Changes: []model.DraftChange{
		{Path: "compose.yaml", Kind: "changed"}, {Path: "web/index.html", Kind: "added"}},
		Diffs: []model.DraftDiff{
			{Path: "compose.yaml", Kind: "changed", Text: "@@ -1,4 +1,4 @@\n services:\n   web:\n-    image: nginx:1.27\n+    image: nginx:1.28\n     ports: [\"8080:80\"]"},
			{Path: "web/index.html", Kind: "added", Text: "@@ -0,0 +1,2 @@\n+<h1>ledger</h1>\n+<p>hello</p>"},
		}}
}

// goldenPreviewFixture adds a branch preview of app blog under it: 23 hours
// left, not synced, with a blocking port clash from the last check.
func goldenPreviewFixture(b *fake.Backend) {
	b.Previews = append(b.Previews, model.PreviewInfo{Name: "blog-feature-x", App: "blog", Branch: "feature/x",
		Host: "demo", Project: "blog-feature-x", ExpiresAt: goldenNow.Add(23 * time.Hour), CreatedAt: goldenNow.Add(-time.Hour),
		Clashes: []model.DraftClash{{Kind: "port", Blocking: true,
			Message: "port 8080/tcp is also published by app blog: publish another host port",
			Subject: "port 8080/tcp", UsedBy: "blog", Fix: "publish another host port"}}})
	b.Apps = append(b.Apps, model.AppStatus{App: "blog-feature-x", Host: "demo", Sync: model.SyncOutOfSync,
		Health: model.HealthMissing, LastSync: goldenNow, Revision: "9c2e7a1d4b"})
}

// goldenOrphaned makes the handed-over ledger's app gone from the config: its
// status is the error the controller sets for that draft, and the draft is an
// orphan.
func goldenOrphaned(b *fake.Backend) {
	for i := range b.Drafts {
		b.Drafts[i].Orphaned = true
	}
	d := b.DraftDetails["ledger"]
	d.Info.Orphaned = true
	b.DraftDetails["ledger"] = d
	for i := range b.Apps {
		if b.Apps[i].App == "ledger" {
			b.Apps[i].Sync = model.SyncError
			b.Apps[i].Error = "handed over to app ledger, which is no longer in the config: add it back, or discard the draft"
		}
	}
}

// goldenWarned names the goldens whose app blog has an advisory warning.
var goldenWarned = map[string]bool{"warnings": true}

// goldenUpdated names the goldens whose app shop has a newer image for its
// web service: a pinned tag, shown on the sidebar, the host card, the detail
// and the container row.
var goldenUpdated = map[string]bool{"updates": true, "app-updates": true}

// goldenComposeRaw and goldenComposeRendered are blog's compose file as
// committed and as rendered (masked), marked for richDiff.
const goldenComposeRaw = `name: blog
services:
  web:
    image: nginx:${NGINX_TAG}
    command: ["sh", "-c", "exec nginx -g 'daemon off;'"]
    environment:
      FOO: bar
      NEW_KEY: "1"
      DB_PASSWORD: ${DB_PASSWORD}
    ports:
      - 127.0.0.1:8080:80
    restart: unless-stopped
  db:
    image: postgres:16 # pinned
    labels:
      tier: data
`

const goldenComposeRendered = `name: blog
services:
  web:
    image: nginx:1.27-alpine
    command: ["sh", "-c", "exec nginx -g 'daemon off;'"]
    environment:
      FOO: bar
      NEW_KEY: "1"
      DB_PASSWORD: '***'
    ports:
      - 127.0.0.1:8080:80
    restart: unless-stopped
  db:
    image: postgres:16 # pinned
    labels:
      tier: data
`

func goldenComposeView() model.ComposeView {
	return model.ComposeView{Path: "blog/docker-compose.yml", Raw: goldenComposeRaw, Rendered: goldenComposeRendered,
		Marks: []model.ComposeMark{
			{Line: 3, Service: "web"}, {Line: 4, Service: "web", Field: "image"},
			{Line: 5, Service: "web", Field: "command"}, {Line: 6, Service: "web", Field: "env"},
			{Line: 10, Service: "web", Field: "ports"}, {Line: 12, Service: "web", Field: "restart policy"},
			{Line: 13, Service: "db"}, {Line: 15, Service: "db", Field: "labels"},
		}}
}

// richDiff is blog's pending list with field changes on its updates: a
// label key, a command, env keys, a port and a restart policy.
func richDiff() *model.Diff {
	return &model.Diff{App: "blog", Items: []model.DiffItem{
		{Service: "cache", Type: model.DiffCreate, Reason: "service not running", Image: "redis:7"},
		{Service: "db", Container: "blog-db-1", Type: model.DiffUpdate, Reason: "labels changed",
			Changes: []model.FieldChange{{Field: "labels", Keys: []string{"tier"}}}},
		{Service: "web", Container: "blog-web-1", Type: model.DiffUpdate,
			Reason: "image nginx:1.26-alpine != nginx:1.27-alpine; command changed; env changed; ports changed; restart policy changed",
			Changes: []model.FieldChange{
				{Field: "image", Old: "nginx:1.26-alpine", New: "nginx:1.27-alpine"},
				{Field: "command", Old: "sleep infinity", New: "sh -c 'until pg_isready -h db; do sleep 1; done; exec nginx -g daemon off;'"},
				{Field: "env", Keys: []string{"FOO", "NEW_KEY"}, Added: []string{"NEW_KEY"}},
				{Field: "ports", Old: "80/tcp", New: "127.0.0.1:8080->80/tcp"},
				{Field: "restart policy", Old: "", New: "unless-stopped"},
			}},
	}}
}

// goldenInventories is what each host holds, for the Docker view's golden: demo
// runs the apps shop and blog (one unhealthy), the draft ledger, a preview of
// blog, a compose project ops and a standalone cache; seashore runs gitea.
func goldenInventories() map[string]model.HostInventory {
	started := goldenNow.Add(-3*time.Hour - 12*time.Minute)
	nginx := "sha256:4f1c2a9e8b7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a3928170615243"
	postgres := "sha256:9b1d7e5f3a2c8b6d4e0f1a9c7b5d3e1f8a6c4b2d0e9f7a5c3b1d8e6f4a2c0b9d"
	redis := "sha256:c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c3d2"
	demo := model.HostInventory{Host: "demo", At: goldenNow,
		Containers: []model.InvContainer{
			{ID: "c1", Name: "shop-web-1", Image: "nginx:1.27-alpine", ImageID: nginx, State: "running", Health: "healthy",
				Project: "shop", Service: "web", Owner: model.OwnerApp, OwnerName: "shop",
				Ports:     []model.Port{{Host: 8080, HostIP: "127.0.0.1", Ctl: 80, Proto: "tcp"}, {Ctl: 9090, Proto: "tcp"}},
				StartedAt: started, Networks: []string{"shop_default", "ingress"}, Volumes: []string{"shop-cache", "bind:/usr/share/nginx/html"}},
			{ID: "c2", Name: "blog-db-1", Image: "postgres:16", ImageID: postgres, State: "exited",
				Project: "blog", Service: "db", Owner: model.OwnerApp, OwnerName: "blog",
				StartedAt: started, Networks: []string{"blog_default"}, Volumes: []string{"blog-pgdata"}},
			{ID: "c3", Name: "blog-web-1", Image: "nginx:1.27-alpine", ImageID: nginx, State: "running", Health: "unhealthy",
				Project: "blog", Service: "web", Owner: model.OwnerApp, OwnerName: "blog",
				Ports: []model.Port{{Host: 8081, HostIP: "127.0.0.1", Ctl: 80, Proto: "tcp"}}, StartedAt: started,
				Networks: []string{"blog_default"}},
			{ID: "c4", Name: "ledger-web-1", Image: "nginx:1.28", ImageID: nginx, State: "running",
				Project: "ledger", Service: "web", Owner: model.OwnerDraft, OwnerName: "ledger", StartedAt: started,
				Networks: []string{"ledger_default"}},
			{ID: "c5", Name: "blog-feature-x-web-1", Image: "nginx:1.27-alpine", ImageID: nginx, State: "running",
				Project: "blog-feature-x", Service: "web", Owner: model.OwnerPreview, OwnerName: "blog-feature-x", StartedAt: started,
				Networks: []string{"blog-feature-x_default"}},
			{ID: "c6", Name: "ops-agent-1", Image: "redis:7", ImageID: redis, State: "running",
				Project: "ops", Service: "agent", Owner: model.OwnerCompose, OwnerName: "ops", StartedAt: started,
				Networks: []string{"ops_default"}},
			{ID: "c7", Name: "cache-tmp", Image: "redis:7", ImageID: redis, State: "exited",
				Owner: model.OwnerStandalone, StartedAt: started, Networks: []string{"bridge"}},
		},
		Images: []model.InvImage{
			{ID: nginx, Tags: []string{"nginx:1.27-alpine"}, Size: 49_812_345, Created: goldenNow.Add(-12 * 24 * time.Hour)},
			{ID: postgres, Tags: []string{"postgres:16"}, Size: 412_000_000, Created: goldenNow.Add(-40 * 24 * time.Hour)},
			{ID: redis, Tags: []string{"redis:7"}, Size: 117_000_000, Created: goldenNow.Add(-5 * 24 * time.Hour), Update: true},
			{ID: "sha256:7e2f0a9c1b3d5e7f9a1b3c5d7e9f1a3b5c7d9e1f3a5b7c9d1e3f5a7b9c1d3e5f", Size: 9_000_000, Created: goldenNow.Add(-90 * 24 * time.Hour)},
		},
		Volumes: []model.InvVolume{
			{Name: "shop-cache", Driver: "local", Project: "shop", Size: 1_200_000, Created: goldenNow.Add(-9 * 24 * time.Hour)},
			{Name: "blog-pgdata", Driver: "local", Project: "blog", Size: -1, Created: goldenNow.Add(-40 * 24 * time.Hour)},
			{Name: "old-cache", Driver: "local", Size: 4_096, Created: goldenNow.Add(-31 * 24 * time.Hour)},
		},
		Networks: []model.InvNetwork{
			{Name: "bridge", Driver: "bridge", Builtin: true, Created: goldenNow.Add(-90 * 24 * time.Hour)},
			{Name: "shop_default", Driver: "bridge", Project: "shop", Created: goldenNow.Add(-9 * 24 * time.Hour)},
			{Name: "old_net", Driver: "bridge", Project: "old", Created: goldenNow.Add(-31 * 24 * time.Hour)},
		},
	}
	demo.LinkUsage()
	gitea := model.HostInventory{Host: "seashore", At: goldenNow,
		Containers: []model.InvContainer{{ID: "g1", Name: "gitea", Image: "gitea/gitea:1.22", ImageID: "sha256:aa11", State: "running",
			Owner: model.OwnerApp, OwnerName: "gitea", StartedAt: started}},
		Images: []model.InvImage{{ID: "sha256:aa11", Tags: []string{"gitea/gitea:1.22"}, Size: 210_000_000, Created: goldenNow.Add(-30 * 24 * time.Hour)}},
	}
	gitea.LinkUsage()
	return map[string]model.HostInventory{"demo": demo, "seashore": gitea}
}

// goldenHostPage gives demo what its page can show: a daemon that says its version and
// its channels, and what is left of a removed app.
func goldenHostPage(b *fake.Backend) {
	b.At, b.Version = goldenNow.Add(-2*time.Second), "v1.4.0"
	b.Notify = []string{"ntfy", "webhook"}
	b.OrphanItems = []model.Orphan{
		{Host: "demo", Kind: "network", Name: "old_net", Project: "old"},
		{Host: "demo", Kind: "volume", Name: "old-cache", Project: "old"},
		{Host: "seashore", Kind: "volume", Name: "elsewhere", Project: "old"},
	}
}

// goldenNow anchors the event timestamps so outputs are stable.
var goldenNow = time.Date(2026, 12, 18, 18, 41, 0, 0, time.UTC)

// pageSample is the stats of shop-web-1 on its page.
var pageSample = model.ContainerStats{At: goldenNow, CPUPercent: 0.4, MemUsage: 39_950_746, PIDs: 5,
	NetRx: 1_258_291, NetTx: 10_276_044, BlockWrite: 12_288}

func goldenModel(t *testing.T, w, h int) Model {
	t.Helper()
	hosts := []model.HostPill{
		{Name: "demo", Transport: "mem"},
		{Name: "seashore", Transport: "ssh"},
	}
	apps := []model.AppStatus{
		{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthMissing,
			Diff: &model.Diff{App: "blog", Items: []model.DiffItem{
				{Service: "web", Type: model.DiffCreate, Reason: "service not running"},
				{Service: "db", Type: model.DiffCreate, Reason: "service not running"},
			}},
			LastSync: goldenNow.Add(-12 * time.Second)},
		{App: "shop", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy,
			LastSync: goldenNow, LastDeploy: goldenNow, Live: []model.Container{
				{ID: "abc123", Name: "shop-web-1", Image: "nginx:1.27-alpine", State: "running", Health: "healthy",
					StartedAt: goldenNow.Add(-3*time.Hour - 12*time.Minute), RestartPolicy: "unless-stopped",
					Ports:    []model.Port{{Host: 8080, HostIP: "127.0.0.1", Ctl: 80, Proto: "tcp"}, {Ctl: 9090, Proto: "tcp"}},
					Volumes:  []string{"./site:/usr/share/nginx/html:ro", "shop-cache:/var/cache/nginx"},
					Networks: []string{"shop_default", "ingress"}},
			}},
		{App: "gitea", Host: "seashore", AutoSync: false, Sync: model.SyncSynced, Health: model.HealthHealthy,
			LastSync: goldenNow, LastDeploy: goldenNow.Add(-50 * time.Hour)},
	}
	backend := fake.New(hosts, apps)
	backend.GitInterval = "30m"
	backend.Inventories = goldenInventories()
	for i := 0; i < 3; i++ {
		backend.AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-time.Duration(3-i) * time.Minute),
			Action: "check", Result: string(model.SyncOutOfSync), Summary: "2 pending change(s)", TookMs: 400 + int64(i)*50, By: model.ByDaemon})
	}
	backend.AddEvent(model.Event{App: "shop", Time: goldenNow, Action: "sync", Result: string(model.SyncSynced), Summary: "no changes",
		TookMs: 2100, By: model.ByRequest})
	backend.ComposeViews = map[string]model.ComposeView{"blog": goldenComposeView()}
	backend.Images = map[string]model.ImageInfo{"shop-web-1": {
		ID:           "sha256:4f1c2a9e8b7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a3928170615243",
		Digest:       "nginx@sha256:9a8b7c6d5e4f30211a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f7081",
		Created:      goldenNow.Add(-12 * 24 * time.Hour),
		Entrypoint:   []string{"/docker-entrypoint.sh"},
		Cmd:          []string{"nginx", "-g", "daemon off;"},
		ExposedPorts: []string{"80/tcp"},
		Labels: map[string]string{
			"maintainer":                       "NGINX Docker Maintainers",
			"org.opencontainers.image.source":  "https://github.com/nginxinc/docker-nginx",
			"org.opencontainers.image.version": "1.27.0",
		},
		EnvNames: []string{"PATH", "NGINX_VERSION", "NJS_VERSION", "NJS_RELEASE", "PKG_RELEASE", "DYNPKG_RELEASE"},
		Size:     49_812_345,
		Command:  []string{"/docker-entrypoint.sh", "nginx", "-g", "daemon off;"},
	}}
	backend.LogLines = map[string][]model.LogLine{"shop-web-1": {
		{Time: goldenNow.Add(-40 * time.Second), Stream: "stdout", Text: "/docker-entrypoint.sh: Configuration complete; ready for start up"},
		{Time: goldenNow.Add(-39 * time.Second), Stream: "stdout", Text: `[notice] 1#1: using the "epoll" event method`},
		{Time: goldenNow.Add(-38 * time.Second), Stream: "stdout", Text: "[notice] 1#1: nginx/1.27.0"},
		{Time: goldenNow.Add(-12 * time.Second), Stream: "stderr", Text: `2026/12/18 18:40:29 [error] upstream timed out (110: Connection timed out)`},
		{Time: goldenNow.Add(-2 * time.Second), Stream: "stdout", Text: `10.0.0.5 - - "GET / HTTP/1.1" 200 615`},
	}}

	// The Docker view's container reads: shop-web-1 runs, ops-agent-1 (the
	// docker golden's cursor) runs with a sample and no memory limit.
	// A container's page asks for its stats by name.
	backend.HostLogs = map[string][]model.LogLine{"shop-web-1": nil, "c1": backend.LogLines["shop-web-1"], "c6": {
		{Time: goldenNow.Add(-90 * time.Second), Stream: "stdout", Text: "Server initialized"},
		{Time: goldenNow.Add(-75 * time.Second), Stream: "stderr", Text: "WARNING Memory overcommit must be enabled! Without it, a background save may fail"},
		{Time: goldenNow.Add(-20 * time.Second), Stream: "stdout", Text: "DB saved on disk"},
	}}
	backend.HostStats = map[string]model.ContainerStats{"shop-web-1": pageSample, "c6": {At: goldenNow, CPUPercent: 0.8, MemUsage: 7_340_032,
		PIDs: 6, NetRx: 42_000, NetTx: 9_100, BlockWrite: 4_194_304}}

	m := New(backend, context.Background(), Options{Theme: "macchiato"})
	m.now = func() time.Time { return goldenNow }
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	return onSidebar(mustUpdate(t, m, tickMsg(goldenNow)))
}

// pressKeys runs a sequence of keys through the model.
func pressKeys(t *testing.T, m Model, keys ...string) Model {
	t.Helper()
	for _, k := range keys {
		switch k {
		case "down":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
		case "up":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
		case "enter":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		case "tab":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
		case "esc":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
		case "left":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
		case "right":
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
		case "ctrl+p":
			m = key(t, m, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
		default:
			// Any other key is typed text: one key per rune ("ledger" is six keys).
			for _, r := range k {
				m = key(t, m, runeKey(r))
			}
		}
	}
	return m
}

// goldenCaseModel is the named golden case at w×h: its fixture, then its keys.
func goldenCaseModel(t *testing.T, name string, w, h int) Model {
	t.Helper()
	var keys []string
	for _, c := range goldenCases {
		if c.name == name {
			keys = c.keys
		}
	}
	m := goldenModel(t, w, h)
	if goldenInFlight[name] {
		b := testBackend(m)
		for i := range b.Apps {
			if b.Apps[i].App == "blog" {
				b.Apps[i].InFlight, b.Apps[i].InFlightSince, b.Apps[i].InFlightAction = true, goldenNow.Add(-3*time.Second), "check"
			}
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if name == "confirm" || name == "actions" {
		m = withLive(t, m, "blog", "running", "running")
	}
	if goldenRichDiff[name] {
		b := testBackend(m)
		for i := range b.Apps {
			if b.Apps[i].App == "blog" {
				b.Apps[i].Diff = richDiff()
			}
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if goldenUpdated[name] {
		b := testBackend(m)
		for i := range b.Apps {
			if b.Apps[i].App == "shop" {
				for j := range b.Apps[i].Live {
					b.Apps[i].Live[j].Service = "web"
				}
				b.Apps[i].Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27.1-alpine",
					Kind: "tag", Current: "1.27.1-alpine", Latest: "1.27.3-alpine", CheckedAt: goldenNow}}
			}
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if name == "host-page" {
		goldenHostPage(testBackend(m))
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if strings.HasPrefix(name, "app-") {
		goldenAppPage(testBackend(m), name)
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if goldenWarned[name] {
		b := testBackend(m)
		for i := range b.Apps {
			if b.Apps[i].App == "blog" {
				b.Apps[i].Warnings = []string{warnText}
			}
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if goldenDrafts[name] {
		goldenDraftFixture(testBackend(m), name == "draft-handed" || name == "draft-orphan" || name == "draft-orphan-discard")
		if name == "draft-orphan" || name == "draft-orphan-discard" {
			goldenOrphaned(testBackend(m))
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if name == "draft-clashes" || name == "preview-clashes" {
		testBackend(m).CreateClashes = goldenCreateClashes()
	}
	if strings.HasPrefix(name, "preview-") && name != "preview-new" && name != "preview-clashes" {
		goldenPreviewFixture(testBackend(m))
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	if name == "draft-clashes-many" || name == "draft-clashes-many-scrolled" {
		testBackend(m).CreateClashes = goldenManyClashes()
	}
	if strings.HasPrefix(name, "draft-seal-clashes") {
		testBackend(m).Preview = goldenBlockedPreview()
	}
	if chk, ok := goldenAppChecks[name]; ok {
		testBackend(m).AppCheck = chk
	}
	m = pressKeys(t, m, keys...)
	if name == "app-syncing" {
		op := m.startOp("sync", "blog")
		m.opByID(op).start = goldenNow.Add(-6 * time.Second)
		m.markBusy("blog")
	}
	if goldenDrafts[name] {
		m = mustUpdate(t, m, tickMsg(goldenNow)) // reads the selected draft
	}
	return m
}

// goldenAppPage gives the apps of the page goldens app-ok, app-failed and
// app-syncing their source, their last syncs and their state; other names keep the
// apps of an older daemon, which sends none of these.
func goldenAppPage(b *fake.Backend, name string) {
	if name != "app-ok" && name != "app-failed" && name != "app-syncing" {
		return
	}
	blog, shop := &b.Apps[0], &b.Apps[1]
	for _, st := range []*model.AppStatus{blog, shop} {
		st.Repo, st.Ref, st.Revision = "ssh://git@git.example/ops/demo.git", "main", "4e1c0d2a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e"
	}
	blog.Desired = &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "nginx:1.27-alpine"}, "db": {Image: "postgres:16"}, "cache": {Image: "redis:7"}}}
	switch name {
	case "app-ok":
		shop.Live[0].Service = "web"
		shop.Live = append(shop.Live, model.Container{Name: "shop-db-1", Service: "db", Image: "postgres:16", State: "running", Health: "healthy",
			StartedAt: goldenNow.Add(-6*24*time.Hour - time.Hour), Ports: []model.Port{{Ctl: 5432}}})
		shop.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27-alpine", Kind: "tag", Current: "1.27-alpine", Latest: "1.28-alpine"}}
		b.ComposeViews["shop"] = model.ComposeView{Path: "shop/compose.yaml", Rendered: "name: shop\nservices:\n  web:\n    image: nginx:1.27-alpine\n"}
	case "app-failed":
		blog.Sync, blog.Error = model.SyncError, "compose up: exit status 1\n"+strings.Repeat("pull nginx:1.27-alpine: timeout awaiting response headers\n", 8)
		blog.LastSync = goldenNow.Add(-5 * time.Minute)
	case "app-syncing":
		blog.AutoSync, blog.Diff = false, richDiff()
		blog.Live = []model.Container{{Name: "blog-web-1", Service: "web", Image: "nginx:1.26-alpine", State: "running", StartedAt: goldenNow.Add(-15 * time.Hour)},
			{Name: "blog-db-1", Service: "db", Image: "postgres:16", State: "exited"}}
	}
	blog.LastDeploy = goldenNow.Add(-15 * time.Hour)
	b.AddEvent(model.Event{App: "blog", Time: blog.LastDeploy, Action: "sync", Result: string(model.SyncSynced), Summary: "no changes",
		TookMs: 14200, By: model.ByRequest})
}

// TestGoldenScreens compares the rendered screens (ANSI-stripped) with the
// goldens in testdata. SEAGULL_UPDATE_GOLDENS=1 rewrites them.
func TestGoldenScreens(t *testing.T) {
	for _, c := range goldenCases {
		for _, size := range goldenSizesOf(c.name) {
			t.Run(size.name+"-"+c.name, func(t *testing.T) {
				m := goldenCaseModel(t, c.name, size.w, size.h)
				goldenCompare(t, size.name+"-"+c.name, size.w, stripANSI(m.View().Content)+"\n")
			})
		}
	}
}

// goldenCompare checks got against testdata/<name>.golden (rewritten under
// SEAGULL_UPDATE_GOLDENS=1), then that every line is exactly w cells wide.
func goldenCompare(t *testing.T, name string, w int, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if updateGoldens {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with SEAGULL_UPDATE_GOLDENS=1 to create it)", err)
	}
	if string(want) != got {
		t.Fatalf("screen differs from %s\n%s", path, got)
	}
	// Width test: every line exactly w cells (skip the phantom empty element
	// after the trailing newline).
	for i, line := range strings.Split(got, "\n") {
		if i == len(strings.Split(got, "\n"))-1 && line == "" {
			continue
		}
		if cells := ansi.StringWidth(line); cells != w {
			t.Errorf("line %d is %d cells, want %d: %q", i, cells, w, line)
		}
	}
}

// TestFooterMargin: over every golden case at each of its sizes, the footer row keeps
// at least two blank cells on each side of its hints.
func TestFooterMargin(t *testing.T) {
	for _, c := range goldenCases {
		for _, size := range goldenSizesOf(c.name) {
			t.Run(size.name+"-"+c.name, func(t *testing.T) {
				m := goldenModel(t, size.w, size.h)
				m = pressKeys(t, m, c.keys...)
				rows := strings.Split(strings.TrimRight(stripANSI(m.View().Content), "\n"), "\n")
				foot := rows[len(rows)-1]
				lead := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimLeft(foot, " "))
				trail := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimRight(foot, " "))
				if lead < 2 || trail < 2 {
					t.Errorf("footer has %d leading and %d trailing blank cells, want at least 2: %q", lead, trail, foot)
				}
			})
		}
	}
}

// TestGoldenEventModal: the event modal over a long multi-line error, at each
// of its golden sizes.
func TestGoldenEventModal(t *testing.T) {
	for _, size := range goldenSizesOf("event-modal") {
		t.Run(size.name, func(t *testing.T) {
			m := eventModalModel(t, size.w, size.h)
			goldenCompare(t, size.name+"-event-modal", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}

// TestGoldenEventModalChanges: the event modal over a sync's applied changes,
// at both golden sizes.
func TestGoldenEventModalChanges(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(size.name, func(t *testing.T) {
			m := changesModal(t, size.w, size.h)
			goldenCompare(t, size.name+"-event-modal-changes", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}

// TestGoldenOpModal: an operation from the Ops tab in the modal: a failed sync
// on blog, with its state chip, duration and error, at both golden sizes.
func TestGoldenOpModal(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(size.name, func(t *testing.T) {
			m := goldenModel(t, size.w, size.h)
			m.backend = syncFailBackend{Backend: m.backend}
			m = pressKeys(t, m, "down", "s", "0", "5", "tab", "enter")
			if m.eventModal == nil || m.eventModal.op == nil {
				t.Fatal("enter on the Ops row did not open the operation modal")
			}
			goldenCompare(t, size.name+"-op-modal", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}

// TestGoldenUnicodeIcons: the unicode icon set renders its fallback glyphs.
func TestGoldenUnicodeIcons(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.opts.Icons = "unicode"
	m.icons = PickIcons("unicode")
	got := stripANSI(m.View().Content)
	if !strings.Contains(got, "✓") {
		t.Error("unicode icons not rendered")
	}
}

// TestGoldenComposeNarrow: the Compose tab on a narrow 60x24 screen,
// rendered, raw, on a marked line and with a search.
func TestGoldenComposeNarrow(t *testing.T) {
	for _, c := range []struct {
		name string
		keys []string
	}{
		{"compose", []string{"down", "enter", "6"}},
		{"compose-raw", []string{"down", "enter", "6", "v"}},
		{"compose-mark", []string{"down", "enter", "6", "j", "j", "j"}},
		{"compose-search", []string{"down", "enter", "6", "/", "i", "m", "a"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := pressKeys(t, goldenModel(t, 60, 24), c.keys...)
			goldenCompare(t, "60x24-"+c.name, 60, stripANSI(m.View().Content)+"\n")
		})
	}
}
