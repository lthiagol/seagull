package sync_test

import (
	"context"
	"slices"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/sync"
)

// The keys that name other compose files are told of; a service that does not
// run here is not.
func TestReconcileWarnsOfFilesNotRead(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	src := &source.Static{Dir: t.TempDir(), Content: `include: [db.yaml]
services:
  web:
    image: nginx:1.27-alpine
    extends: {file: base.yaml, service: web}
  debug:
    image: busybox:1.37
    extends: {file: base.yaml, service: web}
    profiles: [debug]
`}
	rec := &sync.Reconciler{Source: src, Runtime: mem.New()}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, false)
	if err != nil || st.Error != "" {
		t.Fatalf("%+v, %v", st, err)
	}
	want := []string{
		"include: the included files are not read, so their services are not compared and their containers show as not in the compose file",
		"extends: what service web takes from the other service is not read or compared; an image from there shows as a change",
	}
	if !slices.Equal(st.Warnings, want) {
		t.Errorf("warnings %q, want %q", st.Warnings, want)
	}
}

// A container left from when its profile was active stays: compose does not
// remove it, so it is no pending change, and its state is not the app's health.
func TestInactiveServiceIsNotPending(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	proj, err := sync.ParseProject([]byte(`services:
  web: {image: nginx}
  debug: {image: busybox, profiles: [debug]}
`), nil, "blog")
	if err != nil {
		t.Fatal(err)
	}
	live := []model.Container{
		{Name: "blog-debug-1", Service: "debug", Image: "busybox", State: "exited"},
		{Name: "blog-old-1", Service: "old", Image: "busybox", State: "running"},
		{Name: "blog-web-1", Service: "web", Image: "nginx", State: "running", Networks: []string{"blog_default"}},
	}
	d := sync.Diff("blog", proj, live, "/srv/blog")
	if len(d.Items) != 1 || d.Items[0].Container != "blog-old-1" || d.Items[0].Type != model.DiffRemove {
		t.Errorf("diff %+v, want only blog-old-1 removed", d.Items)
	}
	if h := sync.HealthOf(proj, live); h != model.HealthHealthy {
		t.Errorf("health %s, want Healthy", h)
	}
}

// The refusal offers only what works on any remote host.
func TestReconcileRefusesFileSecretOnRemoteHost(t *testing.T) {
	src := &source.Static{Dir: t.TempDir(), Content: `services:
  web: {image: nginx, secrets: [token]}
secrets:
  token: {file: ./token.txt}
`}
	rt := mem.New()
	rt.RemoteEndpoint = true
	st, err := (&sync.Reconciler{Source: src, Runtime: rt}).Reconcile(context.Background(), model.App{Name: "blog", Host: "far"}, true)
	if err != nil {
		t.Fatal(err)
	}
	const want = `host "far" is a remote docker endpoint and cannot see the files of the checkout (service web has a config or secret from the file ./token.txt); use an absolute path that exists on that host, such as /srv/seagull/blog/...`
	if st.Sync != model.SyncError || st.Error != want {
		t.Errorf("%s %q, want %q", st.Sync, st.Error, want)
	}
	if cs, _ := rt.ListContainers(context.Background(), "blog"); len(cs) != 0 {
		t.Errorf("containers %+v, want none", cs)
	}
}
