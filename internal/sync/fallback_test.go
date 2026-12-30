package sync_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// failingSource fails every load.
type failingSource struct{}

func (failingSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	return nil, "", errors.New("fetch: host unreachable")
}

const notApplied = "not applied: git is unreachable; sync again once it is back"

// TestFallbackReportsWithoutApplying: a failed load with a fallback reports
// Sync and Health from the fallback project, with its warning and no error,
// and never applies, even on a sync pass.
func TestFallbackReportsWithoutApplying(t *testing.T) {
	ctx := context.Background()
	rt := &stuckUp{Runtime: mem.New()}
	app := model.App{Name: "fb", Host: "test"}
	if _, err := (&sync.Reconciler{Source: &fixedSource{services: web("busybox:1.37", nil)}, Runtime: rt}).Reconcile(ctx, app, true); err != nil {
		t.Fatal(err)
	}
	ups := rt.ups
	for _, tc := range []struct {
		image  string
		sync   bool
		want   model.SyncStatus
		notApp bool
	}{
		{"busybox:1.37", false, model.SyncSynced, false},
		{"busybox:1.37", true, model.SyncSynced, true},
		{"busybox:1.38", true, model.SyncOutOfSync, true},
	} {
		image := tc.image
		rec := &sync.Reconciler{Source: failingSource{}, Runtime: rt,
			Fallback: func(_ context.Context, _ model.App, err error) (*model.ComposeProject, string, string, bool) {
				return &model.ComposeProject{Services: web(image, nil)}, "compose.yaml", "git down: " + err.Error(), true
			}}
		st, err := rec.Reconcile(ctx, app, tc.sync)
		if err != nil || st.Error != "" || st.Sync != tc.want || st.Health != model.HealthHealthy {
			t.Fatalf("%+v: status %+v, %v", tc, st, err)
		}
		if len(st.Warnings) == 0 || !strings.HasPrefix(st.Warnings[0], "git down: fetch") {
			t.Errorf("%+v: warnings %q", tc, st.Warnings)
		}
		if slices.Contains(st.Warnings, notApplied) != tc.notApp {
			t.Errorf("%+v: not-applied warning: %q", tc, st.Warnings)
		}
		if rt.ups != ups {
			t.Errorf("%+v: fallback pass called Up", tc)
		}
	}
}

// TestFallbackDeclinedKeepsLoadError: a fallback that returns ok=false keeps
// the load error.
func TestFallbackDeclinedKeepsLoadError(t *testing.T) {
	rec := &sync.Reconciler{Source: failingSource{}, Runtime: mem.New(),
		Fallback: func(context.Context, model.App, error) (*model.ComposeProject, string, string, bool) {
			return nil, "", "", false
		}}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "fb", Host: "test"}, true)
	if err != nil || st.Sync != model.SyncError || !strings.HasPrefix(st.Error, "load desired state: ") {
		t.Fatalf("status %+v, %v", st, err)
	}
}
