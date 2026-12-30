// Package gitlocal trusts a local git repo owned by another user for the one
// git process that reads it over the local transport.
//
// git refuses such a repo ("dubious ownership"). The check runs in the
// git-upload-pack / git-receive-pack child, which git starts through `sh -c`
// with the parent's -c config cleared, so the trust has to be part of that
// child's command line (--upload-pack / --receive-pack). Only that exact path
// is trusted, never `*`.
package gitlocal

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// RepoDir is the directory of a local repo: a bare path or a file:// URL. A
// URL with a scheme, and an scp-like `host:path` (a colon before any slash),
// is remote. A relative path is taken from base ("" = the process's working
// dir), as git takes it from the dir it runs in.
func RepoDir(repo, base string) (string, bool) {
	if strings.HasPrefix(repo, "file://") {
		u, err := url.Parse(repo)
		if err != nil || u.Path == "" {
			return "", false
		}
		return filepath.Clean(u.Path), true
	}
	if strings.Contains(repo, "://") {
		return "", false
	}
	if i := strings.IndexByte(repo, ':'); i >= 0 && !strings.Contains(repo[:i], "/") {
		return "", false
	}
	if base != "" && !filepath.IsAbs(repo) {
		repo = filepath.Join(base, repo)
	}
	abs, err := filepath.Abs(repo)
	if err != nil {
		return "", false
	}
	return abs, true
}

// UploadPack is the --upload-pack command for a local repo, "" for a remote
// one. upload-pack runs nothing from the repo's hooks or config, so trusting
// the path is enough. There is no receive-pack counterpart on purpose: a push
// into another user's repo would let them run its hooks as us, or redirect
// its writes through symlinks; callers refuse it (OtherOwner).
func UploadPack(repo, base string) string {
	dir, ok := RepoDir(repo, base)
	if !ok {
		return ""
	}
	return "git " + trust(dir) + " upload-pack"
}

// OtherOwner reports the owner of a local repo when it is not uid: the first
// candidate that git would open for dir (see candidates) and that is owned
// by someone else. Candidates that do not exist are skipped; git reports a
// missing repo itself.
func OtherOwner(dir string, uid int) (owner int, other bool, err error) {
	for _, p := range candidates(dir) {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		if int(st.Uid) != uid {
			return int(st.Uid), true, nil
		}
	}
	return 0, false, nil
}

// candidates are the paths git may open for the repo at dir, in the order
// its enter_repo tries them: dir/.git, dir, dir.git/.git, dir.git. Git takes
// the first that is a repo, so any of them can be the one it opens.
func candidates(dir string) []string {
	return []string{filepath.Join(dir, ".git"), dir, filepath.Join(dir+".git", ".git"), dir + ".git"}
}

// trust is the -c safe.directory options for every candidate of dir: git
// checks ownership of the path it opens (a non-bare repo's gitdir too).
func trust(dir string) string {
	var opts []string
	for _, p := range candidates(dir) {
		opts = append(opts, "-c "+ShQuote("safe.directory="+p))
	}
	return strings.Join(opts, " ")
}

// ShQuote quotes s as one POSIX shell word.
func ShQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
