package main

import (
	"os"
	"testing"
)

// TestParseSocketMode: serve takes only the owner's or the group's mode; a
// world bit or any other value is refused at start.
func TestParseSocketMode(t *testing.T) {
	for v, want := range map[string]os.FileMode{"0600": 0o600, "0660": 0o660, "660": 0o660} {
		got, err := parseSocketMode(v)
		if err != nil || got != want {
			t.Errorf("parseSocketMode(%q) = %o, %v; want %o", v, got, err, want)
		}
	}
	for _, v := range []string{"0666", "0606", "0777", "0640", "abc", ""} {
		if got, err := parseSocketMode(v); err == nil {
			t.Errorf("parseSocketMode(%q) = %o, want an error", v, got)
		}
	}
}
