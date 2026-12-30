package sync_test

import (
	"context"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// labelledRuntime reports every container as deployed from dir, as compose
// labels them when an old tool created the stack.
type labelledRuntime struct {
	*mem.Runtime
	dir string
}

func (r *labelledRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	cs, err := r.Runtime.ListContainers(ctx, project)
	for i := range cs {
		labels := map[string]string{}
		for k, v := range cs[i].Labels {
			labels[k] = v
		}
		labels["com.docker.compose.project.working_dir"] = r.dir
		cs[i].Labels = labels
	}
	return cs, err
}

// TestReconcileWarnsForeignWorkingDir: the advisory reaches the status and
// leaves the sync state alone.
func TestReconcileWarnsForeignWorkingDir(t *testing.T) {
	dir := t.TempDir()
	src := &editSource{dir: dir, vols: []string{"./nginx.conf:/etc/nginx/conf.d/default.conf:ro"}}
	rt := &labelledRuntime{Runtime: mem.New(), dir: "/home/deploy/gitops/repos/web"}
	rec := &sync.Reconciler{Source: src, Runtime: rt}
	app := model.App{Name: "hq", Host: "test"}
	st, err := rec.Reconcile(context.Background(), app, true)
	if err != nil {
		t.Fatal(err)
	}
	want := "deployed from /home/deploy/gitops/repos/web, outside seagull's checkout: another tool may still sync this stack; retire it before syncing here"
	if len(st.Warnings) != 1 || st.Warnings[0] != want {
		t.Fatalf("warnings %q, want [%q]", st.Warnings, want)
	}
	if st.Sync != model.SyncSynced {
		t.Errorf("sync %v, want synced: the advisory must not change the sync state", st.Sync)
	}
}
