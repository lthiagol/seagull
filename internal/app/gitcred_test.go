package app

import (
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/gitcred"
)

func TestControllerSetsGitCredentials(t *testing.T) {
	cred := config.GitCredential{Host: "git.example.com", Username: "bot", TokenFile: "/etc/seagull/secrets/t"}
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Git:   config.Git{Credentials: []config.GitCredential{cred}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	want := []gitcred.Cred{{Host: cred.Host, Username: cred.Username, TokenFile: cred.TokenFile}}
	if got := c.git.Credentials(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after New: %+v, want %+v", got, want)
	}
	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := c.git.Credentials(); len(got) != 0 {
		t.Fatalf("after Reload without git: %+v, want none", got)
	}
}
