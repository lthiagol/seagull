package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/lthiagol/seagull/internal/gitcred"
)

// Notify holds the outbound notification channels. A channel is off unless
// its block is in the config.
type Notify struct {
	Ntfy *Ntfy `yaml:"ntfy"`
}

// Ntfy is the ntfy channel: ntfy.sh or a self-hosted server.
type Ntfy struct {
	Server    string   `yaml:"server"`     // base URL: https://, or http:// for localhost only
	Topic     string   `yaml:"topic"`      // required
	TokenFile string   `yaml:"token_file"` // optional: file holding the bearer token
	Events    []string `yaml:"events"`     // drift, failed, healed, update (default: all four)
	// Token is the content of TokenFile, read by Load. It is not part of the
	// YAML, and it prints redacted.
	Token Secret `yaml:"-"`
}

// Secret is a string that prints as [redacted] in every fmt verb, in JSON and
// in text marshalling, so a logged config cannot leak it. Reveal returns the
// value, for the one caller that sends it.
type Secret string

const redacted = "[redacted]"

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// Reveal returns the secret's value.
func (s Secret) Reveal() string { return string(s) }

// NtfyEvents are the event names the ntfy channel accepts.
var NtfyEvents = []string{"drift", "failed", "healed", "update"}

// resolve checks the block, fills the defaults and reads the token file.
func (n *Ntfy) resolve() error {
	if strings.TrimSpace(n.Server) == "" {
		return errors.New("server is required")
	}
	if n.Topic == "" {
		return errors.New("topic is required")
	}
	if err := checkNtfyServer(n.Server); err != nil {
		return err
	}
	if len(n.Events) == 0 {
		n.Events = slices.Clone(NtfyEvents)
	}
	for _, e := range n.Events {
		if !slices.Contains(NtfyEvents, e) {
			return fmt.Errorf("unknown event %q (want drift, failed, healed or update)", e)
		}
	}
	if n.TokenFile != "" {
		tok, err := readTokenFile(n.TokenFile)
		if err != nil {
			return err
		}
		n.Token = Secret(tok)
	}
	return nil
}

// checkNtfyServer accepts an https URL, or http for a loopback host (tests).
// The errors never echo the URL: it may hold credentials.
func checkNtfyServer(server string) error {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return errors.New("server is not a valid URL (want https://host[/path])")
	}
	if u.User != nil {
		return errors.New("server must not carry credentials (use token_file)")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("server must not have a query or fragment")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return nil
		}
	}
	return errors.New("server must be https:// (http:// only for localhost)")
}

// readTokenFile reads a token file with the checks shared with git
// credentials (gitcred.ReadTokenFile).
func readTokenFile(path string) (string, error) { return gitcred.ReadTokenFile(path) }
