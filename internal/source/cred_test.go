package source

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"

	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/model"
)

// TestLoadPrivateHTTPSRepo serves a bare repo over smart http behind basic
// auth and clones it with the seagull binary as askpass.
func TestLoadPrivateHTTPSRepo(t *testing.T) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git not found")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git http-backend not found")
	}
	// Keep the user's git config (credential helpers) out of the test.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Unsetenv("GIT_ASKPASS")
	os.Unsetenv("SSH_ASKPASS")

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "seagull")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/lthiagol/seagull/cmd/seagull").CombinedOutput(); err != nil {
		t.Fatalf("build seagull: %v: %s", err, out)
	}

	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	work := filepath.Join(tmp, "work")
	os.MkdirAll(work, 0o755)
	git(work, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(work, "compose.yaml"), []byte("services:\n  web:\n    image: busybox\n"), 0o644)
	git(work, "add", "-A", "-f")
	git(work, "commit", "-qm", "init")
	root := filepath.Join(tmp, "srv")
	git(tmp, "clone", "-q", "--bare", work, filepath.Join(root, "stack.git"))

	const user = "bot"
	token := "tok-first-1234"
	var served atomic.Value // the token the server accepts
	served.Store(token)
	// other records every Authorization header it is sent: a redirect off
	// the matched host must never carry the token there.
	var otherAuth stdsync.Mutex
	var otherSeen []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAuth.Lock()
		otherSeen = append(otherSeen, r.Header.Get("Authorization"))
		otherAuth.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer other.Close()
	cgiH := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Unauthenticated, so git meets the 401 on the other host.
		if strings.HasPrefix(r.URL.Path, "/moved.git/") {
			http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != user || p != served.Load().(string) {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		cgiH.ServeHTTP(w, r)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	tokFile := filepath.Join(tmp, "token")
	writeTok := func(s string) {
		if err := os.WriteFile(tokFile, []byte(s+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTok(token)

	g := NewGit(filepath.Join(tmp, "cache"))
	g.AskPass = bin
	app := model.App{Name: "stack", Repo: srv.URL + "/stack.git", Ref: "main", Path: "compose.yaml"}
	ctx := context.Background()
	noLeak := func(err error) {
		t.Helper()
		if err != nil && strings.Contains(err.Error(), token) {
			t.Fatalf("error leaks the token: %v", err)
		}
	}

	_, _, err = g.Load(ctx, app)
	noLeak(err)
	if err == nil || !strings.Contains(err.Error(), "authentication required for "+host) {
		t.Fatalf("no credential: err = %v", err)
	}
	os.RemoveAll(g.checkoutDir(app))

	g.SetCredentials([]gitcred.Cred{{Host: strings.ToUpper(host), Username: user, TokenFile: tokFile}})
	if _, _, err := g.Load(ctx, app); err != nil {
		noLeak(err)
		t.Fatalf("with credential: %v", err)
	}
	cfgData, err := os.ReadFile(filepath.Join(g.checkoutDir(app), ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgData), token) {
		t.Fatalf(".git/config holds the token:\n%s", cfgData)
	}
	if u, _ := url.Parse(app.Repo); u.User != nil {
		t.Fatal("repo URL carries a user")
	}

	// A rotated token is read at the next fetch, without SetCredentials.
	token = "tok-second-5678"
	served.Store(token)
	writeTok(token)
	if _, _, err := g.Load(ctx, app); err != nil {
		noLeak(err)
		t.Fatalf("after rotation: %v", err)
	}

	// A 302 to another host: git asks the askpass for it, which refuses.
	moved := model.App{Name: "moved", Repo: srv.URL + "/moved.git", Ref: "main", Path: "compose.yaml"}
	_, _, err = g.Load(ctx, moved)
	noLeak(err)
	if err == nil {
		t.Fatal("redirected load succeeded")
	}
	otherAuth.Lock()
	for _, h := range otherSeen {
		if h != "" {
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
			if strings.Contains(h, token) || strings.Contains(string(raw), token) {
				t.Fatalf("other host got the token: %q", h)
			}
		}
	}
	if len(otherSeen) == 0 {
		t.Fatal("redirect never reached the other host")
	}
	otherAuth.Unlock()

	// The server moves on; the file still holds the old token.
	writeTok("tok-wrong-0000")
	token = "tok-third-9999"
	served.Store(token)
	_, _, err = g.Load(ctx, app)
	noLeak(err)
	if err == nil || !strings.Contains(err.Error(), "authentication failed for "+host+" as "+user) || strings.Contains(err.Error(), "tok-wrong-0000") {
		t.Fatalf("wrong token: err = %v", err)
	}
}
