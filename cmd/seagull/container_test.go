package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/config"
)

// TestCheckContainerPaths: against a docker daemon that says where the
// container's folder is on the host, only a confirmed mismatch refuses, and
// only in the container image.
func TestCheckContainerPaths(t *testing.T) {
	id := strings.Repeat("ab", 32)
	for name, tc := range map[string]struct {
		marker, source, id string
		refuse, warn       bool
	}{
		"same path":         {"1", "/data", id, false, false},
		"other path":        {"1", "/volume2", id, true, false},
		"unknown container": {"1", "/volume2", strings.Repeat("cd", 32), false, true},
		"not the image":     {"", "/volume2", id, false, false},
		"turned off":        {"0", "/volume2", id, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("SEAGULL_CONTAINER", tc.marker)
			dir, err := os.MkdirTemp("", "sg") // short: a unix socket path has a length limit
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/_ping"):
					w.Header().Set("Api-Version", "1.44")
				case strings.HasSuffix(r.URL.Path, "/containers/"+id+"/json"):
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"Id":%q,"Mounts":[{"Type":"bind","Source":%q,"Destination":"/data"}]}`, id, tc.source)
				default:
					http.NotFound(w, r)
				}
			})}
			go srv.Serve(ln)
			defer srv.Close()
			info := filepath.Join(dir, "mountinfo")
			writeConfig(t, info, "1 0 0:1 / / rw - overlay overlay rw\n"+
				"2 1 8:1 /docker/containers/"+tc.id+"/hostname /etc/hostname rw - ext4 /dev/sda1 rw\n"+
				"3 1 8:1 /x /data rw - ext4 /dev/sda1 rw\n")
			ctrl, err := app.New(&config.Config{Hosts: []config.Host{{Name: "nas", Docker: "unix://" + ln.Addr().String()}}}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer ctrl.Close()

			var logs bytes.Buffer
			err = checkContainerPaths(context.Background(), ctrl, slog.New(slog.NewTextHandler(&logs, nil)), info, "/data/repos")
			if (err != nil) != tc.refuse {
				t.Errorf("err = %v, want refusal %v", err, tc.refuse)
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != tc.warn {
				t.Errorf("warned = %v, want %v: %s", warned, tc.warn, logs.String())
			}
		})
	}
}

// TestServeRunsTheContainerCheck: serve itself runs the check when the image's
// marker is set. With no docker host it cannot tell, so it warns and starts.
func TestServeRunsTheContainerCheck(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	writeConfig(t, cfg, oneHost)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary(t), "serve", "-config", cfg, "-socket", filepath.Join(dir, "run", "s.sock"), "-git-cache", filepath.Join(dir, "repos"))
	cmd.Env = append(os.Environ(), "SEAGULL_CONTAINER=1", "SEAGULL_STATE_DIR="+dir, "SEAGULL_DATA_DIR="+dir)
	logs := &stopOnStart{cancel: cancel}
	cmd.Stderr = logs
	_ = cmd.Run()
	if s := logs.buf.String(); !strings.Contains(s, "cannot check that seagull's folders") || !strings.Contains(s, "msg=started") {
		t.Errorf("want the check's warning and a start, got:\n%s", s)
	}
}

// stopOnStart collects serve's log and stops it once it has started.
// The buffer is not embedded: its ReadFrom would bypass Write.
type stopOnStart struct {
	buf    bytes.Buffer
	cancel context.CancelFunc
}

func (s *stopOnStart) Write(p []byte) (int, error) {
	n, err := s.buf.Write(p)
	if strings.Contains(s.buf.String(), "msg=started") {
		s.cancel()
	}
	return n, err
}
