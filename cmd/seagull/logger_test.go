package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	l, err := newLogger(&buf, "text", "warn", true)
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, "msg=shown") || strings.Contains(out, "time=") {
		t.Fatalf("journal text: %q", out)
	}
	buf.Reset()
	l, _ = newLogger(&buf, "text", "info", false)
	l.Info("x")
	if !strings.HasPrefix(buf.String(), "time=") {
		t.Fatalf("text without journal keeps time: %q", buf.String())
	}
	buf.Reset()
	l, _ = newLogger(&buf, "json", "debug", true)
	l.Debug("j")
	if !strings.HasPrefix(buf.String(), `{"time":`) {
		t.Fatalf("json: %q", buf.String())
	}
	if _, err := newLogger(&buf, "xml", "info", false); err == nil {
		t.Error("bad format accepted")
	}
	if _, err := newLogger(&buf, "text", "loud", false); err == nil {
		t.Error("bad level accepted")
	}
}
