package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// TestInventoryClassifiesByOwner: each container of a host is an app's, a
// draft's, a preview's, another compose project's, or standalone; the images,
// volumes and networks say who uses them; an app's image with a pending update
// is flagged.
func TestInventoryClassifiesByOwner(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	createDraft(t, c, "api")
	commitBranch(t, env.repo, "feature/port", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(ctx, previewSpec("feature/port")); err != nil {
		t.Fatal(err)
	}
	rt, _ := c.RuntimeFor("mock")
	m := rt.(*mem.Runtime)
	m.AddContainer(model.Container{Name: "api-api-1", Project: "api", Service: "api", Image: "busybox:1.37"})
	m.AddContainer(model.Container{Name: "web-feature-port-web-1", Project: "web-feature-port", Service: "web", Image: "nginx:1.27"})
	m.AddContainer(model.Container{Name: "jelly-1", Project: "jellyfin", Service: "jelly", Image: "busybox:1.37"})
	m.AddContainer(model.Container{Name: "loose", Image: "busybox:1.37"})
	m.AddVolume(model.Volume{Name: "old_data", Project: "old"})
	st, _ := c.Store.Get("web")
	cp := *st
	cp.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27", Latest: "1.28"}}
	c.Store.Set(&cp)

	inv, err := c.Inventory(ctx, "mock")
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	if inv.Host != "mock" || inv.At.IsZero() {
		t.Errorf("host %q at %v, want mock and a read time", inv.Host, inv.At)
	}
	type owned struct {
		owner model.Owner
		name  string
	}
	want := map[string]owned{
		"shop-web-1":             {model.OwnerApp, "web"},
		"api-api-1":              {model.OwnerDraft, "api"},
		"web-feature-port-web-1": {model.OwnerPreview, "web-feature-port"},
		"jelly-1":                {model.OwnerCompose, "jellyfin"},
		"loose":                  {model.OwnerStandalone, ""},
	}
	if len(inv.Containers) != len(want) {
		t.Fatalf("containers = %d, want %d: %+v", len(inv.Containers), len(want), inv.Containers)
	}
	for _, ct := range inv.Containers {
		if w := want[ct.Name]; ct.Owner != w.owner || ct.OwnerName != w.name {
			t.Errorf("%s owned by %s %q, want %s %q", ct.Name, ct.Owner, ct.OwnerName, w.owner, w.name)
		}
	}
	for _, i := range inv.Images {
		switch i.Tags[0] {
		case "nginx:1.27":
			if !i.Update || i.Unused {
				t.Errorf("nginx:1.27 = %+v, want an update and in use", i)
			}
		case "busybox:1.37":
			if i.Update || i.Unused || len(i.UsedBy) != 3 {
				t.Errorf("busybox:1.37 = %+v, want no update, used by three containers", i)
			}
		}
	}
	for _, v := range inv.Volumes {
		if v.Name == "old_data" && !v.Unused {
			t.Errorf("old_data = %+v, want unused", v)
		}
	}
}

// TestInventoryUnknownHostAndUnsupportedRuntime: an unknown host is ErrNoHost,
// and a runtime that cannot list the host is ErrInventoryUnsupported, even
// when a read is cached.
func TestInventoryUnknownHostAndUnsupportedRuntime(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	if _, err := c.Inventory(ctx, "nowhere"); !errors.Is(err, model.ErrNoHost) {
		t.Errorf("unknown host: err = %v, want ErrNoHost", err)
	}
	rt, _ := c.RuntimeFor("mock")
	c.runtimes["mock"] = noLogs{rt}
	if _, err := c.Inventory(ctx, "mock"); !errors.Is(err, model.ErrInventoryUnsupported) {
		t.Errorf("runtime without inventory: err = %v, want ErrInventoryUnsupported", err)
	}
}

// countingInventory counts the host reads the runtime serves.
type countingInventory struct {
	*mem.Runtime
	reads int
}

func (r *countingInventory) Inventory(ctx context.Context) (model.HostInventory, error) {
	r.reads++
	return r.Runtime.Inventory(ctx)
}

// TestInventoryCachedForFiveSeconds: a read within five seconds of the host's
// last one is answered from the cache; a later one reads the host again.
func TestInventoryCachedForFiveSeconds(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	now := base
	c.now = func() time.Time { return now }
	rt, _ := c.RuntimeFor("mock")
	counting := &countingInventory{Runtime: rt.(*mem.Runtime)}
	c.runtimes["mock"] = counting

	if _, err := c.Inventory(ctx, "mock"); err != nil || counting.reads != 1 {
		t.Fatalf("first read: err %v, reads %d, want 1", err, counting.reads)
	}
	now = base.Add(4 * time.Second)
	inv, err := c.Inventory(ctx, "mock")
	if err != nil || counting.reads != 1 || !inv.At.Equal(base) {
		t.Errorf("read at +4s: err %v, reads %d, at %v; want the cached copy taken at %v", err, counting.reads, inv.At, base)
	}
	now = base.Add(6 * time.Second)
	if _, err := c.Inventory(ctx, "mock"); err != nil || counting.reads != 2 {
		t.Errorf("read at +6s: err %v, reads %d, want the host read again (2)", err, counting.reads)
	}
}

// TestInventoryClaimsBeforeBareNames: an app named like another app's compose
// project does not take that project. web deploys project shop and api deploys
// project web, so web's containers are api's and shop's are web's.
func TestInventoryClaimsBeforeBareNames(t *testing.T) {
	ctx := context.Background()
	repo := strings.TrimPrefix(gitRepoTree(t, map[string]string{
		"apps/web/docker-compose.yml": shopCompose,
		"apps/api/docker-compose.yml": "name: web\nservices:\n  api:\n    image: busybox:1.37\n",
	}), "file://")
	state := t.TempDir()
	c, err := New(&config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(state, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps: []config.App{
			{Name: "web", Repo: "file://" + repo, Ref: "main", Path: "apps/web/docker-compose.yml", Host: "mock"},
			{Name: "api", Repo: "file://" + repo, Ref: "main", Path: "apps/api/docker-compose.yml", Host: "mock"},
		},
	}, filepath.Join(state, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "api"} {
		if st := c.Reconcile(ctx, name, true); st == nil || st.Error != "" {
			t.Fatalf("first sync of %s: %+v", name, st)
		}
	}
	rt, _ := c.RuntimeFor("mock")
	m := rt.(*mem.Runtime)
	m.AddContainer(model.Container{Name: "web-svc-1", Project: "web", Service: "svc", Image: "busybox:1.37"})
	m.AddContainer(model.Container{Name: "shop-svc-1", Project: "shop", Service: "svc", Image: "busybox:1.37"})

	inv, err := c.Inventory(ctx, "mock")
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	owners := map[string]string{}
	for _, ct := range inv.Containers {
		owners[ct.Name] = string(ct.Owner) + " " + ct.OwnerName
	}
	if owners["web-svc-1"] != "app api" || owners["shop-svc-1"] != "app web" {
		t.Errorf("owners = %v, want web-svc-1 app api and shop-svc-1 app web", owners)
	}
}

// TestInventoryUpdateFlagMatchesDockerRefs: an update for a compose image is
// flagged on the image docker lists, whichever form the compose file writes:
// redis is redis:latest, docker.io/library/nginx:1.27 is nginx:1.27. An image
// with no update stays unflagged.
func TestInventoryUpdateFlagMatchesDockerRefs(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	rt, _ := c.RuntimeFor("mock")
	m := rt.(*mem.Runtime)
	m.AddContainer(model.Container{Name: "cache-1", Image: "redis:latest"})
	m.AddContainer(model.Container{Name: "proxy-1", Image: "nginx:1.27"})
	m.AddContainer(model.Container{Name: "box-1", Image: "busybox:1.37"})
	st, _ := c.Store.Get("web")
	cp := *st
	cp.Updates = []model.ServiceUpdate{
		{Service: "cache", Image: "redis", Latest: "8"},
		{Service: "proxy", Image: "docker.io/library/nginx:1.27", Latest: "1.28"},
	}
	c.Store.Set(&cp)

	inv, err := c.Inventory(ctx, "mock")
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	flagged := map[string]bool{}
	for _, img := range inv.Images {
		flagged[img.Tags[0]] = img.Update
	}
	if !flagged["redis:latest"] || !flagged["nginx:1.27"] || flagged["busybox:1.37"] {
		t.Errorf("update flags = %v, want redis:latest and nginx:1.27 flagged, busybox:1.37 not", flagged)
	}
}

// gatedInventory holds its read until the caller has gone, then reads like a
// runtime that honours its context: a cancelled context fails the read.
type gatedInventory struct {
	*mem.Runtime
	entered   chan struct{}
	cancelled chan struct{}
	reads     atomic.Int32
}

func (g *gatedInventory) Inventory(ctx context.Context) (model.HostInventory, error) {
	g.reads.Add(1)
	g.entered <- struct{}{}
	<-g.cancelled
	if err := ctx.Err(); err != nil {
		return model.HostInventory{}, err
	}
	return g.Runtime.Inventory(ctx)
}

// TestInventoryReadSurvivesCallerCancel: a caller that gives up mid-read does
// not abort the read: it completes and fills the cache for the next poll.
func TestInventoryReadSurvivesCallerCancel(t *testing.T) {
	c, _ := draftController(t)
	rt, _ := c.RuntimeFor("mock")
	gate := &gatedInventory{Runtime: rt.(*mem.Runtime), entered: make(chan struct{}, 4), cancelled: make(chan struct{})}
	c.runtimes["mock"] = gate

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Inventory(ctx, "mock")
		done <- err
	}()
	<-gate.entered
	cancel()
	close(gate.cancelled)
	if err := <-done; err != nil {
		t.Fatalf("read of a cancelled caller: %v", err)
	}
	inv, err := c.Inventory(context.Background(), "mock")
	if err != nil || gate.reads.Load() != 1 || inv.At.IsZero() {
		t.Errorf("next read: err %v, reads %d, at %v; want the cached read (1)", err, gate.reads.Load(), inv.At)
	}
}

// TestInventoryCacheCopiesPerHost: each host's cached read is its own, and
// changing a returned copy changes neither the cache nor another host's read.
func TestInventoryCacheCopiesPerHost(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	rt, _ := c.RuntimeFor("mock")
	rt.(*mem.Runtime).AddContainer(model.Container{Name: "a-1", Image: "busybox:1.37", Networks: []string{"n1"}})
	other := mem.New()
	other.AddContainer(model.Container{Name: "b-1", Image: "nginx:1.27"})
	c.runtimes["other"] = other

	first, err := c.Inventory(ctx, "mock")
	if err != nil {
		t.Fatalf("Inventory mock: %v", err)
	}
	first.Containers[0].Name = "changed"
	first.Containers[0].Networks[0] = "changed"
	first.Images[0].Tags[0] = "changed"
	again, err := c.Inventory(ctx, "mock")
	if err != nil || again.Containers[0].Name != "a-1" || again.Containers[0].Networks[0] != "n1" || again.Images[0].Tags[0] != "busybox:1.37" {
		t.Errorf("cached read after a caller changed its copy: %+v, %v; want a-1 on n1 with busybox:1.37", again, err)
	}
	// again came from the cache: changing it must not reach the next read.
	again.Containers[0].Name = "changed"
	again.Containers[0].Networks[0] = "changed"
	third, err := c.Inventory(ctx, "mock")
	if err != nil || third.Containers[0].Name != "a-1" || third.Containers[0].Networks[0] != "n1" {
		t.Errorf("read after a caller changed a cached copy: %+v, %v; want a-1 on n1", third.Containers, err)
	}
	b, err := c.Inventory(ctx, "other")
	if err != nil || len(b.Containers) != 1 || b.Containers[0].Name != "b-1" {
		t.Errorf("other host: %+v, %v; want its own b-1", b.Containers, err)
	}
}

// TestInventoryStaleEntriesDropped: a host's read older than the TTL is dropped
// by the next read of any host, so an unpolled host keeps nothing; a read of an
// unknown host still sweeps, and the cache is empty after the expiry.
func TestInventoryStaleEntriesDropped(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	now := base
	c.now = func() time.Time { return now }
	c.runtimes["other"] = mem.New()
	if _, err := c.Inventory(ctx, "mock"); err != nil {
		t.Fatalf("read mock: %v", err)
	}
	if _, ok := c.inventories["mock"]; !ok {
		t.Fatal("read of mock is not cached")
	}

	now = base.Add(6 * time.Second)
	if _, err := c.Inventory(ctx, "other"); err != nil {
		t.Fatalf("read other: %v", err)
	}
	if _, ok := c.inventories["mock"]; ok {
		t.Error("mock's read is past its TTL but still cached after a read of other")
	}
	if _, ok := c.inventories["other"]; !ok {
		t.Error("other's fresh read is not cached")
	}

	now = base.Add(12 * time.Second)
	if _, err := c.Inventory(ctx, "nope"); !errors.Is(err, model.ErrNoHost) {
		t.Fatalf("read of an unknown host: %v, want ErrNoHost", err)
	}
	if n := len(c.inventories); n != 0 {
		t.Errorf("cache holds %d host(s) after every read expired, want 0", n)
	}
}
