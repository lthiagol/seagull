package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lthiagol/seagull/internal/gitcred"
)

// Git is the git: block.
type Git struct {
	Credentials []GitCredential `yaml:"credentials"`
}

// GitCredential is a username and token file for private https repos on one
// host. Load only validates the token file: the token is read at each git
// call (gitcred.AskPass), so it is never kept in the config.
type GitCredential struct {
	Host      string `yaml:"host"` // host[:port], no scheme, no path
	Username  string `yaml:"username"`
	TokenFile string `yaml:"token_file"`
}

// Creds converts the block for the git source.
func (g Git) Creds() []gitcred.Cred {
	out := make([]gitcred.Cred, 0, len(g.Credentials))
	for _, c := range g.Credentials {
		out = append(out, gitcred.Cred{Host: c.Host, Username: c.Username, TokenFile: c.TokenFile})
	}
	return out
}

// check validates the block. Errors never carry the token.
func (g Git) check() error {
	seen := map[string]bool{}
	for i, c := range g.Credentials {
		if err := c.check(); err != nil {
			return fmt.Errorf("git.credentials[%d]: %w", i, err)
		}
		h := strings.ToLower(c.Host)
		if seen[h] {
			return fmt.Errorf("git.credentials: duplicate host %q", c.Host)
		}
		seen[h] = true
	}
	return nil
}

// CheckCredentialHost validates the host of a git.credentials entry.
func CheckCredentialHost(host string) error {
	switch {
	case strings.TrimSpace(host) == "":
		return errors.New("host is required")
	case strings.Contains(host, "://"):
		return fmt.Errorf("host %q: no scheme (want host[:port])", host)
	case strings.Contains(host, "/"):
		return fmt.Errorf("host %q: no path (want host[:port])", host)
	}
	return nil
}

func (c GitCredential) check() error {
	if err := CheckCredentialHost(c.Host); err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(c.Username) == "":
		return errors.New("username is required")
	case !filepath.IsAbs(c.TokenFile):
		return fmt.Errorf("token_file %q must be an absolute path", c.TokenFile)
	}
	_, err := readTokenFile(c.TokenFile)
	return err
}
