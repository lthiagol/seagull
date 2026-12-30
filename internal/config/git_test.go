package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/gitcred"
)

const gitSecret = "s3cr3t-git-token"

func loadGit(t *testing.T, block string) (*Config, error) {
	t.Helper()
	return Load(writeCfg(t, "hosts: []\napps: []\ngit:\n  credentials:\n"+block))
}

func TestGitCredentialsLoad(t *testing.T) {
	tf := tokenFile(t, gitSecret+"\n", 0o600)
	cfg, err := loadGit(t, "    - host: Git.Example.com:3000\n      username: bot\n      token_file: "+tf+"\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []gitcred.Cred{{Host: "Git.Example.com:3000", Username: "bot", TokenFile: tf}}
	if got := cfg.Git.Creds(); !reflect.DeepEqual(got, want) {
		t.Fatalf("creds = %+v, want %+v", got, want)
	}
}

func TestGitCredentialsInvalid(t *testing.T) {
	good := tokenFile(t, gitSecret, 0o600)
	open := tokenFile(t, gitSecret, 0o644)
	empty := tokenFile(t, " \n", 0o600)
	entry := func(host, user, file string) string {
		return "    - host: " + host + "\n      username: " + user + "\n      token_file: " + file + "\n"
	}
	cases := []struct{ name, block, want string }{
		{"scheme", entry("https://git.example.com", "bot", good), "no scheme"},
		{"path", entry("git.example.com/x", "bot", good), "no path"},
		{"no host", entry(`""`, "bot", good), "host is required"},
		{"no user", entry("git.example.com", `""`, good), "username is required"},
		{"dup host", entry("git.example.com", "bot", good) + entry("GIT.example.com", "bot2", good), "duplicate host"},
		{"relative", entry("git.example.com", "bot", "secrets/token"), "absolute path"},
		{"mode 0644", entry("git.example.com", "bot", open), "make it 0600"},
		{"empty", entry("git.example.com", "bot", empty), "is empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadGit(t, c.block)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), gitSecret) {
				t.Fatalf("error leaks the token: %v", err)
			}
		})
	}
}
