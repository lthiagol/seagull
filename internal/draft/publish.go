package draft

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/gitlocal"
	"github.com/lthiagol/seagull/internal/procgroup"
)

// ErrOtherHistory refuses a publish: the remote branch exists and is not an
// ancestor of what would be pushed. Nothing is forced.
var ErrOtherHistory = errors.New("remote has other history")

// PublishTimeout bounds the git calls of one publish that talk to the remote
// (ls-remote, fetch, push). A remote that does not answer fails the publish
// after this; its git processes are killed.
var PublishTimeout = 2 * time.Minute

// PublishOpts is one publish: the remote repo, its branch, the folder of the
// repo the draft goes to ("" for the root) and the history shape.
type PublishOpts struct {
	URL     string
	Branch  string
	Path    string
	Squash  bool   // one commit with the head's files; Message is its message
	Message string // squash only: one line
	// Credential plumbing for the remote calls (empty for none): extra env
	// (the askpass setup, never a token) and git args put before the
	// subcommand.
	Env     []string
	GitArgs []string
}

// Pushed is the result of a publish.
type Pushed struct {
	Commit    string // the remote branch head after the publish
	Unchanged bool   // the remote already had Commit: nothing was pushed
}

// CheckBranch refuses a branch name git would not take as a branch, an option
// (a leading -) or HEAD. A published draft's ref must load as an app's ref.
func CheckBranch(branch string) error {
	// refs/...: the push would land under refs/heads/refs/..., not where the
	// snippet's ref points. "@" is git shorthand for HEAD in a ref.
	if strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") || branch == "HEAD" || branch == "@" {
		return Invalid("branch %q: not a branch seagull publishes to", branch)
	}
	if _, err := runGit("", "check-ref-format", "refs/heads/"+branch); err != nil {
		return Invalid("branch %q is not a valid branch name", branch)
	}
	return nil
}

// Publish pushes the sealed history of the store (or, squashed, one commit of
// its head) to opts.URL on opts.Branch, under opts.Path. The folder is never
// read: only sealed commits go. prev is the commit of the draft's last publish
// ("" for none); a squash commit builds on the remote head only when that head
// is prev. The push never forces: a remote branch that is not an ancestor of
// the new head refuses with ErrOtherHistory. The remote calls stop at ctx or
// PublishTimeout, whichever is first.
func (s Store) Publish(ctx context.Context, opts PublishOpts, prev string) (Pushed, error) {
	if strings.HasPrefix(opts.URL, "-") {
		return Pushed{}, Invalid("repo: not a URL")
	}
	if err := CheckBranch(opts.Branch); err != nil {
		return Pushed{}, err
	}
	if err := checkLocalOwner(opts.URL, s.Dir); err != nil {
		return Pushed{}, err
	}
	prefix := ""
	if opts.Path != "" {
		clean, err := CleanPath(opts.Path)
		if err != nil {
			return Pushed{}, err
		}
		prefix = clean + "/"
	}
	if opts.Squash && (hasHidden(opts.Message) || strings.TrimSpace(opts.Message) == "") {
		return Pushed{}, Invalid("squash message must be one non-empty line without control characters")
	}
	if !s.HasSeal() {
		return Pushed{}, Invalid("not sealed yet: seal the draft to publish it")
	}
	seals, err := s.Seals()
	if err != nil {
		return Pushed{}, err
	}
	// Oldest first.
	for i, j := 0, len(seals)-1; i < j; i, j = i+1, j-1 {
		seals[i], seals[j] = seals[j], seals[i]
	}
	if opts.Squash {
		seals = seals[len(seals)-1:]
	}

	ctx, cancel := context.WithTimeout(ctx, PublishTimeout)
	defer cancel()
	remote, err := s.remoteHead(ctx, opts)
	if err != nil {
		return Pushed{}, err
	}
	if remote != "" {
		if err := s.fetchObject(ctx, opts); err != nil {
			return Pushed{}, err
		}
	}
	scratch, err := os.MkdirTemp(s.Dir, "publish-")
	if err != nil {
		return Pushed{}, err
	}
	defer os.RemoveAll(scratch)
	index := filepath.Join(scratch, "index")
	idx := []string{"GIT_INDEX_FILE=" + index}

	// A squash builds on the remote head only when that head is its own last
	// publish; a full history is rebuilt from the first seal.
	head, tree := "", ""
	if opts.Squash && remote != "" && remote == prev {
		head = prev
	}
	for _, se := range seals {
		// A fresh index per seal: a file that a later seal dropped must not
		// stay in the commit, so each tree holds exactly its seal's files.
		os.Remove(index)
		if tree, err = s.publishTree(prefix, se.Hash, idx); err != nil {
			return Pushed{}, err
		}
		msg, when := se.Message, se.Time
		if opts.Squash {
			msg = opts.Message
		}
		if head, err = s.publishCommit(tree, head, msg, when, idx); err != nil {
			return Pushed{}, err
		}
	}
	if remote == head && remote != "" {
		return Pushed{Commit: head, Unchanged: true}, nil
	}
	if opts.Squash && remote != "" && remote == prev {
		same, err := s.sameTree(remote, tree)
		if err != nil {
			return Pushed{}, err
		}
		if same {
			return Pushed{Commit: remote, Unchanged: true}, nil
		}
	}
	if remote != "" {
		ok, err := s.isAncestor(remote, head)
		if err != nil {
			return Pushed{}, err
		}
		if !ok {
			return Pushed{}, fmt.Errorf("%w: %s on %s is not an ancestor of the draft's history; publish to another branch",
				ErrOtherHistory, opts.Branch, opts.URL)
		}
	}
	if _, err := gitNet(ctx, s.Dir, opts, "push", opts.URL, head+":refs/heads/"+opts.Branch); err != nil {
		return Pushed{}, err
	}
	return Pushed{Commit: head}, nil
}

// publishTree writes the files of seal commit rev under prefix into the scratch
// index and returns the tree id.
func (s Store) publishTree(prefix, rev string, idx []string) (string, error) {
	files, err := s.tree(rev)
	if err != nil {
		return "", err
	}
	var info strings.Builder
	for p, sha := range files {
		fmt.Fprintf(&info, "100644 %s\t%s%s\x00", sha, prefix, p)
	}
	if _, err := runGitIn([]byte(info.String()), idx, s.Dir, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	out, err := runGitIn(nil, idx, s.Dir, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// publishCommit makes a commit of tree on parent with the seal's time as both
// dates, so rebuilding the same history gives the same commit ids.
func (s Store) publishCommit(tree, parent, message string, when time.Time, idx []string) (string, error) {
	date := when.Format(time.RFC3339)
	env := append([]string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, seagullIdentity...)
	args := []string{"commit-tree", tree, "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	out, err := runGitIn(nil, env, s.Dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// remoteHead is the commit of branch on url, "" when the branch does not exist.
func (s Store) remoteHead(ctx context.Context, opts PublishOpts) (string, error) {
	out, err := gitNet(ctx, s.Dir, opts, "ls-remote", "--heads", opts.URL, "refs/heads/"+opts.Branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

// fetchObject copies the remote branch's history into the store, so the
// ancestry check can read it. It writes no ref.
func (s Store) fetchObject(ctx context.Context, opts PublishOpts) error {
	_, err := gitNet(ctx, s.Dir, opts, "fetch", "--no-tags", "--no-write-fetch-head", opts.URL, "refs/heads/"+opts.Branch)
	return err
}

// ownUID is the uid a local remote must belong to; a var for tests.
var ownUID = os.Geteuid

// checkLocalOwner refuses a local remote owned by another user. A push runs
// git-receive-pack inside it as us: its owner could run its hooks as us, or
// redirect its writes (reflogs, refs, objects) through symlinks to files we
// own. git refuses it too, with a less useful "dubious ownership".
func checkLocalOwner(url, base string) error {
	// git expands ~user to a home dir, which RepoDir does not: refuse the
	// form rather than check a path git would not open.
	if strings.HasPrefix(url, "~") {
		return Invalid("repo: %s starts with ~: publish to an absolute path or https", url)
	}
	dir, ok := gitlocal.RepoDir(url, base)
	if !ok {
		return nil
	}
	owner, other, err := gitlocal.OtherOwner(dir, ownUID())
	if err != nil || !other {
		return err
	}
	return Invalid("%s", fmt.Sprintf("repo: %s belongs to %s, not %s: seagull does not push into another user's repo "+
		"(its hooks and symlinks would act as seagull); publish to a repo %s owns, or over https",
		dir, userName(owner), userName(ownUID()), userName(ownUID())))
}

// userName is the login of uid, else the number.
func userName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		return u.Username
	}
	return strconv.Itoa(uid)
}

// gitNet runs one git call that talks to a remote. ctx bounds it; on the
// deadline the git process group is killed (ssh children too), so a remote
// that never answers returns instead of holding the caller. opts.Env and
// opts.GitArgs carry the credential setup, if any.
func gitNet(ctx context.Context, dir string, opts PublishOpts, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), opts.GitArgs...), args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), opts.Env...)
	// A new session has no controlling tty: ssh cannot prompt on the TUI's
	// terminal, and fails at once with its real error. The session leader
	// is also its own process group, so the kill on timeout still reaches ssh.
	procgroup.Detach(cmd)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git %s: no answer within %s", args[0], PublishTimeout)
		}
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, msg)
	}
	return out.String(), nil
}

// sameTree reports whether commit rev has tree tree.
func (s Store) sameTree(rev, tree string) (bool, error) {
	out, err := s.git(nil, "rev-parse", "--verify", rev+"^{tree}")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == tree, nil
}

// isAncestor reports whether a is an ancestor of b (or equal).
func (s Store) isAncestor(a, b string) (bool, error) {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", a, b)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base: %v: %s", err, strings.TrimSpace(errb.String()))
}
