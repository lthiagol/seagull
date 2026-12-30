package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// An early SIGHUP must not kill serve: the handler is registered first and the
// signal is buffered until reloadLoop runs. The HUP goes out as soon as the
// socket appears, which is the first point serve is observable; before the fix
// the handler came after startup, so that window killed the process, and
// systemd does not restart a death by SIGHUP.
func TestServeSurvivesEarlyHUP(t *testing.T) {
	bin := binary(t)
	dir := t.TempDir()
	// The socket dir must not be group or world writable; t.TempDir may be.
	sockDir := filepath.Join(dir, "run")
	if err := os.Mkdir(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "seagull.sock")
	cfg := filepath.Join(dir, "config.yaml")
	// Many apps widen the startup window (app.New loads each one's history),
	// so the test catches a handler registered after startup every time.
	body := oneHost + "apps:\n"
	for i := 0; i < 60; i++ {
		body += fmt.Sprintf("  - name: app%d\n    host: mock\n    repo: /srv/git/app%d.git\n", i, i)
	}
	writeConfig(t, cfg, body)

	var logs bytes.Buffer
	cmd := exec.Command(bin, "serve", "-config", cfg, "-socket", sock, "-git-cache", filepath.Join(dir, "repos"))
	cmd.Env = append(os.Environ(), "SEAGULL_STATE_DIR="+dir, "SEAGULL_DATA_DIR="+dir)
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})

	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("serve exited during startup\n%s", logs.String())
		case <-deadline:
			t.Fatalf("serve did not create its socket within 15s\n%s", logs.String())
		case <-time.After(time.Millisecond):
		}
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}

	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		t.Fatalf("an early SIGHUP killed serve\n%s", logs.String())
	default:
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Get("http://seagull/v1/snapshot")
	if err != nil {
		t.Fatalf("serve does not answer after the HUP: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("snapshot status = %d, want 200", resp.StatusCode)
	}
}
