package main

import (
	"strings"
	"testing"
)

func TestAttachBackendTargets(t *testing.T) {
	if _, err := attachBackend("/run/seagull.sock", "seagull"); err == nil {
		t.Error("--remote-bin accepted for a socket path")
	}
	if _, err := attachBackend("/run/seagull.sock", ""); err != nil {
		t.Errorf("socket path: %v", err)
	}
	if _, err := attachBackend("ssh://deploy@prod-1/var/lib/seagull/seagull.sock", "/opt/seagull"); err != nil {
		t.Errorf("ssh target: %v", err)
	}
	_, err := attachBackend("ssh://deploy:s3cret@prod-1", "")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("ssh target with a password: %v", err)
	}
}

func TestDialStdioUsage(t *testing.T) {
	if err := dialStdioMain([]string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("two sockets: %v", err)
	}
}
