package scenarios

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/runtime/docker"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// The default suite: in-memory runtime, no docker required. This is what
// runs in any CI and on any machine.
func TestScenariosMock(t *testing.T) {
	Run(t, mem.New())
}

// emptyDaemon is the endpoint of a daemon that has no networks.
func emptyDaemon(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(srv.Close)
	return "tcp://" + srv.Listener.Addr().String()
}

// TestDownWithVolumes runs the helper's docker commands against a stand-in for
// the CLI: they go to the runtime's own endpoint and name one project only.
func TestDownWithVolumes(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := "#!/bin/sh\necho \"$@\" >>" + log + "\ncase \"$*\" in *' ls '*) printf 'shop_a\\nshop_b\\n';; esac\n"
	must(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx := context.Background()

	must(t, downWithVolumes(ctx, mem.New(), "shop"))
	if err := downWithVolumes(ctx, mem.New(), ""); err == nil {
		t.Error("a cleanup without a project worked")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("the mock's cleanup ran docker: %v", err)
	}

	host := emptyDaemon(t)
	want := "-H " + host + " volume ls -q --filter label=com.docker.compose.project=shop\n" +
		"-H " + host + " volume rm shop_a\n-H " + host + " volume rm shop_b\n"
	t.Setenv("DOCKER_CONTEXT", "elsewhere")
	for _, configured := range []string{host, ""} { // "": the daemon of DOCKER_HOST
		t.Setenv("DOCKER_HOST", host)
		if configured != "" {
			t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
		}
		must(t, os.RemoveAll(log))
		rt := &docker.Runtime{DockerHost: configured}
		defer rt.Close()
		must(t, downWithVolumes(ctx, rt, "shop"))
		b, err := os.ReadFile(log)
		must(t, err)
		_, volumes, _ := strings.Cut(string(b), "\n") // the first line is compose down
		if volumes != want {
			t.Errorf("DockerHost %q: docker ran:\n%swant:\n%s", configured, volumes, want)
		}
	}
}
