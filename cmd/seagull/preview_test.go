package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestPreviewCLIRoundTrip: the socket answers a preview command: an unknown
// app is refused by name, and ls lists none.
func TestPreviewCLIRoundTrip(t *testing.T) {
	sock := draftSocket(t)
	var out bytes.Buffer
	err := previewRun([]string{"new", "web", "main", "-socket", sock}, &out)
	if err == nil || !strings.Contains(err.Error(), "no such app to preview") {
		t.Fatalf("new of an app that does not exist: %q, %v", out.String(), err)
	}
	if err := previewRun([]string{"ls", "-socket", sock}, &out); err != nil {
		t.Fatalf("ls: %v", err)
	}
	if !strings.Contains(out.String(), "NAME") || strings.Contains(out.String(), "web-main") {
		t.Fatalf("ls = %q", out.String())
	}
}

// TestPreviewCLIUsage: no command, and an unknown one, print usage as errors;
// -h succeeds. Sync, discard and expiry are not commands.
func TestPreviewCLIUsage(t *testing.T) {
	var out bytes.Buffer
	for _, cmd := range []string{"sync", "discard", "expiry"} {
		if err := previewRun([]string{cmd}, &out); err == nil {
			t.Errorf("preview %s: want an error (not a command)", cmd)
		}
	}
	if err := previewRun([]string{"-h"}, &out); err != nil || !strings.Contains(out.String(), "usage: seagull preview") {
		t.Errorf("-h: %q, %v", out.String(), err)
	}
	if err := previewRun(nil, &out); err == nil {
		t.Error("no command: want usage as an error")
	}
}

// TestPreviewCLIArgErrorsUsage: a wrong count is a usage error (exit 2) with
// the command's usage line.
func TestPreviewCLIArgErrorsUsage(t *testing.T) {
	var out bytes.Buffer
	err := previewRun([]string{"new", "web"}, &out)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "preview new: want APP BRANCH (got 1 arguments)") ||
		!strings.Contains(err.Error(), "usage: seagull preview new APP BRANCH") {
		t.Errorf("new with one argument: %v (exit %d)", err, exitOf(err))
	}
}
