package gitcred

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	creds := []Cred{
		{Host: "git.example.com", Username: "a"},
		{Host: "git.example.com:3000", Username: "b"},
		{Host: "127.0.0.1:8080", Username: "c"},
	}
	cases := []struct{ repo, user string }{
		{"https://git.example.com/o/r.git", "a"},
		{"https://GIT.Example.COM/o/r.git", "a"},
		{"https://git.example.com:3000/o/r.git", "b"},
		{"http://127.0.0.1:8080/r.git", "c"},
		{"http://git.example.com/o/r.git", ""},
		{"ssh://git@git.example.com/o/r.git", ""},
		{"git@git.example.com:o/r.git", ""},
		{"https://other.example.com/o/r.git", ""},
		{"https://git.example.com:4000/o/r.git", ""},
	}
	for _, c := range cases {
		got, ok := Match(creds, c.repo)
		if ok != (c.user != "") || got.Username != c.user {
			t.Errorf("Match(%q) = %+v, %v; want user %q", c.repo, got, ok, c.user)
		}
	}
}

func TestEnvHasNoToken(t *testing.T) {
	dir := t.TempDir()
	tf := filepath.Join(dir, "tok")
	if err := os.WriteFile(tf, []byte("tok-xyz"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Env(Cred{Host: "h", Username: "u", TokenFile: tf}, "/bin/askpass")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "tok-xyz") {
		t.Fatalf("env carries the token: %v", env)
	}
	for _, want := range []string{"GIT_ASKPASS=/bin/askpass", "SEAGULL_GIT_ASKPASS=1", "SEAGULL_GIT_USERNAME=u", "SEAGULL_GIT_TOKEN_FILE=" + tf, "SEAGULL_GIT_HOST=h", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0="} {
		if !strings.Contains(joined+"\n", want+"\n") {
			t.Errorf("env lacks %q", want)
		}
	}
}

func TestAskPass(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	open := filepath.Join(dir, "open")
	os.WriteFile(good, []byte(" tok-xyz \n"), 0o600)
	os.WriteFile(open, []byte("tok-xyz"), 0o600)
	os.Chmod(open, 0o644)
	t.Setenv(EnvUsername, "bot")
	t.Setenv(EnvHost, "Git.Example.com:3000")

	cases := []struct {
		prompt, file, out string
		code              int
	}{
		{"Username for 'https://git.example.com:3000': ", good, "bot\n", 0},
		{"Password for 'https://bot@git.example.com:3000': ", good, "tok-xyz\n", 0},
		{"Something else: ", good, "", 1},
		{"Password for 'https://bot@git.example.com:3000': ", open, "", 1},
		{"Password for 'https://bot@evil.example.com': ", good, "", 1},
		{"Password for 'http://bot@git.example.com:3000': ", good, "", 1},
		{"Password for 'https://bot@git.example.com:4000': ", good, "", 1},
		{"Password for 'https://bot@git.example.com:3000: ", good, "", 1},
		{"Password for https://bot@git.example.com:3000: ", good, "", 1},
	}
	for _, c := range cases {
		t.Setenv(EnvTokenFile, c.file)
		var out bytes.Buffer
		if code := AskPass([]string{c.prompt}, &out); code != c.code || out.String() != c.out {
			t.Errorf("AskPass(%q, %s) = %d %q; want %d %q", c.prompt, c.file, code, out.String(), c.code, c.out)
		}
	}
}

func TestAskPassLoopbackHTTP(t *testing.T) {
	tf := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(tf, []byte("tok-xyz"), 0o600)
	t.Setenv(EnvUsername, "bot")
	t.Setenv(EnvTokenFile, tf)
	t.Setenv(EnvHost, "127.0.0.1:8080")
	var out bytes.Buffer
	if code := AskPass([]string{"Password for 'http://bot@127.0.0.1:8080': "}, &out); code != 0 || out.String() != "tok-xyz\n" {
		t.Fatalf("loopback http: %d %q", code, out.String())
	}
}
