package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/lthiagol/seagull/internal/atomicfile"
	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
)

// BindStateStore persists per-app bind-mount file hashes between reconcile
// passes (the controller owns a file-backed implementation; tests can use
// maps). State lives outside the repos, per docs/patterns.md. Load returns
// (nil, nil) when no state exists yet; an error means the state is unreadable
// and must NOT be silently re-baselined.
type BindStateStore interface {
	LoadBindHashes(app string) (map[string]string, error)
	SaveBindHashes(app string, hashes map[string]string) error
}

// FileBindState is the file-backed BindStateStore: one JSON file per app in
// a state directory.
type FileBindState struct {
	Dir string
	// Apps, when set, lists the names of all apps. It is asked only about a file
	// of an older version, which apps with names like "my app" and "my_app" shared.
	Apps func() []string
}

// bindStateApp is the key of a state file, which no path can be, that holds the
// name of the app that wrote it. Files of older versions lack it.
const bindStateApp = "\x00app"

var unsafeFileRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[^a-zA-Z0-9_.-]`) })

// safeName is an app name with the characters a file name may not have replaced.
func safeName(app string) string {
	return unsafeFileRe().ReplaceAllString(app, "_")
}

// stateFile is the path of one app's state file in dir, with its suffix. It adds
// a short hash of the raw name when sanitizing changes it: apps that shared a
// file would each find the other's state in it, on every pass.
func stateFile(dir, app, suffix string) string {
	name := safeName(app)
	if name != app {
		sum := sha256.Sum256([]byte(app))
		name += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return filepath.Join(dir, name+suffix)
}

// loadStateJSON decodes a state file into v. A missing file leaves v as it is
// and is not an error; a corrupt one is (what names it in the message).
func loadStateJSON(path, what string, v any) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("corrupt %s %s: %w", what, path, err)
	}
	return nil
}

// saveStateJSON writes v to a state file in dir atomically, mode 0600.
func saveStateJSON(dir, path string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// Atomic write: a crash mid-write must not truncate the state file (a
	// truncated file would re-baseline on the next pass and swallow drift).
	return atomicfile.Write(path, data, 0o600)
}

func (f FileBindState) file(app string) string {
	return stateFile(f.Dir, app, ".bindstate.json")
}

// LoadBindHashes also takes over, once, the file an older version wrote for a
// name that now has a hash in its file name.
func (f FileBindState) LoadBindHashes(app string) (map[string]string, error) {
	path := f.file(app)
	m, err := loadBindFile(path)
	if err != nil {
		return nil, err
	}
	if old := filepath.Join(f.Dir, safeName(app)+".bindstate.json"); m == nil && old != path {
		if m, err = loadBindFile(old); err != nil {
			return nil, err
		}
		if m != nil && f.ownedBy(m, app) {
			if err := os.Rename(old, path); err != nil {
				return nil, err
			}
		}
	}
	if !f.ownedBy(m, app) {
		return nil, nil // another app's baseline: this one starts with a first sight
	}
	delete(m, bindStateApp)
	return m, nil
}

func loadBindFile(path string) (map[string]string, error) {
	var m map[string]string
	err := loadStateJSON(path, "bind state", &m)
	return m, err
}

// ownedBy reports whether app wrote the state m. A file without a name is the
// app's own when no other app can have written it.
func (f FileBindState) ownedBy(m map[string]string, app string) bool {
	if owner, ok := m[bindStateApp]; ok {
		return owner == app
	}
	return f.Apps == nil || !slices.ContainsFunc(f.Apps(), func(other string) bool {
		return other != app && safeName(other) == safeName(app)
	})
}

func (f FileBindState) SaveBindHashes(app string, hashes map[string]string) error {
	m := maps.Clone(hashes)
	if m == nil {
		m = map[string]string{}
	}
	m[bindStateApp] = app
	return saveStateJSON(f.Dir, f.file(app), m)
}

// relativeBindFiles returns the relative paths among a service's bind-mount
// sources and the files compose reads for it (Service.Files): a change of their
// content is not a change of the compose file. Absolute paths live outside the checkout and named volumes have
// no path separator — both are skipped.
func relativeBindFiles(svc model.Service) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range svc.Volumes {
		src, _, ok := strings.Cut(v, ":")
		// ~ sources are absolute once expanded; bare . / .. (the whole
		// compose dir) stay untracked.
		if !ok || !isBindPath(src) || filepath.IsAbs(src) || strings.HasPrefix(src, "~") || src == "." || src == ".." {
			continue
		}
		if !seen[src] {
			seen[src] = true
			out = append(out, src)
		}
	}
	for _, f := range svc.Files {
		if filepath.IsAbs(f) || strings.HasPrefix(f, "~") {
			continue
		}
		if !strings.HasPrefix(f, ".") {
			f = "./" + f // as a bind of the same file is written
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// bindFileOwner maps each relative file to the services that mount or read it.
func bindFileOwner(proj *model.ComposeProject) map[string][]string {
	owner := map[string][]string{}
	for name := range proj.Services {
		for _, f := range relativeBindFiles(proj.Services[name]) {
			owner[f] = append(owner[f], name)
		}
	}
	for f := range owner {
		sort.Strings(owner[f])
	}
	return owner
}

// stateDirBinds reports bind-mount sources under the seagull state dir that
// are not in the app's own checkout (checkout). Committed files in the
// checkout are the supported pattern and are never reported. Relative sources
// resolve against the compose dir. Data belongs in the data-root, outside the
// state dir (docs/patterns.md §6). The warning is advisory: it never changes
// the diff or the sync status.
func stateDirBinds(proj *model.ComposeProject, composeDir, checkout, stateDir string) []string {
	if stateDir == "" {
		return nil
	}
	state, err := locate(stateDir)
	if err != nil {
		return nil
	}
	root, err := locate(checkout)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, name := range sortedServices(proj) {
		for _, v := range proj.Services[name].Volumes {
			src, _, ok := strings.Cut(v, ":")
			if !ok || !isBindPath(src) {
				continue
			}
			x, err := locate(resolveBindSource(composeDir, src))
			if err != nil || x.in(root) || !x.in(state) || seen[x.lex] {
				continue
			}
			seen[x.lex] = true
			out = append(out, fmt.Sprintf("bind mount under the seagull state dir: %s; move it to the data-root", x.lex))
		}
	}
	return out
}

// uncomparedWarnings names the keys whose files are not read, though compose does.
func uncomparedWarnings(proj *model.ComposeProject) []string {
	var out []string
	if _, ok := proj.Specs[manifest.FileSpecs]["include"]; ok {
		out = append(out, "include: the included files are not read, so their services are not compared and their containers show as not in the compose file")
	}
	for _, name := range sortedServices(proj) {
		if _, ok := proj.Specs[name]["extends"]; ok {
			out = append(out, fmt.Sprintf("extends: what service %s takes from the other service is not read or compared; an image from there shows as a change", name))
		}
	}
	return out
}

// remoteBindRefusals lists the service bind mounts, file configs and file
// secrets (compose binds those too) that a remote daemon cannot satisfy: it
// resolves the source on its own disk, where the checkout does not exist.
// Relative sources and absolute sources inside the checkout are refused; named
// volumes and absolute paths outside it are fine.
func remoteBindRefusals(proj *model.ComposeProject, composeDir, checkout string) []string {
	root, rootErr := locate(checkout)
	refused := func(src string) bool {
		if !filepath.IsAbs(src) {
			return true
		}
		x, err := locate(src)
		return rootErr == nil && err == nil && x.in(root)
	}
	var out []string
	for _, name := range sortedServices(proj) {
		for _, v := range proj.Services[name].Volumes {
			src, _, ok := strings.Cut(v, ":")
			if !ok || !isBindPath(src) {
				continue
			}
			if src = expandHome(src); refused(src) {
				out = append(out, fmt.Sprintf("service %s binds %s", name, src))
			}
		}
		for _, m := range proj.Services[name].FileMounts {
			src, _, _ := strings.Cut(m, ":")
			if src = expandHome(src); refused(src) {
				out = append(out, fmt.Sprintf("service %s has a config or secret from the file %s", name, src))
			}
		}
	}
	return out
}

// isBindPath reports whether a short-syntax volume source is a host path
// rather than a named volume (compose's rule): absolute, containing a
// separator, or starting with . or ~.
func isBindPath(src string) bool {
	return src != "" && (filepath.IsAbs(src) || strings.Contains(src, "/") ||
		strings.HasPrefix(src, ".") || strings.HasPrefix(src, "~"))
}

// expandHome resolves a leading ~ to the client's home, as compose does. When
// the home is unknown the path is left as is, which stays relative and is
// refused.
func expandHome(src string) string {
	if src != "~" && !strings.HasPrefix(src, "~/") {
		return src
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return src
	}
	return filepath.Join(home, strings.TrimPrefix(src, "~"))
}

// resolveBindSource resolves a bind source the way compose does: ~ to the home dir,
// relative paths against the compose dir. The result is clean, as docker
// reports it: /srv/x/ is /srv/x.
func resolveBindSource(composeDir, src string) string {
	src = expandHome(src)
	if !filepath.IsAbs(src) {
		return filepath.Join(composeDir, src)
	}
	return filepath.Clean(src)
}

// checkoutRoot is the app's checkout: the compose dir less the directories
// that app.Path (the compose file's path inside the repo) adds to it.
func checkoutRoot(composeDir, appPath string) string {
	root := composeDir
	for d := filepath.Dir(filepath.Clean(appPath)); d != "." && d != string(filepath.Separator) && d != ""; d = filepath.Dir(d) {
		root = filepath.Dir(root)
	}
	return root
}

// pathPair is an absolute path as written (lex) and with symlinks resolved
// (res). A path is inside a dir when either form is.
type pathPair struct{ lex, res string }

// locate makes p absolute and resolves the symlinks it has.
func locate(p string) (pathPair, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return pathPair{}, err
	}
	return pathPair{lex: abs, res: resolvePath(abs)}, nil
}

func (x pathPair) in(dir pathPair) bool {
	return within(x.lex, dir.lex) || within(x.res, dir.res)
}

// within reports whether absolute p is dir or below it.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvePath evaluates the symlinks of the longest existing prefix of p and
// appends the rest. Best effort: p itself when nothing resolves.
func resolvePath(p string) string {
	cur, rest := p, ""
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Limits for directory tree hashing: watching unbounded data directories
// (databases, media) on every reconcile would be far too expensive; those
// are deliberately left unwatched.
const (
	maxTreeFiles = 200
	maxTreeBytes = 2 << 20 // 2 MiB
)

var errTreeTooBig = fmt.Errorf("directory tree exceeds watch limits")

// bindUnknown marks hashes that could not be computed right now (transient
// read errors, oversized trees): drift comparison skips them so a spurious
// read failure never force-recreates a service. True disappearance
// (IsNotExist) still maps to "" and counts as drift.
const bindUnknown = "\x00unknown\x00"

// bindEditedOnDisk is recorded for a bind key whose tracked file was edited
// in the checkout and then reset by the source: the container still holds
// the edited copy. It is drift until an apply records real hashes again.
const bindEditedOnDisk = "\x00edited\x00"

// Why a bound folder is not watched, as the warning says it. Not git's own
// error: a text that changes from pass to pass would be a new event each time.
const (
	whyTooBig  = "more than 200 files or 2 MiB"
	whyLink    = "it is a link"
	whySpecial = "it holds a link, a pipe or a device that cannot be read"
	whyClosed  = "it holds a file or folder that seagull may not read"
	whyGit     = "git could not list its files"
)

// unwatchedWarning is the one warning that names an app's folders that are not
// watched (why, by folder), or "" for none.
func unwatchedWarning(why map[string]string) string {
	if len(why) == 0 {
		return ""
	}
	var list []string
	for _, f := range slices.Sorted(maps.Keys(why)) {
		list = append(list, fmt.Sprintf("%s (%s)", f, why[f]))
	}
	return "changes in these bound folders are not seen: " + strings.Join(list, ", ")
}

// inCheckout reports whether path, with its links resolved, is the app's
// checkout or lies in it.
func inCheckout(path, composeDir string, app model.App) bool {
	root, err := locate(checkoutRoot(composeDir, app.Path))
	if err != nil {
		return false
	}
	x, err := locate(path)
	return err == nil && within(x.res, root.res)
}

// markLocalEdits returns a copy of prev with every bind key that a LocalEdits
// path names set to bindEditedOnDisk, or nil when no key is affected. Only
// file binds: the reset replaces a file inside a bound directory with a new
// entry the container sees at once, so a directory bind is not stale.
func markLocalEdits(prev map[string]string, owner map[string][]string, composeDir string, edits []string) map[string]string {
	if len(edits) == 0 {
		return nil
	}
	var out map[string]string
	for f := range owner {
		full := filepath.Clean(filepath.Join(composeDir, f))
		for _, p := range edits {
			if filepath.Clean(p) != full {
				continue
			}
			if out == nil {
				out = make(map[string]string, len(prev)+1)
				for k, v := range prev {
					out[k] = v
				}
			}
			out[f] = bindEditedOnDisk
			break
		}
	}
	return out
}

// TrackedFile is a file git tracks in a bound folder: its path in that folder
// (slash-separated), and its mode and blob id, which change with its content.
type TrackedFile struct {
	Path string
	Mode string
	Blob string
}

// FolderTracker is a Source that can tell which files of a folder come from
// git. The result has a key for each of the folders (absolute paths) that lies
// below the root of the app's checkout; the others, and those of a source that
// is not git, have none.
type FolderTracker interface {
	TrackedFiles(ctx context.Context, app model.App, folders []string) (map[string][]TrackedFile, error)
}

// trackedPrefix starts the recorded state of a folder that git tracks, so it is
// never taken for a content hash.
const trackedPrefix = "git:"

// trackedFolders returns the state of the bound folders among files that lie in
// a git checkout. It covers only what git tracks in them: what a container
// writes into its own folder is not a change of the desired state, and the
// source resets the tracked files. A folder with nothing tracked is "", as a
// missing one, so docker making it is no drift. When git fails, every folder is
// bindUnknown and ok is false. why has the folders of the checkout that are not
// watched, with the reason.
func trackedFolders(ctx context.Context, src Source, app model.App, composeDir string, files []string) (state, why map[string]string, ok bool) {
	why = map[string]string{}
	tracker, isGit := src.(FolderTracker)
	if !isGit {
		return nil, why, true
	}
	links := map[string]bool{}
	var folders []string
	for _, f := range files {
		full := filepath.Join(composeDir, f)
		st, err := os.Lstat(full)
		if err != nil {
			continue
		}
		if st.Mode()&os.ModeSymlink != 0 {
			// A link to a folder is not watched (see hashBindFiles). It is listed
			// to know whether git tracks anything there.
			if st, err = os.Stat(full); err != nil {
				continue
			}
			links[full] = st.IsDir()
		}
		if st.IsDir() {
			folders = append(folders, full)
		}
	}
	if len(folders) == 0 {
		return nil, why, true
	}
	tracked, err := tracker.TrackedFiles(ctx, app, folders)
	state = map[string]string{}
	for _, f := range files {
		full := filepath.Join(composeDir, f)
		list, in := tracked[full]
		switch {
		case err != nil:
			if slices.Contains(folders, full) {
				state[f] = bindUnknown
				if inCheckout(full, composeDir, app) {
					why[f] = whyGit
				}
			}
		case links[full]:
			// The checkout's root is not listed, but git tracks files there.
			if len(list) > 0 || !in && inCheckout(full, composeDir, app) {
				why[f] = whyLink
			}
		case !in:
		default:
			now := trackedState(full, list)
			if now == bindUnknown {
				why[f] = whyTooBig
			}
			state[f] = withSecretEnv(ctx, app, composeDir, full, now)
		}
	}
	return state, why, err == nil
}

// withSecretEnv adds the content of the injected .env to the state of a folder
// that holds it: git does not track it, and only the source writes it, so a
// change is a new secret that the container has to read.
func withSecretEnv(ctx context.Context, app model.App, composeDir, folder, state string) string {
	if app.SecretEnv == "" || state == bindUnknown || !within(filepath.Join(composeDir, ".env"), folder) {
		return state
	}
	env, _ := hashBindFiles(ctx, composeDir, []string{".env"})
	if env[".env"] == bindUnknown {
		return bindUnknown
	}
	return trackedPrefix + strings.TrimPrefix(state, trackedPrefix) + "+" + env[".env"]
}

// trackedState is the recorded state of a folder that holds the tracked files
// list, with the limits of hashTree.
func trackedState(folder string, list []TrackedFile) string {
	if len(list) == 0 {
		return ""
	}
	if len(list) > maxTreeFiles {
		return bindUnknown
	}
	h := sha256.New()
	left := int64(maxTreeBytes)
	for _, f := range list {
		if st, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(f.Path))); err == nil {
			left -= st.Size()
		}
		if left < 0 {
			return bindUnknown
		}
		fmt.Fprintf(h, "%s %s %s\x00", f.Mode, f.Blob, f.Path)
	}
	return trackedPrefix + hex.EncodeToString(h.Sum(nil)[:12])
}

// replaceTreeHashes returns a copy of prev in which the content hash an older
// version recorded for a folder is replaced by its state in folders, or nil
// when there is none. The two cannot be compared, so it is no drift.
func replaceTreeHashes(prev, folders map[string]string) map[string]string {
	var out map[string]string
	for f, now := range folders {
		if now == bindUnknown || !isTreeHash(prev[f]) {
			continue
		}
		if out == nil {
			out = maps.Clone(prev)
		}
		out[f] = now
	}
	return out
}

// isTreeHash reports whether a recorded value is one of hashTree: 24 hex
// digits, where a single file has 12.
func isTreeHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 12
}

// hashBindFiles hashes bind paths under the compose directory. Directories
// are hashed as bounded trees (see hashTree) so small config/content
// directories — the seashore `./public` case — produce drift; oversized
// trees, transient read failures and paths not reached before ctx ended map to
// bindUnknown (no drift this pass); missing paths map to "" (reported as
// changed when a hash was recorded). A single file has no size limit. why has
// the reason of each directory that cannot be watched as it is.
func hashBindFiles(ctx context.Context, dir string, files []string) (out, why map[string]string) {
	out, why = map[string]string{}, map[string]string{}
	for _, rel := range files {
		if ctx.Err() != nil {
			out[rel] = bindUnknown
			continue
		}
		full := filepath.Join(dir, rel)
		st, err := os.Stat(full)
		if err == nil && st.IsDir() {
			h, err := hashTree(ctx, full)
			switch {
			case err == nil:
				out[rel] = h
				continue
			case errors.Is(err, errTreeTooBig):
				why[rel] = whyTooBig
			case errors.Is(err, os.ErrPermission):
				why[rel] = whyClosed
			case errors.Is(err, errNoContent):
				// A bind that is itself a link is for trackedFolders to tell.
				if st, err := os.Lstat(full); err == nil && st.IsDir() {
					why[rel] = whySpecial
				}
			}
			out[rel] = bindUnknown
			continue
		}
		h := sha256.New()
		if err == nil {
			_, err = hashContent(h, full, st, math.MaxInt64)
		}
		switch {
		case err == nil:
			out[rel] = hex.EncodeToString(h.Sum(nil)[:6])
		case os.IsNotExist(err):
			out[rel] = ""
		default:
			out[rel] = bindUnknown
		}
	}
	return out, why
}

// errNoContent is what hashContent returns for what is not a regular file.
var errNoContent = errors.New("not a regular file: no content to hash")

// isNull reports whether st is the null device.
func isNull(st os.FileInfo) bool {
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(null, st)
}

// hashContent streams the file at path, whose os.Stat is st, into h and returns
// its size; a file over limit is errTreeTooBig. Only regular files are read: a
// pipe or a device can block for ever. The null device counts as empty, as a
// masked config file is a link to it.
func hashContent(h io.Writer, path string, st os.FileInfo, limit int64) (int64, error) {
	switch {
	case isNull(st):
		return 0, nil
	case !st.Mode().IsRegular():
		return 0, errNoContent
	case st.Size() > limit:
		return 0, errTreeTooBig
	}
	// Not blocking, and checked again: the path may be a pipe since the stat.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if st, err = f.Stat(); err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, errNoContent
	}
	// The file may have grown since the stat: never read past the limit. The
	// next byte tells a file of exactly the limit from a longer one.
	n, err := io.Copy(h, io.LimitReader(f, limit))
	if err != nil || n < limit {
		return n, err
	}
	if more, _ := f.Read(make([]byte, 1)); more > 0 {
		return n, errTreeTooBig
	}
	return n, nil
}

// hashTree hashes a directory tree (sorted relative paths + contents).
// It is errTreeTooBig when the tree exceeds the limits, and errNoContent when it
// holds a link that leads to no file, a pipe or a socket: that is a folder a program writes to as it runs, and its lock and pid
// files would be drift after every start.
func hashTree(ctx context.Context, root string) (string, error) {
	h := sha256.New()
	files, left := 0, int64(maxTreeBytes)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			h.Write([]byte(rel))
			h.Write([]byte{0})
			return nil
		}
		files++
		if files > maxTreeFiles {
			return errTreeTooBig
		}
		st, err := os.Stat(path)
		if err != nil {
			if (os.IsNotExist(err) || errors.Is(err, syscall.ELOOP)) && d.Type()&os.ModeSymlink != 0 {
				return errNoContent
			}
			return err
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		n, err := hashContent(h, path, st, left)
		if err != nil {
			return err
		}
		left -= n
		h.Write([]byte{0})
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:12]), nil
}

// bindDriftItems compares recorded vs current hashes and returns one diff
// item per affected service. Files with no recorded hash are baselines, not
// drift.
func bindDriftItems(prev, cur map[string]string, owner map[string][]string) []model.DiffItem {
	files := make([]string, 0, len(owner))
	for f := range owner {
		files = append(files, f)
	}
	sort.Strings(files)
	var out []model.DiffItem
	for _, f := range files {
		old, recorded := prev[f]
		now := cur[f]
		if !recorded {
			continue // first sight: baseline, not drift
		}
		// Transient unknown hashes (unreadable right now, oversized tree):
		// never count as drift, and never overwrite a known baseline.
		if now == bindUnknown || old == bindUnknown {
			continue
		}
		drifted := (now == "" && old != "") || (now != "" && old != now)
		if !drifted {
			continue
		}
		why := fmt.Sprintf("file %s changed since last apply", f)
		field := "file"
		switch {
		case old == bindEditedOnDisk:
			why = fmt.Sprintf("file %s was edited on disk; the container may still have the edited copy", f)
			field = model.FieldBindEdited
		case now == "":
			why = fmt.Sprintf("file %s disappeared", f)
		}
		for _, svc := range owner[f] {
			out = append(out, model.DiffItem{Service: svc, Type: model.DiffUpdate, Reason: why,
				Changes: []model.FieldChange{{Field: field, Keys: []string{f}}}})
		}
	}
	sortDiff(out)
	return out
}
