package draft

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// objectIDRe is a full SHA-1 or SHA-256 object id (what a seal is named by).
var objectIDRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// Branch is the branch seals commit to; the app's ref in the controller.
const Branch = "main"

// Store is a draft's bare git repository. Seals are commits on Branch.
type Store struct {
	Dir string
}

// Seal is one commit of the store.
type Seal struct {
	Hash    string    `json:"hash"`
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}

// Change is one file that differs between the folder and the last seal.
type Change struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "added", "changed" or "removed"
}

// Init creates the bare repository (its branch is Branch). Dir must not exist.
func Init(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("draft store %s already exists", dir)
	}
	if _, err := runGit("", "init", "--bare", "-q", "--initial-branch="+Branch, dir); err != nil {
		return nil, err
	}
	return &Store{Dir: dir}, nil
}

// git runs one git command against the store, with stdin when given.
func (s Store) git(stdin []byte, args ...string) (string, error) {
	return runGitIn(stdin, nil, s.Dir, args...)
}

// runGit runs git outside a store (init).
func runGit(dir string, args ...string) (string, error) {
	return runGitIn(nil, nil, dir, args...)
}

// seagullIdentity is the author and committer of every seal.
var seagullIdentity = []string{
	"GIT_AUTHOR_NAME=seagull", "GIT_AUTHOR_EMAIL=seagull@localhost",
	"GIT_COMMITTER_NAME=seagull", "GIT_COMMITTER_EMAIL=seagull@localhost",
}

func runGitIn(stdin []byte, env []string, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, msg)
	}
	return out.String(), nil
}

// HasSeal reports whether the store has at least one seal.
func (s Store) HasSeal() bool {
	_, err := s.git(nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+Branch)
	return err == nil
}

// Seals lists the seals, newest first.
func (s Store) Seals() ([]Seal, error) {
	if !s.HasSeal() {
		return nil, nil
	}
	out, err := s.git(nil, "log", "--format=%H%x1f%cI%x1f%s", "refs/heads/"+Branch)
	if err != nil {
		return nil, err
	}
	var seals []Seal
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		hash, rest, _ := strings.Cut(line, "\x1f")
		when, msg, _ := strings.Cut(rest, "\x1f")
		t, _ := time.Parse(time.RFC3339, when)
		seals = append(seals, Seal{Hash: hash, Time: t, Message: msg})
	}
	return seals, nil
}

// HasSealHash reports whether hash is a seal of this store (a commit on
// Branch). Only then can rollback use it.
func (s Store) HasSealHash(hash string) (bool, error) {
	if !objectIDRe.MatchString(hash) {
		return false, nil
	}
	seals, err := s.Seals()
	if err != nil {
		return false, err
	}
	for _, se := range seals {
		if se.Hash == hash {
			return true, nil
		}
	}
	return false, nil
}

// tree maps every path of seal commit rev to its blob id.
func (s Store) tree(rev string) (map[string]string, error) {
	out, err := s.git(nil, "ls-tree", "-r", "-z", rev)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" {
			continue
		}
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			return nil, fmt.Errorf("unexpected ls-tree line %q", rec)
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		files[p] = fields[2]
	}
	return files, nil
}

// Pending lists how the folder's files differ from the last seal, sorted by
// path. With no seal every file is added.
func (s Store) Pending(files []FileState) ([]Change, error) {
	base := map[string]string{}
	if s.HasSeal() {
		t, err := s.tree("refs/heads/" + Branch)
		if err != nil {
			return nil, err
		}
		base = t
	}
	cur := map[string]string{}
	for _, f := range files {
		cur[f.Path] = f.Sha
	}
	var out []Change
	for p, sha := range cur {
		old, ok := base[p]
		switch {
		case !ok:
			out = append(out, Change{Path: p, Kind: "added"})
		case old != sha:
			out = append(out, Change{Path: p, Kind: "changed"})
		}
	}
	for p := range base {
		if _, ok := cur[p]; !ok {
			out = append(out, Change{Path: p, Kind: "removed"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Head is the commit the branch points at, "" before the first seal.
func (s Store) Head() (string, error) {
	if !s.HasSeal() {
		return "", nil
	}
	out, err := s.git(nil, "rev-parse", "refs/heads/"+Branch)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Blob is the content of blob sha of this store.
func (s Store) Blob(sha string) ([]byte, error) {
	if !objectIDRe.MatchString(sha) {
		return nil, Invalid("not an object id: %q", sha)
	}
	out, err := s.git(nil, "cat-file", "blob", sha)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// Seal commits exactly files (a Folder.Snapshot) with message as its message,
// on top of the branch. Each blob is written from the bytes the snapshot read
// and must hash to the id the snapshot named: git never reads the folder, so
// what is sealed is what was previewed. The branch moves only from the head
// read here (compare-and-swap). It returns the new seal.
func (s Store) Seal(files []FileState, message string) (Seal, error) {
	if hasHidden(message) || strings.TrimSpace(message) == "" {
		return Seal{}, Invalid("seal message must be one non-empty line without control characters")
	}
	head, err := s.Head()
	if err != nil {
		return Seal{}, err
	}
	// A private index file that git creates itself (an empty file would not
	// read as an empty index).
	scratch, err := os.MkdirTemp(s.Dir, "seal-")
	if err != nil {
		return Seal{}, err
	}
	defer os.RemoveAll(scratch)
	idx := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}

	var info strings.Builder
	for _, f := range files {
		if f.data == nil {
			return Seal{}, Invalid("%s: no snapshot bytes: take the snapshot again", f.Path)
		}
		if BlobSha(f.data) != f.Sha {
			return Seal{}, Invalid("%s changed since the snapshot: preview the seal again", f.Path)
		}
		id, err := s.git(f.data, "hash-object", "-w", "--stdin", "--no-filters")
		if err != nil {
			return Seal{}, err
		}
		if id = strings.TrimSpace(id); id != f.Sha {
			return Seal{}, fmt.Errorf("seal: git stored %s as %s, the snapshot said %s", f.Path, id, f.Sha)
		}
		fmt.Fprintf(&info, "100644 %s\t%s\x00", id, f.Path)
	}
	if _, err := runGitIn([]byte(info.String()), idx, s.Dir, "update-index", "-z", "--index-info"); err != nil {
		return Seal{}, err
	}
	tree, err := runGitIn(nil, idx, s.Dir, "write-tree")
	if err != nil {
		return Seal{}, err
	}
	tree = strings.TrimSpace(tree)
	args := []string{"commit-tree", tree, "-m", message}
	if head != "" {
		args = append(args, "-p", head)
	}
	commit, err := runGitIn(nil, seagullIdentity, s.Dir, args...)
	if err != nil {
		return Seal{}, err
	}
	commit = strings.TrimSpace(commit)
	if err := s.checkSealed(commit, files); err != nil {
		return Seal{}, err
	}
	old := strings.Repeat("0", 40) // the branch must not exist yet
	if head != "" {
		old = head
	}
	if _, err := s.git(nil, "update-ref", "refs/heads/"+Branch, commit, old); err != nil {
		return Seal{}, err
	}
	return Seal{Hash: commit, Time: time.Now().UTC().Truncate(time.Second), Message: message}, nil
}

// checkSealed compares the tree of commit with the snapshot it was made from:
// the same paths with the same blobs, or an error.
func (s Store) checkSealed(commit string, files []FileState) error {
	got, err := s.tree(commit)
	if err != nil {
		return err
	}
	for _, f := range files {
		if got[f.Path] != f.Sha {
			return fmt.Errorf("seal: git did not store %q as it was previewed: nothing was sealed", f.Path)
		}
	}
	if len(got) != len(files) {
		return fmt.Errorf("seal: git stored %d files, the preview had %d: nothing was sealed", len(got), len(files))
	}
	return nil
}

// Restore writes the files of seal rev into the folder, replacing their
// content, and removes the folder's files that seal does not have. Folders
// are left in place, but for one where the seal has a file; the human seals
// again to keep history. What can refuse does so before a file is touched.
func (s Store) Restore(f Folder, rev string) error {
	want, err := s.tree(rev)
	if err != nil {
		return err
	}
	files := make(map[string][]byte, len(want))
	for p, sha := range want {
		if files[p], err = s.Blob(sha); err != nil {
			return err
		}
	}
	return f.restore(files)
}

// Remove deletes the store directory.
func (s Store) Remove() error {
	return os.RemoveAll(s.Dir)
}
