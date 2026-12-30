package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tokenFile writes content to a file with mode and returns its path.
func tokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ntfy.token")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadNtfy(t *testing.T, block string) (*Ntfy, error) {
	t.Helper()
	cfg, err := Load(writeCfg(t, "hosts: []\napps: []\nnotify:\n  ntfy:\n"+block))
	if err != nil {
		return nil, err
	}
	return cfg.Notify.Ntfy, nil
}

func TestNotifyOffWithoutBlock(t *testing.T) {
	cfg, err := Load(writeCfg(t, "hosts: []\napps: []\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Notify.Ntfy != nil {
		t.Fatalf("ntfy without a block: %+v", cfg.Notify.Ntfy)
	}
}

func TestNtfyDefaultsAndToken(t *testing.T) {
	tok := tokenFile(t, "  tk-123\n", 0o600)
	n, err := loadNtfy(t, "    server: https://ntfy.example.com\n    topic: seagull\n    token_file: "+tok+"\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if n.Token.Reveal() != "tk-123" {
		t.Errorf("token = %q, want trimmed tk-123", n.Token.Reveal())
	}
	if want := []string{"drift", "failed", "healed", "update"}; !reflect.DeepEqual(n.Events, want) {
		t.Errorf("events = %v, want %v", n.Events, want)
	}
}

func TestNtfyBlockChecks(t *testing.T) {
	tok := tokenFile(t, "tk", 0o600)
	for _, tc := range []struct {
		name, block, want string
	}{
		{"no server", "    topic: t\n", "server is required"},
		{"no topic", "    server: https://n.example.com\n", "topic is required"},
		{"remote http", "    server: http://n.example.com\n    topic: t\n", "must be https"},
		{"bad scheme", "    server: ftp://n.example.com\n    topic: t\n", "must be https"},
		{"no host", "    server: https:///x\n    topic: t\n", "not a valid URL"},
		{"userinfo", "    server: https://u:secret@n.example.com\n    topic: t\n", "must not carry credentials"},
		{"query", "    server: https://n.example.com/?a=b\n    topic: t\n", "query or fragment"},
		{"unknown event", "    server: https://n.example.com\n    topic: t\n    events: [drift, nope]\n", `unknown event "nope"`},
		{"token missing", "    server: https://n.example.com\n    topic: t\n    token_file: /nonexistent/ntfy.token\n", "token_file"},
		{"token dir", "    server: https://n.example.com\n    topic: t\n    token_file: " + t.TempDir() + "\n", "not a regular file"},
		{"token group readable", "    server: https://n.example.com\n    topic: t\n    token_file: " + tokenFile(t, "tk", 0o640) + "\n", "accessible to group or others"},
		{"token world readable", "    server: https://n.example.com\n    topic: t\n    token_file: " + tokenFile(t, "tk", 0o644) + "\n", "accessible to group or others"},
		{"token empty", "    server: https://n.example.com\n    topic: t\n    token_file: " + tokenFile(t, " \n", 0o600) + "\n", "is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadNtfy(t, tc.block)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// The good token file of the table is accepted.
	if _, err := loadNtfy(t, "    server: https://n.example.com\n    topic: t\n    token_file: "+tok+"\n"); err != nil {
		t.Fatalf("0600 token: %v", err)
	}
}

// TestNtfyServerLoopback: http is allowed for the loopback hosts only.
func TestNtfyServerLoopback(t *testing.T) {
	for _, server := range []string{"http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:9"} {
		if _, err := loadNtfy(t, "    server: "+server+"\n    topic: t\n"); err != nil {
			t.Errorf("%s: %v", server, err)
		}
	}
}

// TestNtfyErrorsHideSecrets: no error echoes the server URL's credentials.
func TestNtfyErrorsHideSecrets(t *testing.T) {
	_, err := loadNtfy(t, "    server: https://user:hunter2@n.example.com\n    topic: t\n")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v, want a credential error without the password", err)
	}
}

func TestNtfyEventsExplicit(t *testing.T) {
	n, err := loadNtfy(t, "    server: https://n.example.com\n    topic: t\n    events: [failed]\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if want := []string{"failed"}; !reflect.DeepEqual(n.Events, want) {
		t.Errorf("events = %v, want %v", n.Events, want)
	}
}

// TestLoadUIIgnoresNotify: --attach's loader reads the theme, icons and tui
// settings only. A broken notify block, a missing or unreadable token file,
// and a broken hosts or apps list do not stop it, and the token file is not
// opened (a FIFO would block the open).
func TestLoadUIIgnoresNotify(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "ntfy.token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	content := "theme: latte\nicons: unicode\ntui:\n  serious: true\nhosts: [broken\n"
	content = strings.Replace(content, "hosts: [broken\n", "hosts: 7\napps: nope\n", 1)
	content += "notify:\n  ntfy:\n    server: http://n.example.com\n    topic: t\n    token_file: " + fifo + "\n"
	type result struct {
		cfg *Config
		err error
	}
	done := make(chan result, 1)
	go func() {
		cfg, err := LoadUI(writeCfg(t, content))
		done <- result{cfg, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("LoadUI: %v", r.err)
		}
		if r.cfg.Theme != "latte" || r.cfg.Icons != "unicode" || !r.cfg.TUI.Serious {
			t.Errorf("UI settings = %q %q %+v", r.cfg.Theme, r.cfg.Icons, r.cfg.TUI)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadUI blocked: it opened the token file")
	}

	// The same file is refused by Load, which checks the whole config.
	if _, err := Load(writeCfg(t, content)); err == nil {
		t.Error("Load accepted a broken notify block")
	}

	// UI validation still applies.
	if _, err := LoadUI(writeCfg(t, "theme: solarized\n")); err == nil || !strings.Contains(err.Error(), "unknown theme") {
		t.Errorf("unknown theme: err = %v", err)
	}
}

// TestSecretPrintsRedacted: the token prints as [redacted] in every fmt verb,
// in JSON, and in a config struct printed whole; Reveal still returns it.
func TestSecretPrintsRedacted(t *testing.T) {
	const tok = "tk-leak-me-123"
	cfg, err := Load(writeCfg(t, "hosts: []\napps: []\nnotify:\n  ntfy:\n    server: https://n.example.com\n    topic: t\n    token_file: "+tokenFile(t, tok, 0o600)+"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Notify.Ntfy.Token.Reveal(); got != tok {
		t.Fatalf("Reveal = %q", got)
	}
	ntfy := *cfg.Notify.Ntfy
	js, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	for name, out := range map[string]string{
		"%v of config":   fmt.Sprintf("%v", *cfg),
		"%+v of config":  fmt.Sprintf("%+v", *cfg),
		"%#v of config":  fmt.Sprintf("%#v", *cfg),
		"%v of ntfy":     fmt.Sprintf("%v", ntfy),
		"%+v of ntfy":    fmt.Sprintf("%+v", ntfy),
		"%#v of ntfy":    fmt.Sprintf("%#v", ntfy),
		"%v of pointer":  fmt.Sprintf("%v", cfg.Notify.Ntfy),
		"%+v of pointer": fmt.Sprintf("%+v", cfg.Notify.Ntfy),
		"%s of token":    fmt.Sprintf("%s", cfg.Notify.Ntfy.Token),
		"%q of token":    fmt.Sprintf("%q", cfg.Notify.Ntfy.Token),
		"%#v of token":   fmt.Sprintf("%#v", cfg.Notify.Ntfy.Token),
		"json of config": string(js),
	} {
		if strings.Contains(out, tok) {
			t.Errorf("%s leaks the token: %s", name, out)
		}
	}
	if !strings.Contains(fmt.Sprintf("%+v", ntfy), "[redacted]") {
		t.Error("redaction marker missing from the printed ntfy block")
	}
}
