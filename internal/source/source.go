// Package source provides desired-state sources. Git is the production
// source; Static backs the test suite.
package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/gitlocal"
	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/procgroup"
	"github.com/lthiagol/seagull/internal/sync"
)

// Static serves fixed compose content, writing it to disk so runtimes that
// need a file (docker) can apply it. Test suite workhorse.
type Static struct {
	Dir        string
	Content    string
	SecretEnv  string            // if set, written as the compose dir's .env (interpolation source)
	ExtraFiles map[string]string // relative path -> content, written on every Load (bind-mount fixtures)
}

func (s *Static) Load(_ context.Context, app model.App) (*model.ComposeProject, string, error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return nil, "", err
	}
	for rel, content := range s.ExtraFiles {
		full := filepath.Join(s.Dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, "", err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return nil, "", err
		}
	}
	if s.SecretEnv != "" {
		if err := os.WriteFile(filepath.Join(s.Dir, ".env"), []byte(s.SecretEnv), 0o600); err != nil {
			return nil, "", err
		}
	}
	path := filepath.Join(s.Dir, app.Name+".compose.yml")
	if err := os.WriteFile(path, []byte(s.Content), 0o644); err != nil {
		return nil, "", err
	}
	proj, err := manifest.ParseComposeFile(path, app.Name)
	if err != nil {
		return nil, "", err
	}
	return proj, path, nil
}

var _ sync.Source = (*Static)(nil)

// Git clones/pulls the app's repo into a cache dir and reads the compose
// file from it. It shells out to git (no extra deps) and serializes
// operations per cache key: different apps hit different locks, so one slow
// remote cannot stall everyone else's reconciles.
type Git struct {
	CacheDir string
	Timeout  time.Duration
	// AskPass is the GIT_ASKPASS program for credentialed repos: the seagull
	// binary itself (see gitcred.AskPass).
	AskPass string

	creds atomic.Pointer[[]gitcred.Cred]

	metaMu  stdsync.Mutex
	locks   map[string]*keyLock // per checkout dir, while a caller holds or waits for it
	origins map[string]string   // checkout dir -> the origin URL its last set-url or clone left (see ensureRepo)
	commits map[string]string   // checkout dir -> the commit its last clone or fetch ended at (see ensureRepo)
	edits   map[string][]string // checkout dir -> the edited files that were reset and that no load has returned yet
}

// keyLock is one checkout's lock and how many callers hold or wait for it.
// The entry goes when the last one is gone, so locks follow the checkouts in
// use, not every app that ever synced.
type keyLock struct {
	mu   stdsync.Mutex
	refs int
}

func NewGit(cacheDir string) *Git {
	exe, _ := os.Executable()
	return &Git{CacheDir: cacheDir, Timeout: 2 * time.Minute, AskPass: exe, locks: map[string]*keyLock{}, origins: map[string]string{}}
}

// SetCredentials replaces the https credentials (git.credentials). Safe to
// call while loads run; the next git call uses them.
func (g *Git) SetCredentials(creds []gitcred.Cred) {
	c := append([]gitcred.Cred(nil), creds...)
	g.creds.Store(&c)
}

// Credentials returns a copy of the current credentials.
func (g *Git) Credentials() []gitcred.Cred {
	if p := g.creds.Load(); p != nil {
		return append([]gitcred.Cred(nil), *p...)
	}
	return nil
}

// gitEnv is the environment of a git call for app: never a terminal prompt,
// messages in English (they are matched, see userFixable), plus the askpass
// setup when the repo's host has a credential.
func (g *Git) gitEnv(app model.App) (env []string, cred gitcred.Cred, ok bool) {
	env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if p := g.creds.Load(); p != nil {
		if cred, ok = gitcred.Match(*p, app.Repo); ok {
			env = append(env, gitcred.Env(cred, g.AskPass)...)
		}
	}
	return env, cred, ok
}

// CredFor is the credential plumbing of a remote git call to repo outside
// the sync path (draft publish): the askpass env and the git args that reset
// the helper list, both empty when no credential matches repo's host.
func (g *Git) CredFor(repo string) (env, args []string, cred gitcred.Cred, ok bool) {
	if p := g.creds.Load(); p != nil {
		if cred, ok = gitcred.Match(*p, repo); ok {
			// -c on the command line: the GIT_CONFIG_* env needs git >= 2.31.
			return gitcred.Env(cred, g.AskPass), []string{"-c", "credential.helper="}, cred, true
		}
	}
	return nil, nil, gitcred.Cred{}, false
}

// AuthHint is the message for a git error text msg on repo when git was
// refused for lack of (or with a wrong) credential; ok is false otherwise.
// Sync and publish say the same thing.
func AuthHint(repo string, cred gitcred.Cred, hasCred bool, msg string) (string, bool) {
	if !authFailure(msg) {
		return "", false
	}
	host := RedactURL(repo)
	if u, err := url.Parse(repo); err == nil && u.Host != "" {
		host = u.Host
	}
	if hasCred {
		return fmt.Sprintf("authentication failed for %s as %s: check the token in %s", host, cred.Username, cred.TokenFile), true
	}
	return fmt.Sprintf("authentication required for %s: add a git.credentials entry for it (see deploy/systemd/README.md, \"Private repos over https\")", host), true
}

// fetchError wraps a failed clone or fetch, with a hint when git was refused
// for lack of (or with a wrong) credential.
func fetchError(app model.App, msg string, cred gitcred.Cred, hasCred bool) *FetchError {
	msg = scrub(msg, app.Repo)
	unreachable := !userFixable(msg)
	if hint, ok := AuthHint(app.Repo, cred, hasCred, msg); ok {
		msg = hint
	}
	return &FetchError{Repo: RedactURL(app.Repo), Err: errors.New(msg), Unreachable: unreachable}
}

// userFixable reports a git failure the user must fix (credentials, a ref or
// repo that does not exist) or a locked checkout, rather than a remote that
// could not be reached.
func userFixable(out string) bool {
	if authFailure(out) {
		return true
	}
	for _, s := range []string{"couldn't find remote ref", "not found in upstream", "Repository not found", "returned error: 404", "HTTP 404",
		// ssh: a key or host key the user must fix, and forge refusals.
		"Permission denied (publickey", "Host key verification failed", "ERROR: Permission to", "you don't have permission to view it",
		// A lock file in the checkout: the remote is fine. The start of the
		// message may be cut off (see tail), so its end counts too.
		"Unable to create '", "Another git process seems to be running", "may have crashed in this repository"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	// fatal: repository 'https://host/o/r.git/' not found
	return repoNotFoundRe().MatchString(out)
}

var repoNotFoundRe = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`repository '[^']*' not found`) })

func authFailure(out string) bool {
	for _, s := range []string{"could not read Username", "terminal prompts disabled", "Authentication failed", "HTTP 401", "HTTP 403", "error: 401", "error: 403"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

// lockFor returns the per-key mutex for a cache dir and counts the caller
// against it: the caller calls unlockFor once it is done with the key.
func (g *Git) lockFor(key string) *stdsync.Mutex {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	if g.locks == nil {
		g.locks = map[string]*keyLock{}
	}
	e := g.locks[key]
	if e == nil {
		e = &keyLock{}
		g.locks[key] = e
	}
	e.refs++
	return &e.mu
}

// unlockFor gives back the count lockFor took for key, and drops the key's
// lock once nobody holds or waits for it.
func (g *Git) unlockFor(key string) {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	if e := g.locks[key]; e != nil {
		if e.refs--; e.refs == 0 {
			delete(g.locks, key)
		}
	}
}

// originIs reports whether the checkout's origin was last set to url by this
// process: then set-url is skipped. Urls carry no credentials (those go
// through askpass), so the memo holds none.
func (g *Git) originIs(dir, url string) bool {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	return g.origins[dir] == url
}

func (g *Git) setOrigin(dir, url string) {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	if g.origins == nil {
		g.origins = map[string]string{}
	}
	g.origins[dir] = url
	delete(g.commits, dir) // it was the old origin's
}

// fetchedCommit is the commit the checkout's last clone or fetch ended at, ""
// when this process has not fetched it.
func (g *Git) fetchedCommit(dir string) string {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	return g.commits[dir]
}

// noteFetched records the commit a clone or fetch just left the checkout at.
// One that cannot be read is not recorded: the next load fetches.
func (g *Git) noteFetched(ctx context.Context, dir string) {
	rev, ok := headCommit(dir)
	if !ok {
		out, err := gitOutput(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
		rev, ok = strings.TrimSpace(string(out)), err == nil
	}
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	if !ok {
		delete(g.commits, dir)
		return
	}
	if g.commits == nil {
		g.commits = map[string]string{}
	}
	g.commits[dir] = rev
}

// keepEdits adds the files edited in the checkout to those kept for the next
// load that succeeds: the reset that follows leaves no other trace of them.
func (g *Git) keepEdits(dir string, edits []string) {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	if g.edits == nil {
		g.edits = map[string][]string{}
	}
	for _, e := range edits {
		if !slices.Contains(g.edits[dir], e) {
			g.edits[dir] = append(g.edits[dir], e)
		}
	}
}

// takeEdits returns the kept edits of the checkout and forgets them.
func (g *Git) takeEdits(dir string) []string {
	g.metaMu.Lock()
	defer g.metaMu.Unlock()
	edits := g.edits[dir]
	delete(g.edits, dir)
	return edits
}

func (g *Git) Load(ctx context.Context, app model.App) (*model.ComposeProject, string, error) {
	if app.Repo == "" {
		return nil, "", fmt.Errorf("app %q has no repo configured", app.Name)
	}
	if err := validateGitInput(app); err != nil {
		return nil, "", err
	}
	dir, _, err := g.ensureRepo(ctx, app, true)
	if err != nil {
		return nil, "", err
	}
	return g.parseReset(app, dir)
}

// LoadFetched is Load from the last fetched commit: no network, but the
// checkout is still reset to that commit and files edited in it are reported,
// as Load does. An app with no checkout yet, or with one whose origin is not
// its repo, gets the full Load. fetched reports that git was asked, also when
// that failed.
func (g *Git) LoadFetched(ctx context.Context, app model.App) (proj *model.ComposeProject, path string, fetched bool, err error) {
	if app.Repo == "" {
		return nil, "", false, fmt.Errorf("app %q has no repo configured", app.Name)
	}
	if err := validateGitInput(app); err != nil {
		return nil, "", false, err
	}
	dir, fetched, err := g.ensureRepo(ctx, app, false)
	if err != nil {
		return nil, "", fetched, err
	}
	proj, path, err = g.parseReset(app, dir)
	return proj, path, fetched, err
}

// ErrNoCheckout is LoadExisting's error for an app with no checkout yet.
var ErrNoCheckout = errors.New("no checkout yet: sync the app first")

// LoadExisting is Load from the app's current checkout, with no fetch and
// no reset: lifecycle actions work while the remote is down, act on the
// checkout as the last pass left it, and leave edited tracked files (and so
// their "edited on disk" report on the next reconcile) alone. No checkout is ErrNoCheckout.
func (g *Git) LoadExisting(_ context.Context, app model.App) (*model.ComposeProject, string, error) {
	if app.Repo == "" {
		return nil, "", fmt.Errorf("app %q has no repo configured", app.Name)
	}
	dir := g.checkoutDir(app)
	// Hold the key's lock so a concurrent reset cannot rewrite the files
	// mid-parse.
	lk := g.lockFor(dir)
	defer g.unlockFor(dir)
	lk.Lock()
	defer lk.Unlock()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if os.IsNotExist(err) {
			return nil, "", ErrNoCheckout
		}
		return nil, "", err
	}
	return g.parseCheckout(app, dir)
}

// parseReset is parseCheckout after ensureRepo, with the edited files that were
// reset since the last load that got this far.
func (g *Git) parseReset(app model.App, dir string) (*model.ComposeProject, string, error) {
	proj, path, err := g.parseCheckout(app, dir)
	if err != nil {
		return nil, "", err
	}
	proj.LocalEdits = g.takeEdits(dir)
	return proj, path, nil
}

// parseCheckout injects the secret env and parses the compose file in dir.
func (g *Git) parseCheckout(app model.App, dir string) (*model.ComposeProject, string, error) {
	path := filepath.Join(dir, app.Path)
	if app.SecretEnv != "" {
		if err := injectSecretEnv(app, dir); err != nil {
			return nil, "", fmt.Errorf("inject secret env for %s: %w", app.Name, err)
		}
	}
	// NOTE: the compose parse happens after the per-key lock is released.
	// Safe today because the cache key includes the app name and the
	// controller serializes per app — a second Load caller for the same key
	// would race the reset --hard in ensureRepo.
	proj, err := manifest.ParseComposeFile(path, app.Name)
	if err != nil {
		return nil, "", err
	}
	return proj, path, nil
}

// validateGitInput rejects repo URLs and refs that git would parse as
// options (values starting with "-"), not as arguments.
func validateGitInput(app model.App) error {
	if strings.HasPrefix(app.Repo, "-") {
		return fmt.Errorf("app %q: repo %q looks like a git option", app.Name, RedactURL(app.Repo))
	}
	if strings.HasPrefix(app.Ref, "-") {
		return fmt.Errorf("app %q: ref %q looks like a git option", app.Name, app.Ref)
	}
	return nil
}

// injectedEnv is where the app's secret env goes: .env in the compose file's
// folder, with that folder's symlinks resolved. A folder outside the checkout
// at dir is an error: the repo decides where a link points, and it must not
// choose which file on this machine gets the secrets.
func injectedEnv(app model.App, dir string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(filepath.Join(dir, app.Path)))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, folder)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("the folder of %s is outside the checkout", app.Path)
	}
	return filepath.Join(dir, rel, ".env"), nil
}

// injectSecretEnv puts the app's secretEnv file at injectedEnv, mode 0600. It
// is written next to it and renamed over it: a .env the repo tracks, maybe as
// a symlink or readable by all, is replaced and never written through. One
// that is already right is left alone.
func injectSecretEnv(app model.App, dir string) error {
	data, err := os.ReadFile(expandPath(app.SecretEnv))
	if err != nil {
		return err
	}
	dst, err := injectedEnv(app, dir)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(dst); err == nil && fi.Mode() == 0o600 {
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
			return nil
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".env.tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// expandPath resolves a leading ~ to the user's home directory.
func expandPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// ExpandPath expands a leading ~ in a secretEnv (or other config) path.
func ExpandPath(p string) string { return expandPath(p) }

// checkoutDir is the app's checkout (see ensureRepo for the key). A preview
// (its Project is set; config apps never have one) is keyed by its name alone,
// so a change of its source repo re-points the same checkout, and removal
// finds it.
func (g *Git) checkoutDir(app model.App) string {
	id := app.Repo + "\x00" + app.Ref + "\x00" + app.Name
	if app.Project != "" {
		id = "preview\x00" + app.Name
	}
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(g.CacheDir, hex.EncodeToString(sum[:12]))
}

// CheckoutKey is the name of the app's checkout under CacheDir. A preview
// records it, so its checkout can be removed after its config app is gone.
func (g *Git) CheckoutKey(app model.App) string {
	return filepath.Base(g.checkoutDir(app))
}

// Forget removes the checkout called key (CheckoutKey). A missing checkout is
// not an error.
func (g *Git) Forget(key string) error {
	_, err := g.ForgetIf(key, func() bool { return true })
	return err
}

// ForgetIf removes the checkout called key, like Forget, but only when ok,
// called while the key's lock is held, still says so. ok false: nothing is removed.
func (g *Git) ForgetIf(key string, ok func() bool) (removed bool, err error) {
	if key == "" || key == "." || key == ".." || strings.ContainsAny(key, `/\`) {
		return false, fmt.Errorf("checkout key %q: not a checkout name", key)
	}
	// The key's lock: a clone or fetch of the same checkout finishes before
	// the removal starts, and never runs into a half-removed dir. ok runs
	// under it, so a claim made after the caller decided still counts.
	dir := filepath.Join(g.CacheDir, key)
	lk := g.lockFor(dir)
	defer g.unlockFor(dir)
	lk.Lock()
	defer lk.Unlock()
	if !ok() {
		return false, nil
	}
	for _, d := range []string{dir, dir + CloneSuffix} {
		if err := os.RemoveAll(d); err != nil {
			return false, err
		}
	}
	g.metaMu.Lock()
	delete(g.origins, dir)
	delete(g.commits, dir)
	delete(g.edits, dir)
	g.metaMu.Unlock()
	return true, nil
}

// Revision is the commit the app's checkout is at (no fetch). It is read from
// the checkout's ref files (see headCommit); git runs only when they do not
// settle it.
func (g *Git) Revision(ctx context.Context, app model.App) (string, error) {
	dir := g.checkoutDir(app)
	if rev, ok := headCommit(dir); ok {
		return rev, nil
	}
	out, err := gitOutput(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", errors.New(scrub(err.Error(), app.Repo))
	}
	return strings.TrimSpace(string(out)), nil
}

// headCommit is the commit HEAD names in the checkout at dir, read from
// .git: HEAD itself when detached, else the branch's loose ref, else its
// packed-refs line (loose refs win, as in git). ok is false for anything
// else (a reftable repo, a .git file of a worktree, a symbolic ref chain, an
// unreadable file), and the caller asks git.
func headCommit(dir string) (string, bool) {
	gitDir := filepath.Join(dir, ".git")
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(string(head))
	ref, symbolic := strings.CutPrefix(line, "ref: ")
	if !symbolic {
		return commitID(line)
	}
	loose, err := os.ReadFile(filepath.Join(gitDir, ref))
	if err == nil {
		return commitID(strings.TrimSpace(string(loose)))
	}
	if !os.IsNotExist(err) {
		return "", false
	}
	packed, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err != nil {
		return "", false
	}
	for _, l := range strings.Split(string(packed), "\n") {
		// "<id> <refname>" lines; "#" headers and "^" peeled lines have no such pair.
		if id, name, ok := strings.Cut(l, " "); ok && name == ref {
			return commitID(id)
		}
	}
	return "", false
}

// commitID is s when it is a full object id (40 hex digits, or 64 for SHA-256).
func commitID(s string) (string, bool) {
	if len(s) != 40 && len(s) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", false
	}
	return s, true
}

// ComposeAt reads the app's compose file from git object rev (never the
// worktree) and its interpolation file env, as apply sees it: the
// secretEnv file when set (it replaces the .env), else the .env committed
// next to the compose file at rev (empty when absent).
func (g *Git) ComposeAt(ctx context.Context, app model.App, rev string) ([]byte, map[string]string, error) {
	if strings.HasPrefix(rev, "-") || rev == "" {
		return nil, nil, fmt.Errorf("bad revision %q", rev)
	}
	dir := g.checkoutDir(app)
	rel := path.Clean(filepath.ToSlash(app.Path))
	raw, err := gitOutput(ctx, dir, "show", rev+":"+rel)
	if err != nil {
		return nil, nil, errors.New(scrub(err.Error(), app.Repo))
	}
	var envData []byte
	if app.SecretEnv != "" {
		if envData, err = os.ReadFile(expandPath(app.SecretEnv)); err != nil {
			return nil, nil, fmt.Errorf("read secret env for %s: %w", app.Name, err)
		}
	} else {
		dotenv := path.Join(path.Dir(rel), ".env")
		if _, err := gitOutput(ctx, dir, "cat-file", "-e", rev+":"+dotenv); err == nil {
			if envData, err = gitOutput(ctx, dir, "show", rev+":"+dotenv); err != nil {
				return nil, nil, errors.New(scrub(err.Error(), app.Repo))
			}
		}
	}
	env, err := manifest.ReadDotEnv(envData)
	if err != nil {
		return nil, nil, fmt.Errorf("read the env file of %s: %w", app.Name, err)
	}
	return raw, env, nil
}

// Folder limits: a copy of an app's folder (FolderAt) stays small.
const (
	FolderMaxFiles = 512
	FolderMaxBytes = 8 << 20
)

// RepoFile is one file of an app's folder at a revision: its path relative to
// the folder (slash-separated) and its bytes.
type RepoFile struct {
	Path string
	Data []byte
}

// FolderAt reads every file under the folder of the app's compose file (the
// compose file's directory) at rev, from the object store, never the worktree.
// A symlink or a submodule under the folder is an error, and so is a folder
// past FolderMaxFiles or FolderMaxBytes. Files come sorted by path.
func (g *Git) FolderAt(ctx context.Context, app model.App, rev string) ([]RepoFile, error) {
	if strings.HasPrefix(rev, "-") || rev == "" {
		return nil, fmt.Errorf("bad revision %q", rev)
	}
	dir := g.checkoutDir(app)
	folder := path.Dir(path.Clean(filepath.ToSlash(app.Path)))
	args := []string{"ls-tree", "-r", "-l", "-z", rev}
	prefix := ""
	if folder != "." {
		args = append(args, "--", folder)
		prefix = folder + "/"
	}
	out, err := gitOutput(ctx, dir, args...)
	if err != nil {
		return nil, errors.New(scrub(err.Error(), app.Repo))
	}
	type blob struct{ rel, sha string }
	var blobs []blob
	var total int64
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok || !strings.HasPrefix(p, prefix) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			return nil, fmt.Errorf("unexpected ls-tree line %q", rec)
		}
		rel := strings.TrimPrefix(p, prefix)
		switch {
		case fields[0] == "120000":
			return nil, fmt.Errorf("%s is a symlink: symlinks are not copied", rel)
		case fields[1] != "blob":
			return nil, fmt.Errorf("%s is not a file: submodules are not copied", rel)
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("unexpected ls-tree size %q", fields[3])
		}
		total += size
		blobs = append(blobs, blob{rel: rel, sha: fields[2]})
		if len(blobs) > FolderMaxFiles || total > FolderMaxBytes {
			return nil, fmt.Errorf("folder of %s is larger than the copy limit (%d files, %d bytes)", app.Name, FolderMaxFiles, FolderMaxBytes)
		}
	}
	files := make([]RepoFile, 0, len(blobs))
	for _, b := range blobs {
		data, err := gitOutput(ctx, dir, "cat-file", "blob", b.sha)
		if err != nil {
			return nil, errors.New(scrub(err.Error(), app.Repo))
		}
		files = append(files, RepoFile{Path: b.rel, Data: data})
	}
	return files, nil
}

// TrackedFiles lists the files git tracks in each of the folders (absolute
// paths) that lies below the checkout's root, from the index alone: no network
// and no file is read. It is one git call, or none when no folder does.
// Submodules are left out: a checkout does not fetch them.
func (g *Git) TrackedFiles(ctx context.Context, app model.App, folders []string) (map[string][]sync.TrackedFile, error) {
	dir := g.checkoutDir(app)
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	out := map[string][]sync.TrackedFile{}
	prefixes := map[string]string{} // folder -> its path in the repo, with a slash
	args := []string{"--literal-pathspecs", "ls-files", "-s", "-z", "--"}
	for _, f := range folders {
		// git does not look behind a link, so it gets the real path.
		real, err := filepath.EvalSymlinks(f)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, real)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		rel = filepath.ToSlash(rel)
		out[f], prefixes[f] = nil, rel+"/"
		args = append(args, rel)
	}
	if len(prefixes) == 0 {
		return nil, nil
	}
	lk := g.lockFor(dir)
	defer g.unlockFor(dir)
	lk.Lock()
	defer lk.Unlock()
	if g.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.Timeout)
		defer cancel()
	}
	list, err := gitOutput(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(string(list), "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta) // mode, blob id, stage
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected ls-files line %q", rec)
		}
		if fields[0] == "160000" {
			continue
		}
		for f, prefix := range prefixes {
			if rel, ok := strings.CutPrefix(p, prefix); ok {
				out[f] = append(out[f], sync.TrackedFile{Path: rel, Mode: fields[0], Blob: fields[1]})
			}
		}
	}
	return out, nil
}

// gitOutput runs git in dir and returns stdout alone.
func gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	procgroup.Detach(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, tail([]byte(stderr.String())))
	}
	return out, nil
}

// ensureRepo clones or updates the app's checkout and returns its dir. The
// tracked files that were edited in it and reset by this update are kept (see
// keepEdits). Without fetch the update stays at the last fetched commit and
// needs no network, unless there is no checkout yet, its origin is not the
// app's repo, or this process has not fetched it; fetched reports whether git was asked.
func (g *Git) ensureRepo(ctx context.Context, app model.App, fetch bool) (checkout string, fetched bool, err error) {
	// The cache key includes the ref AND the app name: checkouts are
	// per-app, so two apps on the same repo (different refs, or different
	// secretEnv files) can never reset each other's working tree or clobber
	// each other's .env. Checkouts are disposable by pattern (state lives
	// outside), so the duplication cost is acceptable.
	dir := g.checkoutDir(app)
	env, cred, hasCred := g.gitEnv(app)
	// Remote calls: with a credential, also reset the helper list on the
	// command line (the GIT_CONFIG_* env needs git >= 2.31).
	remote := []string{"git", "-c", noReflog}
	if hasCred {
		remote = append(remote, "-c", "credential.helper=")
	}
	remote = append(remote, safeDirArgs(app.Repo)...)
	remoteURL := remoteURLFor(app.Repo)
	// For a local repo, git runs upload-pack with the config env cleared, so
	// the -c safe.directory above never reaches the ownership check there.
	var uploadPack []string
	if up := uploadPackFor(app.Repo); up != "" {
		uploadPack = []string{"--upload-pack", up}
	}

	// Per-key lock: same key serializes, different keys run in parallel.
	lk := g.lockFor(dir)
	defer g.unlockFor(dir)
	lk.Lock()
	defer lk.Unlock()

	// Honor the caller's context (shutdown, reconcile timeout) and bound git
	// with our own timeout on top.
	if g.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.Timeout)
		defer cancel()
	}

	if neverCloned(dir) {
		args := append(remote[1:len(remote):len(remote)], "clone")
		args = append(args, uploadPack...)
		args = append(args, "--depth", "1")
		if app.Ref != "" {
			args = append(args, "--branch", app.Ref)
		}
		// Cloned next to the checkout and renamed into place: a clone that is
		// killed never leaves half a checkout there. What it does leave has a
		// fixed name, so the next try removes it.
		tmp := dir + CloneSuffix
		for _, d := range []string{tmp, filepath.Join(dir, ".git")} {
			if err := os.RemoveAll(d); err != nil {
				return "", true, fmt.Errorf("remove an unfinished clone: %w", err)
			}
		}
		// The rename needs the name free. A folder that holds other files is not
		// ours to delete: the load fails here.
		if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
			return "", true, fmt.Errorf("make room for the clone: %w", err)
		}
		args = append(args, remoteURL, tmp)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = env
		procgroup.Detach(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(tmp)
			return "", true, fetchError(app, fmt.Sprintf("git clone %s: %v: %s", app.Repo, err, tail(out)), cred, hasCred)
		}
		if err := os.Rename(tmp, dir); err != nil {
			_ = os.RemoveAll(tmp)
			return "", true, fmt.Errorf("move the new clone into place: %w", err)
		}
		g.setOrigin(dir, remoteURL)
		g.noteFetched(ctx, dir)
		return dir, true, nil
	}

	// A git that is killed leaves its lock files, and every later fetch or
	// reset fails on them. Those of our own killed call go right away: they
	// are the ones made since it started (2 s of slack for file systems with
	// coarse times). Any other lock may be of a git someone runs by hand, or
	// be left by a seagull that was killed itself: it goes once it is older
	// than any git call of ours can be. One from as far in the future was made
	// while the clock was wrong.
	start := time.Now()
	limit := g.Timeout + time.Minute
	removeLocks(dir, func(made time.Time) bool { return start.Sub(made).Abs() > limit })
	defer func() {
		if err != nil && ctx.Err() != nil {
			removeLocks(dir, func(made time.Time) bool { return !made.Before(start.Add(-2 * time.Second)) })
		}
	}()

	// The reset below rewrites any tracked file edited in place, with a new
	// inode: a container bind-mounting it keeps the edited copy, and the
	// file's hash matches git again. Record the edits first so the
	// reconciler can report them.
	sameOrigin := g.originIs(dir, remoteURL)
	last := g.fetchedCommit(dir)
	fetch = fetch || !sameOrigin || last == ""
	if last == "" {
		// First use since the start: drop the reflog that older versions grew
		// on every check. Nothing reads it.
		_ = os.RemoveAll(filepath.Join(dir, ".git", "logs"))
	}
	edits, err := localEdits(ctx, dir)
	if err != nil {
		return "", fetch, err
	}
	// The secretEnv copy is our own write, not an edit: a tracked .env always
	// differs from git then. A change of the secret itself is caught by the
	// bind hash.
	if app.SecretEnv != "" && len(edits) > 0 {
		if injected, err := injectedEnv(app, dir); err == nil {
			edits = slices.DeleteFunc(edits, func(e string) bool { return e == injected })
		}
	}
	// resetTo leaves a checkout that is already at commit alone.
	resetTo := func(commit string) error {
		if head, ok := headCommit(dir); ok && head == commit && len(edits) == 0 {
			return nil
		}
		g.keepEdits(dir, edits)
		_, err := run(ctx, env, dir, "git", "-c", noReflog, "reset", "--hard", commit)
		return err
	}
	if !fetch {
		// Not to HEAD: a commit or checkout made by hand in here moves that.
		if err := resetTo(last); err != nil {
			return "", false, err
		}
		return dir, false, nil
	}
	if !sameOrigin {
		if _, err := run(ctx, env, dir, "git", "remote", "set-url", "origin", remoteURL); err != nil {
			return "", true, errors.New(scrub(err.Error(), app.Repo))
		}
		g.setOrigin(dir, remoteURL)
	}
	// Every ref ends in FETCH_HEAD, and the checkout is reset to that. No tags
	// come along: one that was moved upstream would fail the fetch.
	fetchRef := func(ref string) error {
		_, err := run(ctx, env, dir, fetchArgs(remote, uploadPack, "--no-tags", "origin", ref)...)
		return err
	}
	switch _, isCommit := commitID(app.Ref); {
	case app.Ref == "":
		// The default branch the remote has now, not the one it was cloned with.
		err = fetchRef("HEAD")
	case isCommit:
		err = fetchRef(app.Ref)
	default:
		// By its short name git takes a tag before a branch, and the clone does
		// the opposite: ask for the branch first.
		err = fetchRef("refs/heads/" + app.Ref)
		if err != nil && strings.Contains(err.Error(), "couldn't find remote ref") {
			err = fetchRef(app.Ref)
		}
	}
	if err != nil {
		return "", true, fetchError(app, err.Error(), cred, hasCred)
	}
	out, err := gitOutput(ctx, dir, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", true, err
	}
	if err := resetTo(strings.TrimSpace(string(out))); err != nil {
		return "", true, err
	}
	g.noteFetched(ctx, dir)
	return dir, true, nil
}

// noReflog is the git config that keeps a git call from starting a reflog in
// the checkout: nothing reads it.
const noReflog = "core.logAllRefUpdates=false"

// CloneSuffix names the folder a checkout is cloned into, next to its own.
const CloneSuffix = ".clone"

// neverCloned reports whether dir holds no finished clone: no .git, or (left
// by an older version, which cloned in place) only a .git whose HEAD names no
// commit. With any other file in it the checkout may have served a deploy, and
// containers may bind its files: it is never cloned anew.
func neverCloned(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return os.IsNotExist(err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 {
		return false
	}
	_, ok := headCommit(dir)
	return !ok
}

// removeLocks removes the lock files of the checkout's index, config, shallow
// list and refs that stale, given a lock's time, says are left over. The
// caller holds the key's lock. One that cannot be removed stays: git's own
// error names it.
func removeLocks(dir string, stale func(made time.Time) bool) {
	gitDir := filepath.Join(dir, ".git")
	_ = filepath.WalkDir(gitDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// Of .git's own folders only refs holds such locks.
			if filepath.Dir(p) == gitDir && d.Name() != "refs" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".lock") {
			if fi, err := d.Info(); err == nil && stale(fi.ModTime()) {
				_ = os.Remove(p)
			}
		}
		return nil
	})
}

// localRepoDir is gitlocal.RepoDir from the process's working dir.
func localRepoDir(repo string) (string, bool) { return gitlocal.RepoDir(repo, "") }

// remoteURLFor is the URL git gets for repo. A local repo is passed as a
// file:// URL: git ignores --depth for a bare local path, and only a URL gets
// the clone's shallow copy. Remote repos are unchanged.
func remoteURLFor(repo string) string {
	if dir, ok := localRepoDir(repo); ok {
		return "file://" + dir
	}
	return repo
}

// safeDirArgs are the git -c options that trust a local repo owned by
// another user (git refuses it as "dubious ownership"). They are on the
// command line only, so no global git config is written. The gitdir is listed
// too: some git versions check it for a non-bare repo.
func safeDirArgs(repo string) []string {
	dir, ok := localRepoDir(repo)
	if !ok {
		return nil
	}
	return []string{"-c", "safe.directory=" + dir, "-c", "safe.directory=" + filepath.Join(dir, ".git")}
}

// fetchArgs is remote + `fetch [--upload-pack cmd] --depth 1 <rest>`, on a
// fresh slice so remote is never aliased.
func fetchArgs(remote, uploadPack []string, rest ...string) []string {
	args := append(remote[:len(remote):len(remote)], "fetch")
	args = append(args, uploadPack...)
	args = append(args, "--depth", "1")
	return append(args, rest...)
}

// uploadPackFor is the --upload-pack command for a local repo (trusted by
// path, see gitlocal); "" for a remote one.
func uploadPackFor(repo string) string { return gitlocal.UploadPack(repo, "") }

// localEdits lists, as absolute paths, the tracked files in the checkout dir
// that differ from HEAD (modified, deleted, type-changed, renamed).
func localEdits(ctx context.Context, dir string) ([]string, error) {
	out, err := gitOutput(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=no")
	if err != nil {
		return nil, fmt.Errorf("check checkout for local edits: %w", err)
	}
	var edits []string
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		e := fields[i]
		if len(e) < 4 {
			continue
		}
		edits = append(edits, filepath.Join(dir, e[3:]))
		// A rename or copy is followed by its source path.
		if e[0] == 'R' || e[0] == 'C' || e[1] == 'R' || e[1] == 'C' {
			if i+1 < len(fields) && fields[i+1] != "" {
				edits = append(edits, filepath.Join(dir, fields[i+1]))
			}
			i++
		}
	}
	return edits, nil
}

func run(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	procgroup.Detach(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args[1:], " "), err, tail(out))
	}
	return string(out), nil
}

func tail(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 400 {
		s = s[len(s)-400:]
	}
	return s
}

var (
	_ sync.Source        = (*Git)(nil)
	_ sync.FolderTracker = (*Git)(nil)
)

// FetchError is a failed clone or fetch of an app's repo (not a local git
// step such as set-url or reset). Repo and the message carry no credentials.
type FetchError struct {
	Repo string
	Err  error
	// Unreachable: the remote could not be reached (an outage), not an
	// auth, ref or repo-not-found error the user must fix.
	Unreachable bool
}

func (e *FetchError) Error() string { return e.Err.Error() }
func (e *FetchError) Unwrap() error { return e.Err }

// RedactURL hides credentials in a repo URL: any userinfo (a token may be
// the username) becomes "***", and so does each query value (keys stay, as in
// ?private_token=***) and the fragment. For scp-like URLs the conventional
// "git@" user is kept.
func RedactURL(repo string) string {
	if prefix, _, ok := strings.Cut(repo, "://"); ok && CredentialAfterAuthority(repo) {
		// url.Parse may read such a credential as a port or a path: hide the URL.
		return prefix + "://***"
	}
	if u, err := url.Parse(repo); err == nil && u.Scheme != "" && u.Host != "" {
		maskQuery(u)
		if u.User == nil {
			return u.String()
		}
		u.User = nil
		return strings.Replace(u.String(), "://", "://***@", 1)
	}
	rest, prefix := repo, ""
	if i := strings.Index(repo, "://"); i >= 0 {
		prefix, rest = repo[:i+3], repo[i+3:]
	}
	end := strings.IndexByte(rest, '/')
	if end < 0 {
		end = len(rest)
	}
	if at := strings.LastIndexByte(rest[:end], '@'); at >= 0 {
		user := "***"
		if prefix == "" && rest[:at] == "git" {
			user = "git"
		}
		rest = user + "@" + rest[at+1:]
	}
	return prefix + rest
}

// maskQuery replaces u's query values and fragment with "***": a token may
// ride in either.
func maskQuery(u *url.URL) {
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, p := range parts {
			if k, _, ok := strings.Cut(p, "="); ok {
				parts[i] = k + "=***"
			} else if p != "" {
				parts[i] = "***"
			}
		}
		u.RawQuery = strings.Join(parts, "&")
	}
	u.ForceQuery = false
	if u.Fragment != "" {
		u.Fragment, u.RawFragment = "***", ""
	}
}

// CredentialAfterAuthority reports an '@' after a URL's authority (the text
// after "://" up to the first '/', '?' or '#'), as in `https://u:1234/5678@h`.
// url.Parse reads such a credential as a port or a path, so no such URL is
// accepted or shown.
func CredentialAfterAuthority(repo string) bool {
	_, rest, ok := strings.Cut(repo, "://")
	if !ok {
		return false
	}
	cut := strings.IndexAny(rest, "/?#")
	return cut >= 0 && strings.Contains(rest[cut:], "@")
}

// ScrubURL removes the credentials of repo from text that echoes it (git's
// own errors do), as the fetch errors do.
func ScrubURL(s, repo string) string { return scrub(s, repo) }

var userinfoRe = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`) })

// scrub removes credentials from text that may echo the repo URL (git's
// own stderr does in some failures).
func scrub(s, repo string) string {
	if repo != "" {
		s = strings.ReplaceAll(s, repo, RedactURL(repo))
	}
	return userinfoRe().ReplaceAllString(s, "${1}***@")
}
