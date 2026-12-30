// Package scripts holds the tests of the shell scripts here.
package scripts

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const token = "s3cret_token"

// gitea serves one release of a fake seagull; bad breaks its checksum. Without a
// token it answers as a public repo, with GitHub's spacing in the json.
func gitea(t *testing.T, bad, public bool) *httptest.Server {
	bin := "#!/bin/sh\necho seagull v1.2.3\n"
	name := "seagull-" + runtime.GOOS + "-" + runtime.GOARCH
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(bin)))
	if bad {
		sum = strings.Repeat("0", 64)
	}
	files := map[string]string{
		"/api/v1/repos/lthiagol/seagull/releases/latest":            `{"id":1,"tag_name":"v1.2.3","target_commitish":"main"}`,
		"/lthiagol/seagull/releases/download/v1.2.3/" + name:        bin,
		"/lthiagol/seagull/releases/download/v1.2.3/SHA256SUMS":     "ffff  install.sh\n" + sum + "  " + name + "\n",
		"/lthiagol/seagull/releases/download/v1.2.4-rc1/" + name:    bin,
		"/lthiagol/seagull/releases/download/v1.2.4-rc1/SHA256SUMS": sum + "  " + name + "\n",
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		auth := r.Header.Get("Authorization")
		if auth == "" && public {
			body = strings.ReplaceAll(body, `":"`, `": "`)
		} else if auth != "token "+token {
			ok = false
		}
		if !ok {
			http.NotFound(w, r) // as Gitea answers for a private repo
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestInstallTUI(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	for name, tc := range map[string]struct {
		args  []string
		token string
		bad   bool
		want  string // in the output; "" when it installs
	}{
		"latest":        {[]string{"tui"}, token, false, ""},
		"version":       {[]string{"tui", "-version", "v1.2.4-rc1"}, token, false, ""},
		"public repo":   {[]string{"tui"}, "", false, ""},
		"no token":      {[]string{"tui"}, "", false, "needs SEAGULL_TOKEN"},
		"no release":    {[]string{"tui", "-version", "v9.9.9"}, token, false, "cannot download"},
		"bad version":   {[]string{"tui", "-version", "../x"}, token, false, "not a release"},
		"wrong token":   {[]string{"tui"}, "other", false, "needs SEAGULL_TOKEN"},
		"odd token":     {[]string{"tui"}, "a\"\nurl = x", false, "not an access token"},
		"bad checksum":  {[]string{"tui"}, token, true, "does not match its checksum"},
		"unknown words": {[]string{"tui", "now"}, token, false, "usage:"},
	} {
		s := gitea(t, tc.bad, tc.token == "" && tc.want == "")
		dir := t.TempDir()
		old := filepath.Join(dir, "seagull")
		if err := os.WriteFile(old, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", append([]string{"install.sh"}, tc.args...)...)
		c.Env = append(os.Environ(), "SEAGULL_URL="+s.URL, "SEAGULL_TOKEN="+tc.token, "BINDIR="+dir, "TMPDIR="+t.TempDir())
		out, err := c.CombinedOutput()
		got, _ := os.ReadFile(old)
		if tc.want == "" {
			if err != nil || !strings.HasPrefix(string(got), "#!/bin/sh") {
				t.Errorf("%s: %v, installed %q\n%s", name, err, got, out)
			}
		} else if err == nil || !strings.Contains(string(out), tc.want) || string(got) != "old" {
			t.Errorf("%s: %v, want %q and the old file kept, have %q\n%s", name, err, tc.want, got, out)
		}
		if tc.token != "" && strings.Contains(string(out), tc.token) && tc.token != "other" {
			t.Errorf("%s: the token is in the output:\n%s", name, out)
		}
		if left, _ := os.ReadDir(filepath.Dir(old)); len(left) != 1 {
			t.Errorf("%s: left %v in the bin folder", name, left)
		}
	}
}

// A token without SEAGULL_URL is for another server: it is not sent to GitHub.
func TestInstallKeepsTheTokenFromGitHub(t *testing.T) {
	dir := t.TempDir()
	curl := "#!/bin/sh\necho \"args $*\" >>\"$LOG\"\ncat >>\"$LOG\"\nexit 22\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	c := exec.Command("sh", "install.sh", "tui")
	c.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "LOG=" + log, "SEAGULL_TOKEN=" + token}
	out, err := c.CombinedOutput()
	sent, _ := os.ReadFile(log)
	if err == nil || !strings.Contains(string(sent), "https://api.github.com/repos/lthiagol/seagull/releases/latest") {
		t.Fatalf("%v: curl got %q\n%s", err, sent, out)
	}
	if strings.Contains(string(sent), token) {
		t.Errorf("the token went to GitHub: %s", sent)
	}
}
