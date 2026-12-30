package draft

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxFileSize caps one draft file (text only).
const MaxFileSize = 1 << 20

// Perm is the permission set of a working folder. Gid < 0 leaves the group
// alone; a group (drafts.group) sets setgid dirs and group-writable files.
type Perm struct {
	Dir, File os.FileMode
	Gid       int
}

// DefaultPerm is the owner-only set: dirs 0750, files 0640 (umask applies).
func DefaultPerm() Perm { return Perm{Dir: 0o750, File: 0o640, Gid: -1} }

// GroupPerm is the shared set for a group: setgid dirs 2770, files 0660.
func GroupPerm(gid int) Perm { return Perm{Dir: os.ModeSetgid | 0o770, File: 0o660, Gid: gid} }

// Folder is one draft's working folder. Every operation opens it as an
// os.Root (withRoot), so a path cannot leave the folder through a symlink.
// Files are opened with O_NOFOLLOW and checked on the open descriptor, and
// modes and groups are set on that descriptor, never by path.
type Folder struct {
	Root string
	Perm Perm
}

// Info is one entry of a folder listing.
type Info struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

// FileState is one file of a folder at a moment: its git blob id (what a seal
// stores) and the bytes the id was computed from.
// A seal writes these bytes, not what is on disk when git runs.
type FileState struct {
	Path string
	Sha  string
	Size int64
	data []byte
}

// Content is the bytes the snapshot read (what a seal stores).
func (f FileState) Content() []byte { return f.data }

// CleanPath checks a relative draft path: non-empty, no absolute start, no
// ".." component, no control characters, and no .env* component (secrets go
// in secretEnv). It returns the slash-separated clean form.
func CleanPath(rel string) (string, error) {
	if rel == "" {
		return "", Invalid("empty path")
	}
	if strings.ContainsAny(rel, "\\") || path.IsAbs(rel) || strings.HasPrefix(rel, "/") {
		return "", Invalid("path %q: want a relative path inside the draft", rel)
	}
	if hasHidden(rel) {
		return "", Invalid("path %q: control or format characters are not allowed in names", rel)
	}
	for _, part := range strings.Split(rel, "/") {
		switch {
		case part == "..":
			return "", Invalid("path %q: .. is not allowed", rel)
		case isEnvName(part):
			return "", Invalid("path %q: .env files are not editable here; put secrets in secretEnv", rel)
		}
	}
	clean := path.Clean(rel)
	if clean == "." {
		return "", Invalid("path %q: not a file or folder inside the draft", rel)
	}
	return clean, nil
}

// hiddenRune is a character that can hide or move text on a terminal: a
// control character (ESC, CR, DEL, C1) or a format character (bidi overrides
// and isolates, zero-width, BOM). Names and seal messages may not carry one.
func hiddenRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// hasHidden reports whether s has a hiddenRune.
func hasHidden(s string) bool {
	for _, r := range s {
		if hiddenRune(r) {
			return true
		}
	}
	return false
}

// isEnvName is a .env file or folder name: any case, any suffix (.env,
// .ENV, .Env.prod).
func isEnvName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), ".env")
}

// IsEnvPath reports whether a slash-separated path has a .env* component: a
// file the copy of an app's folder leaves out.
func IsEnvPath(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if isEnvName(part) {
			return true
		}
	}
	return false
}

// checkEnvPath refuses a sealable path with a .env component.
func checkEnvPath(rel string) error {
	for _, part := range strings.Split(rel, "/") {
		if isEnvName(part) {
			return Invalid("%s: .env files cannot be sealed; put secrets in secretEnv", rel)
		}
	}
	return nil
}

// withRoot runs fn with the folder opened as an os.Root. Every path fn gives
// resolves inside the folder: an escape through a symlink is an error.
func (f Folder) withRoot(fn func(root *os.Root) error) error {
	root, err := os.OpenRoot(f.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	return fn(root)
}

// checkParents checks every folder above clean is a real folder (not a
// symlink). A missing one is ErrNotExist.
func checkParents(root *os.Root, clean string) error {
	parts := strings.Split(clean, "/")
	for i := 0; i < len(parts)-1; i++ {
		cur := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(cur)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return Invalid("path %q: symlinks are not followed", clean)
		}
		if !info.IsDir() {
			return Invalid("path %q: %s is not a folder", clean, cur)
		}
	}
	return nil
}

// readFile opens the regular file clean under root without following a
// symlink, checks the open file (regular, size cap, one link) and returns
// its bytes. The text check is the caller's.
func readFile(root *os.Root, clean string) ([]byte, error) {
	if err := checkParents(root, clean); err != nil {
		return nil, err
	}
	link, err := root.Lstat(clean)
	if err != nil {
		return nil, err
	}
	if link.Mode()&fs.ModeSymlink != 0 {
		return nil, Invalid("path %q: symlinks are not followed", clean)
	}
	fd, err := root.OpenFile(clean, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // a fifo would block the open
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, Invalid("path %q: symlinks are not followed", clean)
		}
		return nil, err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkOpened(clean, info); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(fd, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, Invalid("path %q: the limit is %d bytes", clean, MaxFileSize)
	}
	return data, nil
}

// checkOpened refuses an open file that is not a regular file of the size
// cap, or that has another name (a hard link reaches outside the folder).
func checkOpened(clean string, info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return Invalid("path %q is not a file", clean)
	}
	if info.Size() > MaxFileSize {
		return Invalid("path %q: %d bytes, the limit is %d", clean, info.Size(), MaxFileSize)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && uint64(st.Nlink) > 1 {
		return Invalid("path %q: hard links are not followed", clean)
	}
	return nil
}

// Init creates the root folder with the folder permissions.
func (f Folder) Init() error {
	if err := os.MkdirAll(filepath.Dir(f.Root), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(f.Root, f.Perm.Dir); err != nil {
		return err
	}
	d, err := os.Open(f.Root)
	if err != nil {
		return err
	}
	defer d.Close()
	return setModeGroup(d, f.Perm, f.Perm.Dir)
}

// setModeGroup sets mode and, when the Perm names one, the group on an open
// file or folder. Umask can strip bits from a create, so the mode is set here.
func setModeGroup(fd *os.File, perm Perm, mode os.FileMode) error {
	if err := fd.Chmod(mode); err != nil {
		return err
	}
	if perm.Gid >= 0 {
		return fd.Chown(-1, perm.Gid)
	}
	return nil
}

// List returns every entry under the folder, sorted by path. Symlinks and
// special files are an error.
func (f Folder) List() ([]Info, error) {
	var out []Info
	err := f.withRoot(func(root *os.Root) error {
		return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == "." {
				return nil
			}
			switch {
			case d.Type()&fs.ModeSymlink != 0:
				return Invalid("%s is a symlink: symlinks are not followed", p)
			case d.IsDir():
				out = append(out, Info{Path: p, Dir: true})
			case d.Type().IsRegular():
				info, err := d.Info()
				if err != nil {
					return err
				}
				out = append(out, Info{Path: p, Size: info.Size()})
			default:
				return Invalid("%s is not a regular file", p)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// linesReadCap is the most that one Lines call reads: a folder that cannot be
// sealed can hold the data of a running app.
const linesReadCap = 16 << 20

// linesFilesCap is the most files that one Lines call opens.
const linesFilesCap = 500

// Lines counts the lines of the listed files, by path. It leaves out the ones
// that cannot be read as a draft's file (too large, not text, a link), and
// those past linesReadCap or linesFilesCap.
func (f Folder) Lines(infos []Info) map[string]int {
	out := map[string]int{}
	_ = f.withRoot(func(root *os.Root) error {
		left, files := int64(linesReadCap), linesFilesCap
		for _, in := range infos {
			if files == 0 {
				break
			}
			if in.Dir || in.Size > MaxFileSize || in.Size > left {
				continue
			}
			data, err := readFile(root, in.Path)
			left -= int64(len(data))
			files--
			if err == nil && checkText(in.Path, data) == nil {
				out[in.Path] = LineCount(data)
			}
		}
		return nil
	})
	return out
}

// LineCount is how many lines data has; a last one with no line break counts.
func LineCount(data []byte) int {
	n := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// Read returns a file's content and its version.
func (f Folder) Read(rel string) ([]byte, string, error) {
	clean, err := CleanPath(rel)
	if err != nil {
		return nil, "", err
	}
	var data []byte
	err = f.withRoot(func(root *os.Root) error {
		var err error
		data, err = readFile(root, clean)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	if err := checkText(rel, data); err != nil {
		return nil, "", err
	}
	return data, Version(data), nil
}

// Write replaces a file atomically. expect is the version the caller read:
// "" means the file must not exist yet. A mismatch is ErrConflict. The new
// version is returned. The parent folder must exist.
func (f Folder) Write(rel string, data []byte, expect string) (string, error) {
	clean, err := CleanPath(rel)
	if err != nil {
		return "", err
	}
	if len(data) > MaxFileSize {
		return "", Invalid("path %q: %d bytes, the limit is %d", rel, len(data), MaxFileSize)
	}
	if err := checkText(rel, data); err != nil {
		return "", err
	}
	err = f.withRoot(func(root *os.Root) error {
		cur, err := currentVersion(root, clean)
		if err != nil {
			return err
		}
		if cur != expect {
			return ErrConflict
		}
		return putFile(root, clean, data, f.Perm)
	})
	if err != nil {
		return "", err
	}
	return Version(data), nil
}

// currentVersion is the version of a file under root, "" when it does not
// exist.
func currentVersion(root *os.Root, clean string) (string, error) {
	data, err := readFile(root, clean)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return Version(data), nil
}

// putFile writes clean atomically: a temp file (stageFile) renamed over
// clean. The parent must be a real folder that exists.
func putFile(root *os.Root, clean string, data []byte, perm Perm) error {
	if err := checkParents(root, clean); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Invalid("path %q: parent folder does not exist", clean)
		}
		return err
	}
	tmp, err := stageFile(root, path.Dir(clean), data, perm)
	if err != nil {
		return err
	}
	if err := root.Rename(tmp, clean); err != nil {
		root.Remove(tmp)
		return err
	}
	return nil
}

// tmpPrefix starts the names of stageFile's temp files.
const tmpPrefix = ".seagull-tmp-"

// stageFile writes data to a new temp file in dir and returns its path: made
// with O_EXCL and no symlink following, its mode and group set on its
// descriptor. On an error no file is left.
func stageFile(root *os.Root, dir string, data []byte, perm Perm) (tmp string, err error) {
	tmp = path.Join(dir, tmpPrefix+strconv.FormatInt(time.Now().UnixNano(), 36))
	fd, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm.File)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			root.Remove(tmp)
		}
	}()
	if _, err = fd.Write(data); err != nil {
		fd.Close()
		return "", err
	}
	if err = setModeGroup(fd, perm, perm.File); err != nil {
		fd.Close()
		return "", err
	}
	return tmp, fd.Close()
}

// Remove deletes a file or an empty folder.
func (f Folder) Remove(rel string) error {
	clean, err := CleanPath(rel)
	if err != nil {
		return err
	}
	err = f.withRoot(func(root *os.Root) error {
		if err := checkParents(root, clean); err != nil {
			return err
		}
		info, err := root.Lstat(clean)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return Invalid("path %q: symlinks are not followed", clean)
		}
		if info.IsDir() {
			entries, err := fs.ReadDir(root.FS(), clean)
			if err != nil {
				return err
			}
			if len(entries) > 0 {
				return Invalid("folder %q is not empty: remove its files first", rel)
			}
		}
		return root.Remove(clean)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// mkdirParents creates the missing folders above clean.
func mkdirParents(root *os.Root, clean string, perm Perm) error {
	cur := ""
	for _, part := range strings.Split(path.Dir(clean), "/") {
		if part == "." || part == "" {
			continue
		}
		cur = path.Join(cur, part)
		info, err := root.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := mkdirOne(root, cur, perm); err != nil {
				return err
			}
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			return Invalid("path %q: symlinks are not followed", cur)
		case !info.IsDir():
			return Invalid("path %q: %s is not a folder", clean, cur)
		}
	}
	return nil
}

// mkdirOne creates one folder under root. Its mode and group are set on the
// new folder's own descriptor (O_NOFOLLOW), not by path.
func mkdirOne(root *os.Root, clean string, perm Perm) error {
	if _, err := root.Lstat(clean); err == nil {
		return Invalid("path %q already exists", clean)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.Mkdir(clean, perm.Dir); err != nil {
		return err
	}
	fd, err := root.OpenFile(clean, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer fd.Close()
	return setModeGroup(fd, perm, perm.Dir)
}

// Mkdir creates a folder whose parent exists.
func (f Folder) Mkdir(rel string) error {
	clean, err := CleanPath(rel)
	if err != nil {
		return err
	}
	return f.withRoot(func(root *os.Root) error {
		if err := checkParents(root, clean); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return Invalid("path %q: parent folder does not exist", rel)
			}
			return err
		}
		return mkdirOne(root, clean, f.Perm)
	})
}

// restoreStaged runs in a restore between staging the files and changing the
// folder. Tests write there.
var restoreStaged = func() {}

// restore makes files the folder's only files, creating their missing folders
// and removing a folder that stands where one of them goes. Used by rollback.
// Every new file is first written under a temp name beside its place, and
// every folder to remove from is tried, so a refusal (a .env file, a symlink,
// no permission, a full disk) comes before the folder's files change.
func (f Folder) restore(files map[string][]byte) error {
	cur, err := f.List()
	if err != nil {
		return err
	}
	for p := range files {
		// v0.17.0 sealed names with a backslash: they can go back.
		if _, err := CleanPath(strings.ReplaceAll(p, "\\", "_")); err != nil {
			return err
		}
	}
	dirs := map[string]bool{".": true} // the folders that are there now
	var gone []string                  // to remove, a folder before what is in it
	for _, in := range cur {
		if in.Dir {
			dirs[in.Path] = true
		}
		if _, keep := files[in.Path]; keep && !in.Dir || in.Dir && !underFile(files, in.Path) {
			continue
		}
		if _, err := CleanPath(in.Path); err != nil {
			return Invalid("the seal does not have %q and rollback cannot remove it: move it out of the draft first", in.Path)
		}
		gone = append(gone, in.Path)
	}
	return f.withRoot(func(root *os.Root) error {
		staged := map[string]string{} // the temp file of each file
		defer func() {
			for _, tmp := range staged {
				root.Remove(tmp)
			}
		}()
		for p, data := range files {
			dir := path.Dir(p)
			for !dirs[dir] {
				dir = path.Dir(dir)
			}
			tmp, err := stageFile(root, dir, data, f.Perm)
			if err != nil {
				return err
			}
			staged[p] = tmp
		}
		tried := map[string]bool{}
		for _, p := range gone {
			dir := path.Dir(p)
			if tried[dir] {
				continue
			}
			tried[dir] = true
			tmp, err := stageFile(root, dir, nil, f.Perm)
			if err != nil {
				return err
			}
			if err := root.Remove(tmp); err != nil {
				return err
			}
		}
		// Someone may have written meanwhile: a file more in a folder that must
		// go would stop the removal half way.
		restoreStaged()
		now, err := f.List()
		if err != nil {
			return err
		}
		now = slices.DeleteFunc(now, func(in Info) bool { return strings.HasPrefix(path.Base(in.Path), tmpPrefix) })
		if !slices.EqualFunc(cur, now, func(a, b Info) bool { return a.Path == b.Path && a.Dir == b.Dir }) {
			return Invalid("files were added or removed in the draft during the rollback: nothing was changed, try again")
		}
		for _, p := range slices.Backward(gone) {
			if err := f.Remove(p); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		for p, tmp := range staged {
			if err := mkdirParents(root, p, f.Perm); err != nil {
				return err
			}
			if err := root.Rename(tmp, p); err != nil {
				return err
			}
			delete(staged, p)
		}
		return nil
	})
}

// underFile reports whether p, or a folder above it, is one of files.
func underFile(files map[string][]byte, p string) bool {
	for ; p != "."; p = path.Dir(p) {
		if _, ok := files[p]; ok {
			return true
		}
	}
	return false
}

// Snapshot is the folder's files with their git blob ids, sorted by path. A
// seal commits exactly this set, from the bytes read here. Symlinks, hard
// links, special files, .env* files and non-text or oversize files are an
// error: they cannot be sealed.
func (f Folder) Snapshot() ([]FileState, error) {
	var out []FileState
	err := f.withRoot(func(root *os.Root) error {
		return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == "." {
				return nil
			}
			if err := checkEnvPath(p); err != nil {
				return err
			}
			if hasHidden(p) {
				return Invalid("%q: control or format characters in a name cannot be sealed", p)
			}
			if strings.Contains(p, "\\") {
				return Invalid("%s: a name with a backslash cannot be sealed: rename it", p)
			}
			if base := path.Base(p); strings.EqualFold(base, ".git") || strings.EqualFold(base, "git~1") {
				return Invalid("%s: git does not store a file or folder of this name: move it out of the draft", p)
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return Invalid("%s is not a regular file (symlinks are not followed)", p)
			}
			data, err := readFile(root, p)
			if err != nil {
				return err
			}
			if err := checkText(p, data); err != nil {
				return err
			}
			out = append(out, FileState{Path: p, Sha: BlobSha(data), Size: int64(len(data)), data: data})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// State is the token of a folder snapshot: a sha256 over every path and blob
// id. A seal names the token its preview showed; a changed folder refuses.
func State(files []FileState) string {
	var b bytes.Buffer
	for _, f := range files {
		b.WriteString(f.Sha + " " + f.Path + "\n")
	}
	return Version(b.Bytes())
}

// Token is the seal token of a preview: the folder State and the branch head
// the preview's changes were computed against ("" before the first seal).
// A seal after another seal, or with a changed folder, refuses.
func Token(files []FileState, head string) string {
	return Version([]byte(State(files) + "\n" + head))
}

// BlobSha is the git object id of a blob with this content.
func BlobSha(data []byte) string {
	h := sha1.New()
	h.Write([]byte("blob " + strconv.Itoa(len(data)) + "\x00"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// checkText refuses content that is not UTF-8 text: invalid UTF-8, or a
// control character other than tab, LF and CR (ESC could move the cursor or
// hide a line in the diff a person reads before sealing).
func checkText(rel string, data []byte) error {
	if !utf8.Valid(data) {
		return Invalid("path %q: text files only", rel)
	}
	for _, r := range string(data) {
		if r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return Invalid("path %q: control character U+%04X: text files only", rel, r)
		}
	}
	return nil
}
