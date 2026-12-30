// Package gitcred gives git the credentials of private https repos without
// the token ever touching a URL, a checkout or the environment: git asks the
// seagull binary itself (as GIT_ASKPASS), which reads the token file then.
package gitcred

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// Cred is one git.credentials entry. The token stays in TokenFile: it is
// read at each git call, so a new token needs no reload.
type Cred struct {
	Host      string // host[:port], as in the repo URL
	Username  string
	TokenFile string
}

// Env names set for the askpass process.
const (
	EnvAskPass   = "SEAGULL_GIT_ASKPASS"
	EnvUsername  = "SEAGULL_GIT_USERNAME"
	EnvTokenFile = "SEAGULL_GIT_TOKEN_FILE"
	EnvHost      = "SEAGULL_GIT_HOST"
)

// Match returns the credential for repo: an https URL (http for a loopback
// host, for tests) whose host[:port] equals a Cred.Host, case ignored.
// scp-like and ssh:// URLs never match.
func Match(creds []Cred, repo string) (Cred, bool) {
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" {
		return Cred{}, false
	}
	if !schemeOK(u) {
		return Cred{}, false
	}
	for _, c := range creds {
		if strings.EqualFold(c.Host, u.Host) {
			return c, true
		}
	}
	return Cred{}, false
}

// schemeOK accepts https, and http for a loopback host only.
func schemeOK(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		switch u.Hostname() {
		case "127.0.0.1", "localhost", "::1":
			return true
		}
	}
	return false
}

// Env is the extra environment of a git process using c. The empty
// credential.helper resets the user's helper list, so git asks the askpass
// and never stores the token in a credential store. The token is not in it.
func Env(c Cred, askpass string) []string {
	return []string{
		"GIT_ASKPASS=" + askpass,
		EnvAskPass + "=1",
		EnvUsername + "=" + c.Username,
		EnvTokenFile + "=" + c.TokenFile,
		EnvHost + "=" + c.Host,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=",
	}
}

// AskPass answers git's prompt (args[0]): the username for "Username…", the
// token for "Password…". Errors go to stderr, naming the file but never its
// content; the exit code is then 1.
func AskPass(args []string, stdout io.Writer) int {
	prompt := ""
	if len(args) > 0 {
		prompt = args[0]
	}
	// A redirect makes git ask for another host: answer only for ours.
	if where, ok := promptHost(prompt); !ok {
		fmt.Fprintf(os.Stderr, "seagull askpass: refusing prompt for %s\n", where)
		return 1
	}
	switch {
	case strings.HasPrefix(prompt, "Username"):
		user := os.Getenv(EnvUsername)
		if user == "" {
			fmt.Fprintln(os.Stderr, "seagull askpass: no username set")
			return 1
		}
		fmt.Fprintln(stdout, user)
		return 0
	case strings.HasPrefix(prompt, "Password"):
		tok, err := ReadTokenFile(os.Getenv(EnvTokenFile))
		if err != nil {
			fmt.Fprintln(os.Stderr, "seagull askpass:", err)
			return 1
		}
		fmt.Fprintln(stdout, tok)
		return 0
	}
	fmt.Fprintln(os.Stderr, "seagull askpass: unexpected prompt")
	return 1
}

// promptHost checks the URL quoted in git's prompt ("Username for
// 'https://host': ", "Password for 'https://user@host': ") against
// SEAGULL_GIT_HOST, with Match's scheme rule. It returns scheme://host for
// the refusal message (no path, no user).
func promptHost(prompt string) (string, bool) {
	i, j := strings.IndexByte(prompt, '\''), strings.LastIndexByte(prompt, '\'')
	if i < 0 || j <= i {
		return "an unknown URL", false
	}
	u, err := url.Parse(prompt[i+1 : j])
	if err != nil || u.Host == "" {
		return "an unknown URL", false
	}
	where := u.Scheme + "://" + u.Host
	want := os.Getenv(EnvHost)
	return where, want != "" && schemeOK(u) && strings.EqualFold(u.Host, want)
}

// ReadTokenFile returns the trimmed token in path. The file must be regular,
// not accessible to group or others, and non-empty. Errors name the file,
// never its content.
func ReadTokenFile(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("token_file %s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("token_file %s is accessible to group or others (mode %04o); make it 0600", path, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("token_file %s is empty", path)
	}
	return tok, nil
}
