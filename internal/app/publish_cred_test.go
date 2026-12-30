package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/model"
)

// fakeHTTPSGit puts a git on PATH that records the argv and whole env of each
// remote call to the returned log; it fails those calls with fail (when not
// empty) and runs the real git for the rest.
func fakeHTTPSGit(t *testing.T, fail string) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
	case "$a" in
	ls-remote|fetch|push)
		{ echo "argv: $*"; env; } >> %q
		if [ -n %q ]; then echo %q >&2; exit 128; fi
		exit 0;;
	esac
done
exec %q "$@"
`, log, fail, fail, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestPublishToPrivateHTTPSUsesGitCredentials(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")

	const token = "tok-3f9a1c-secret"
	tokenFile := filepath.Join(base, "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.git.AskPass = "/usr/local/bin/seagull"
	c.git.SetCredentials([]gitcred.Cred{{Host: "git.example.test", Username: "deploy", TokenFile: tokenFile}})
	log := fakeHTTPSGit(t, "")

	url := "https://git.example.test/x/y.git"
	_, err := c.PublishDraft(context.Background(), "web", model.PublishSpec{URL: url, Branch: "main", History: "full", Confirm: "web"})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	rec := string(raw)
	for _, want := range []string{"argv: -c credential.helper= ls-remote", "argv: -c credential.helper= push",
		"SEAGULL_GIT_HOST=git.example.test", "SEAGULL_GIT_TOKEN_FILE=" + tokenFile, "GIT_ASKPASS=/usr/local/bin/seagull"} {
		if !strings.Contains(rec, want) {
			t.Errorf("remote calls lack %q:\n%s", want, rec)
		}
	}
	if strings.Contains(rec, token) {
		t.Error("the token text reached a git argv or env")
	}
	cfg, err := exec.Command("git", "-C", c.draftStore("web").Dir, "config", "--list", "--local").CombinedOutput()
	if err != nil {
		t.Fatalf("git config: %v: %s", err, cfg)
	}
	if strings.Contains(string(cfg), "credential") || strings.Contains(string(cfg), token) {
		t.Errorf("draft store config has credentials:\n%s", cfg)
	}
}

func TestPublishAuthFailureSaysHowToAddACredential(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	fakeHTTPSGit(t, "fatal: could not read Username for 'https://git.example.test': terminal prompts disabled")

	_, err := c.PublishDraft(context.Background(), "web", model.PublishSpec{URL: "https://git.example.test/x/y.git",
		Branch: "main", History: "full", Confirm: "web"})
	if err == nil || !strings.Contains(err.Error(), "add a git.credentials entry") || !strings.Contains(err.Error(), "git.example.test") {
		t.Fatalf("publish without a credential: %v, want the add-an-entry hint", err)
	}
}

// TestPublishRejectedTokenNamesItsFile: a credential the remote refuses says
// which token file to check, not to add an entry, and never shows the token.
func TestPublishRejectedTokenNamesItsFile(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	const token = "tok-rejected-77aa"
	tokenFile := filepath.Join(base, "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.git.AskPass = "/usr/local/bin/seagull"
	c.git.SetCredentials([]gitcred.Cred{{Host: "git.example.test", Username: "deploy", TokenFile: tokenFile}})
	fakeHTTPSGit(t, "remote: Authentication failed for 'https://git.example.test/x/y.git'")

	_, err := c.PublishDraft(context.Background(), "web", model.PublishSpec{URL: "https://git.example.test/x/y.git",
		Branch: "main", History: "full", Confirm: "web"})
	if err == nil || !strings.Contains(err.Error(), "check the token in "+tokenFile) || strings.Contains(err.Error(), "add a git.credentials entry") {
		t.Fatalf("publish with a rejected token: %v, want the check-the-token hint", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("the token text reached the error")
	}
}
