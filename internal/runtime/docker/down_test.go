package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestDownKeepsVolumes: down asks compose for a plain down and the daemon to
// remove the project's networks, and touches no volume.
func TestDownKeepsVolumes(t *testing.T) {
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := "#!/bin/sh\nshift 5\necho \"$@\" >>" + argv + "\n" // without: compose -p shop -f FILE
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir()) // Down writes its dummy compose file there
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // without the API version
		calls = append(calls, r.Method+" "+path)
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case path == "networks":
			_, _ = w.Write([]byte(`[{"Id":"n1","Name":"shop_default"}]`))
		default:
			_, _ = w.Write([]byte(`{"Volumes":[{"Name":"shop_data"}]}`))
		}
	}))
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + srv.Listener.Addr().String()}
	defer rt.Close()
	if err := rt.Down(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(argv); err != nil || string(b) != "down --remove-orphans\n" {
		t.Errorf("compose ran %q, %v; want down --remove-orphans", b, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"GET networks", "DELETE networks/n1"}; !slices.Equal(calls, want) {
		t.Errorf("the daemon was asked %q, want %q", calls, want)
	}
}
