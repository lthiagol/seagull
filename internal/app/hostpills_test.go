package app

import (
	"context"
	"errors"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// listFailRuntime is a runtime whose daemon cannot be reached: it lists nothing.
type listFailRuntime struct {
	runtime.Runtime
}

func (r *listFailRuntime) ListContainers(context.Context, string) ([]model.Container, error) {
	return nil, errors.New("daemon gone")
}

// A pass that fails to observe its runtime marks the host unreachable.
func TestHostPillFlagsFailedObserve(t *testing.T) {
	ctx := context.Background()
	c, _, _, _ := outageController(t, config.App{Name: "ob"})
	c.runtimes["mock"] = &listFailRuntime{Runtime: c.runtimes["mock"]}

	st := c.Reconcile(ctx, "ob", true)
	if st == nil || st.Sync != model.SyncError || !st.ObserveFailed || st.Error != "observe live state: daemon gone" {
		t.Fatalf("pass: %+v", st)
	}
	if pills := c.HostPills(); len(pills) != 1 || !pills[0].Unreachable {
		t.Fatalf("HostPills = %+v, want mock unreachable", pills)
	}
}

// An app error that only mentions "observe" (a service named observer) does
// not mark its host unreachable: the runtime answered.
func TestHostPillIgnoresObserveText(t *testing.T) {
	ctx := context.Background()
	c, _, _, _ := outageController(t, config.App{Name: "ob"})
	c.runtimes["mock"].(*mem.Runtime).FailUp = errors.New("service observer failed")

	st := c.Reconcile(ctx, "ob", true)
	if st == nil || st.Sync != model.SyncError || st.ObserveFailed || st.Error != "apply: service observer failed" {
		t.Fatalf("pass: %+v", st)
	}
	if pills := c.HostPills(); len(pills) != 1 || pills[0].Unreachable {
		t.Fatalf("HostPills = %+v, want mock reachable", pills)
	}
}

// A lifecycle action that cannot observe the runtime afterwards marks the
// host unreachable like a pass does; any other action error does not.
func TestLifecycleObserveFailureMarksHost(t *testing.T) {
	ctx := context.Background()
	c, _, _, _ := outageController(t, config.App{Name: "ob"})
	if st := c.Reconcile(ctx, "ob", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first pass: %+v", st)
	}
	st := c.actionError("ob", "restart", "compose restart: exit 1")
	if st.ObserveFailed {
		t.Fatalf("a plain action error is flagged: %+v", st)
	}
	if pills := c.HostPills(); pills[0].Unreachable {
		t.Fatalf("HostPills = %+v after a plain action error, want reachable", pills)
	}
	memRT := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &memListFail{Runtime: memRT}
	st = c.Lifecycle(ctx, "ob", "stop")
	if st == nil || !st.ObserveFailed {
		t.Fatalf("observe failure after stop not flagged: %+v", st)
	}
	c.runtimes["mock"] = memRT
	c.SetReconcilePaused("ob", false)
	if pills := c.HostPills(); !pills[0].Unreachable {
		t.Fatalf("HostPills = %+v after an observe failure, want unreachable", pills)
	}
	// The flag goes with the next good status.
	if st := c.Reconcile(ctx, "ob", true); st == nil || st.ObserveFailed {
		t.Fatalf("recovered pass still flagged: %+v", st)
	}
}

// memListFail is the mem runtime (lifecycle included) whose observe fails.
type memListFail struct {
	*mem.Runtime
}

func (r *memListFail) ListContainers(context.Context, string) ([]model.Container, error) {
	return nil, errors.New("daemon gone")
}
