package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tokenDir holds a.token and b.token (0600), for entries that must load.
func tokenDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for _, n := range []string{"a.token", "b.token"} {
		if err := os.WriteFile(filepath.Join(d, n), []byte("tok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestAddCredentialSplices(t *testing.T) {
	d := tokenDir(t)
	r := func(s string) string { return strings.ReplaceAll(s, "TD", d) }
	newB := GitCredential{Host: "b.example", Username: "bot", TokenFile: d + "/b.token"}
	for _, tc := range []struct{ name, in, want string }{
		{"no git key",
			"# top\nhosts:\n  - name: local\n    runtime: mem\n",
			"# top\nhosts:\n  - name: local\n    runtime: mem\ngit:\n  credentials:\n    - host: b.example\n      username: bot\n      token_file: TD/b.token\n"},
		{"bare git",
			"git:  # creds\nhosts:\n  - name: local\n    runtime: mem\n",
			"git:  # creds\n  credentials:\n    - host: b.example\n      username: bot\n      token_file: TD/b.token\nhosts:\n  - name: local\n    runtime: mem\n"},
		{"empty flow list",
			"git:\n  credentials: []  # none yet\n# tail\n",
			"git:\n  credentials:  # none yet\n    - host: b.example\n      username: bot\n      token_file: TD/b.token\n# tail\n"},
		{"block list",
			"git:\n  credentials:\n    # first\n    - host: a.example\n      username: me # mine\n      token_file: TD/a.token\n\n# after\nhosts: []\n",
			"git:\n  credentials:\n    # first\n    - host: a.example\n      username: me # mine\n      token_file: TD/a.token\n    - host: b.example\n      username: bot\n      token_file: TD/b.token\n\n# after\nhosts: []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, r(tc.in))
			if err := AddCredential(p, newB); err != nil {
				t.Fatal(err)
			}
			wantFile(t, p, r(tc.want))
		})
	}
}

func TestAddCredentialRefusesFlowList(t *testing.T) {
	d := tokenDir(t)
	in := "git:\n  credentials: [{host: a.example, username: me, token_file: " + d + "/a.token}]\n"
	p := editFile(t, in)
	err := AddCredential(p, GitCredential{Host: "b.example", Username: "bot", TokenFile: d + "/b.token"})
	if err == nil || !strings.Contains(err.Error(), "write it as a block list") {
		t.Fatalf("want a block list error, got %v", err)
	}
	wantFile(t, p, in)
	if err := AddCredential(p, GitCredential{Host: "A.example", Username: "x", TokenFile: d + "/b.token"}); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("duplicate host: %v", err)
	}
}

func TestSetCredentialUserChangesOnlyTheValue(t *testing.T) {
	d := tokenDir(t)
	in := "git:\n  credentials:\n    - host: a.example\n      username: \"me\"  # who\n      token_file: " + d + "/a.token\n"
	p := editFile(t, in)
	if err := SetCredentialUser(p, "A.EXAMPLE", "bot"); err != nil {
		t.Fatal(err)
	}
	wantFile(t, p, strings.Replace(in, `"me"`, "bot", 1))
	if err := SetCredentialUser(p, "nope.example", "x"); err == nil {
		t.Error("an unknown host was changed")
	}
}

func TestRemoveCredentialSplices(t *testing.T) {
	d := tokenDir(t)
	two := "git:\n  credentials:\n    - host: a.example\n      username: me\n      token_file: " + d + "/a.token\n    - host: b.example\n      username: bot\n      token_file: " + d + "/b.token\n# end\n"
	p := editFile(t, two)
	if err := RemoveCredential(p, "a.example"); err != nil {
		t.Fatal(err)
	}
	one := "git:\n  credentials:\n    - host: b.example\n      username: bot\n      token_file: " + d + "/b.token\n# end\n"
	wantFile(t, p, one)
	if err := RemoveCredential(p, "b.example"); err != nil {
		t.Fatal(err)
	}
	wantFile(t, p, "git:\n  credentials: []\n# end\n")
	if err := RemoveCredential(p, "b.example"); err == nil {
		t.Error("removed from an empty list")
	}
}
