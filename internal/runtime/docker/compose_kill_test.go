package docker

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/procgroup/procgrouptest"
)

// TestComposeTimeoutKillsHelpers: a compose call that outlives its context
// returns at the deadline, and the helper it left holding the output dies with
// it. Without procgroup.Detach, Wait would block on the stand-in's 60 s sleep.
func TestComposeTimeoutKillsHelpers(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("TMPDIR", t.TempDir()) // Down writes its dummy compose file there
	app := model.App{Name: "shop"}
	composePath := filepath.Join(t.TempDir(), "compose.yml")
	calls := map[string]func(rt *Runtime, ctx context.Context) error{
		"up": func(rt *Runtime, ctx context.Context) error {
			return rt.Up(ctx, app, nil, composePath)
		},
		"stop": func(rt *Runtime, ctx context.Context) error {
			return rt.Stop(ctx, app, nil, composePath, []string{"web"})
		},
		"down": func(rt *Runtime, ctx context.Context) error {
			return rt.Down(ctx, "shop")
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			pidFile := procgrouptest.Hang(t, "docker")
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			start := time.Now()
			if err := call(&Runtime{}, ctx); err == nil {
				t.Fatal("a compose call that hangs returned no error")
			}
			if el := time.Since(start); el > 8*time.Second {
				t.Fatalf("returned after %v, want about the 1 s deadline (plus the wait delay at most)", el)
			}
			procgrouptest.WaitKilled(t, pidFile)
		})
	}
}
