package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/atomicfile"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/procgroup"
	"github.com/lthiagol/seagull/internal/source"
)

// git.credentials entries can be listed, saved and removed from seagull. A
// save writes the token to a file under <config dir>/secrets/ (a replace
// keeps the entry's own token_file) and splices the entry into config.yaml.
// The token is never echoed: not in a check, an event, a log line or an
// error. Before it is saved it is tried with git ls-remote on a repo of the
// host, from a temp file next to the token file.

// credTestTimeout bounds the ls-remote of a credential check.
const credTestTimeout = 30 * time.Second

// maxTokenLen caps a token: real ones are far shorter.
const maxTokenLen = 4096

// lsRemoteFunc runs git ls-remote --heads on repo with the extra env and git
// args (before the subcommand). The error carries git's message.
type lsRemoteFunc func(ctx context.Context, repo string, env, args []string) error

func runLsRemote(ctx context.Context, repo string, env, args []string) error {
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), args...), "ls-remote", "--heads", repo)...)
	cmd.Env = append(append(os.Environ(), env...), "GIT_TERMINAL_PROMPT=0")
	procgroup.Detach(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return errors.New(msg)
		}
		return err
	}
	return nil
}

// secretsDir is where seagull writes token files of new entries.
func (c *Controller) secretsDir() string {
	return filepath.Join(filepath.Dir(c.cfgPath), "secrets")
}

// chownToken sets the owner and group of a token temp file. Tests replace it
// to see the call, which an unprivileged run cannot make for another owner.
var chownToken = os.Chown

// realPath is p cleaned with its symlinks resolved; for a file that does not
// exist yet, its directory's.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if d, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(d, filepath.Base(p))
	}
	return p
}

// tokenTarget is the token file a save of host writes, and the entry it
// replaces. A replace writes the file its token_file points at (symlinks
// resolved); a new entry the literal default path, never through a link.
func (c *Controller) tokenTarget(host string) (string, gitcred.Cred, bool) {
	old, replaces := c.findCred(host)
	if replaces {
		return realPath(old.TokenFile), old, true
	}
	return filepath.Join(c.secretsDir(), tokenName(host)), old, false
}

// notRegular says whether something other than a regular file sits at path:
// a new entry would write through a symlink or onto a dir or device.
func notRegular(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && !fi.Mode().IsRegular()
}

// credScrub masks the token in an error, keeping what it wraps for errors.Is.
type credScrub struct {
	msg string
	err error
}

func (e *credScrub) Error() string { return e.msg }
func (e *credScrub) Unwrap() error { return e.err }

// scrubCred masks token in every text of chk and in err: the one scrub at
// the exported boundary, whatever a config or git error quoted.
func scrubCred(chk model.CredCheck, err error, token string) (model.CredCheck, error) {
	if len(token) < minSecretLen {
		return chk, err
	}
	sc := func(l []string) {
		for i, v := range l {
			l[i] = maskToken(v, token)
		}
	}
	sc(chk.Problems)
	sc(chk.Notes)
	chk.TestedRepo = maskToken(chk.TestedRepo, token)
	if err != nil {
		if msg := maskToken(err.Error(), token); msg != err.Error() {
			err = &credScrub{msg: msg, err: err}
		}
	}
	return chk, err
}

// maskToken masks token in text: the whole token, and the cut-off form
// yaml.v3 prints for a long scalar (`tok_Zq8...`). Shorter leading pieces are
// left alone: tokens often start with a public prefix (github_pat_, glpat-)
// that ordinary text such as a host name shares.
func maskToken(text, token string) string {
	text = strings.ReplaceAll(text, token, redacted)
	if len(token) > 7 {
		text = strings.ReplaceAll(text, token[:7]+"...", redacted)
	}
	return text
}

// tokenOwner is another entry than host whose token_file is path, both
// compared with symlinks resolved.
func (c *Controller) tokenOwner(host, path string) (string, bool) {
	path = realPath(path)
	for _, cr := range c.git.Credentials() {
		if !strings.EqualFold(cr.Host, host) && realPath(cr.TokenFile) == path {
			return cr.Host, true
		}
	}
	return "", false
}

// tokenName is the token file name of host: lowercased, ":" as "_".
func tokenName(host string) string {
	return strings.ReplaceAll(strings.ToLower(host), ":", "_") + ".token"
}

// findCred is the current entry of host, case ignored.
func (c *Controller) findCred(host string) (gitcred.Cred, bool) {
	for _, cr := range c.git.Credentials() {
		if strings.EqualFold(cr.Host, host) {
			return cr, true
		}
	}
	return gitcred.Cred{}, false
}

// credUsers are the config apps whose repo is on cred's host.
func (c *Controller) credUsers(cred gitcred.Cred) []string {
	c.mu.Lock()
	apps := c.cfgApps
	c.mu.Unlock()
	var out []string
	for _, a := range apps {
		if _, ok := gitcred.Match([]gitcred.Cred{cred}, a.Repo); ok {
			out = append(out, a.Name)
		}
	}
	return out
}

// Credentials lists the git.credentials in effect, with the apps using each.
func (c *Controller) Credentials() []model.Credential {
	var out []model.Credential
	for _, cr := range c.git.Credentials() {
		out = append(out, model.Credential{Host: cr.Host, Username: cr.Username, TokenFile: cr.TokenFile, UsedBy: c.credUsers(cr)})
	}
	return out
}

// CheckCredential checks spec and tries its token with git ls-remote. An
// error means the check could not run; problems are in the result.
func (c *Controller) CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	if c.cfgPath == "" {
		return model.CredCheck{}, model.ErrNoConfigFile
	}
	chk, _, err := c.checkCred(ctx, spec, false)
	return scrubCred(chk, err, spec.Token)
}

// checkCred is CheckCredential. With keep, a good token is left in a temp
// file next to the token file, whose path is returned for the save to rename.
func (c *Controller) checkCred(ctx context.Context, spec model.CredSpec, keep bool) (model.CredCheck, string, error) {
	var chk model.CredCheck
	problem := func(format string, args ...any) {
		chk.Problems = append(chk.Problems, fmt.Sprintf(format, args...))
	}
	if err := config.CheckCredentialHost(spec.Host); err != nil {
		problem("%v", err)
	}
	if strings.TrimSpace(spec.Username) == "" {
		problem("username is required")
	}
	switch {
	case spec.Token == "":
		problem("token is required")
	case strings.ContainsAny(spec.Token, " \t\r\n"):
		problem("the token must be one line without spaces")
	case len(spec.Token) > maxTokenLen:
		problem("the token is longer than %d bytes", maxTokenLen)
	}
	if len(chk.Problems) > 0 {
		return chk, "", nil
	}
	target, _, replaces := c.tokenTarget(spec.Host)
	chk.Replaces = replaces
	if !replaces && notRegular(target) {
		problem("%s exists and is not a regular file: remove it first", target)
		return chk, "", nil
	}
	// Writing a file another entry names would swap that entry's token.
	if other, ok := c.tokenOwner(spec.Host, target); ok {
		problem("token file %s is also the token_file of %s", realPath(target), other)
		return chk, "", nil
	}
	probe := gitcred.Cred{Host: spec.Host, Username: spec.Username}
	repo := spec.TestRepo
	if repo != "" {
		if _, ok := gitcred.Match([]gitcred.Cred{probe}, repo); !ok {
			problem("test repo %s is not an https URL on %s", source.RedactURL(repo), spec.Host)
			return chk, "", nil
		}
		// git would use the URL's user and password, not the token.
		if u, err := url.Parse(repo); err == nil && u.User != nil {
			problem("test repo must not carry a user name or password")
			return chk, "", nil
		}
	} else {
		c.mu.Lock()
		for _, a := range c.cfgApps {
			// A URL with a user name or password would test those, not the token.
			if u, err := url.Parse(a.Repo); err != nil || u.User != nil {
				continue
			}
			if _, ok := gitcred.Match([]gitcred.Cred{probe}, a.Repo); ok {
				repo = a.Repo
				break
			}
		}
		c.mu.Unlock()
		if repo == "" {
			problem("give a repo URL on %s to test the token", spec.Host)
			return chk, "", nil
		}
	}
	chk.TestedRepo = source.RedactURL(repo)
	dir := filepath.Dir(target)
	if !replaces {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return chk, "", fmt.Errorf("token dir: %w", err)
		}
	}
	tmp, err := writeTokenTemp(dir, spec.Token)
	if err != nil {
		return chk, "", err
	}
	kept := false
	defer func() {
		if !kept {
			os.Remove(tmp)
		}
	}()
	probe.TokenFile = tmp
	run := c.lsRemote
	if run == nil {
		run = runLsRemote
	}
	// git asks for a password only after a 401: on a repo readable without
	// one, any token passes. Say so; the credentialed run still goes.
	actx, acancel := context.WithTimeout(ctx, credTestTimeout)
	err = run(actx, repo, []string{"GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_TERMINAL_PROMPT=0"},
		[]string{"-c", "credential.helper=", "-c", "core.askPass="})
	acancel()
	if err == nil {
		chk.Notes = append(chk.Notes, fmt.Sprintf("%s is readable without a token, so the token was not tested", source.RedactURL(repo)))
	}
	tctx, cancel := context.WithTimeout(ctx, credTestTimeout)
	defer cancel()
	if err := run(tctx, repo, gitcred.Env(probe, c.git.AskPass), []string{"-c", "credential.helper="}); err != nil {
		// git does not echo the token, but its message must never carry it.
		msg := strings.ReplaceAll(err.Error(), spec.Token, redacted)
		msg = strings.ReplaceAll(msg, repo, source.RedactURL(repo))
		if _, auth := source.AuthHint(repo, probe, true, msg); auth {
			problem("authentication failed for %s as %s: the token was refused", spec.Host, spec.Username)
		} else {
			problem("test repo %s: %s", source.RedactURL(repo), msg)
		}
		return chk, "", nil
	}
	chk.OK = true
	if keep {
		kept = true
		return chk, tmp, nil
	}
	return chk, "", nil
}

// writeTokenTemp writes token and a newline to a new 0600 file in dir.
func writeTokenTemp(dir, token string) (string, error) {
	f, err := os.CreateTemp(dir, ".token-*.tmp")
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	name := f.Name()
	if err := atomicfile.Fill(f, []byte(token+"\n"), 0o600, nil); err != nil {
		os.Remove(name)
		return "", fmt.Errorf("token file: %w", err)
	}
	return name, nil
}

// keepOwner gives the temp file tmp the owner and group of the token file it
// replaces, as far as it may (atomicfile.KeepOwner).
func keepOwner(tmp string, fi os.FileInfo) error {
	return atomicfile.KeepOwner(fi, func(uid, gid int) error { return chownToken(tmp, uid, gid) })
}

// SaveCredential checks spec again and, when it passes, writes the token
// file and the config entry, then reloads. A failed check is
// model.ErrCredRefused with the check, and nothing is written.
func (c *Controller) SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	chk, err := c.saveCredential(ctx, spec)
	return scrubCred(chk, err, spec.Token)
}

func (c *Controller) saveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	if c.cfgPath == "" {
		return model.CredCheck{}, model.ErrNoConfigFile
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	chk, tmp, err := c.checkCred(ctx, spec, true)
	if err != nil {
		return chk, err
	}
	if !chk.OK {
		return chk, fmt.Errorf("%w: %s", model.ErrCredRefused, strings.Join(chk.Problems, "; "))
	}
	path, old, replaces := c.tokenTarget(spec.Host)
	if !replaces && notRegular(path) {
		os.Remove(tmp)
		return chk, fmt.Errorf("%w: %s exists and is not a regular file: remove it first", model.ErrCredRefused, path)
	}
	fi, statErr := os.Stat(path)
	fresh := errors.Is(statErr, os.ErrNotExist)
	// Only a replace copies the owner: a leftover file nobody names is not
	// the service's to inherit from.
	if statErr == nil && replaces {
		if err := keepOwner(tmp, fi); err != nil {
			os.Remove(tmp)
			return chk, fmt.Errorf("token file: %w", err)
		}
	}
	entryFile := path
	if replaces {
		entryFile = old.TokenFile
	}
	if err := atomicfile.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return chk, fmt.Errorf("token file: %w", err)
	}
	var cfgErr error
	changed := true
	switch {
	case !replaces:
		cfgErr = config.AddCredential(c.cfgPath, config.GitCredential{Host: spec.Host, Username: spec.Username, TokenFile: entryFile})
	case old.Username != spec.Username:
		cfgErr = config.SetCredentialUser(c.cfgPath, spec.Host, spec.Username)
	default:
		// Same entry, new token: the askpass reads the file at each call.
		changed = false
	}
	if cfgErr != nil {
		// A new token file no entry names goes. On a replace the old token
		// is already overwritten: the entry still names the file, and the
		// token in it passed the check.
		if fresh {
			os.Remove(path)
		}
		return chk, cfgErr
	}
	if changed {
		c.cfgReload()
		if cur, ok := c.findCred(spec.Host); !ok || cur.Username != spec.Username {
			return chk, fmt.Errorf("the credential for %s was written to %s but the reload did not pick it up: %s",
				spec.Host, c.cfgPath, c.reloadError())
		}
	}
	c.appendEvent(model.Event{Time: time.Now(), Action: "credential", Result: "ok",
		Summary: fmt.Sprintf("saved credential for %s (user %s)", spec.Host, spec.Username), By: model.ByRequest})
	return chk, nil
}

// RemoveCredential deletes host's entry from the config file and reloads.
// confirm must be the host. It is refused while a config app's repo is on
// the host. The token file is deleted only when it lies in the secrets dir
// seagull writes to; a token_file elsewhere was put there by hand and stays.
func (c *Controller) RemoveCredential(host, confirm string) error {
	if c.cfgPath == "" {
		return model.ErrNoConfigFile
	}
	if confirm != host {
		return draft.Invalid("type the host to remove its credential")
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	cred, ok := c.findCred(host)
	if !ok {
		return draft.Invalid("no credential for %s", host)
	}
	if users := c.credUsers(cred); len(users) > 0 {
		return draft.Invalid("the credential for %s is used by %s: remove those apps first", host, strings.Join(users, ", "))
	}
	if err := config.RemoveCredential(c.cfgPath, cred.Host); err != nil {
		return err
	}
	c.cfgReload()
	if _, still := c.findCred(host); still {
		return fmt.Errorf("the credential for %s was removed from %s but the reload did not apply it: %s", host, c.cfgPath, c.reloadError())
	}
	// A file another entry still names stays: deleting it would leave a
	// config that does not load.
	if filepath.Dir(realPath(cred.TokenFile)) == realPath(c.secretsDir()) {
		if _, shared := c.tokenOwner(cred.Host, realPath(cred.TokenFile)); !shared {
			os.Remove(cred.TokenFile)
		}
	}
	c.appendEvent(model.Event{Time: time.Now(), Action: "credential", Result: "ok",
		Summary: "removed credential for " + host, By: model.ByRequest})
	return nil
}
