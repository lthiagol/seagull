package skill

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lthiagol/seagull/internal/atomicfile"
)

// file is the skill document's name inside <skills dir>/seagull/.
const file = "SKILL.md"

// marker is the frontmatter line that makes a file seagull's: only such a
// file is replaced by -force or removed by uninstall.
const marker = "generated-by: seagull"

// Skip is an uninstall that left a path alone: nothing installed there, or a
// file seagull did not make.
type Skip struct {
	Path   string
	Reason string
}

func (s *Skip) Error() string { return s.Path + ": " + s.Reason }

// generated reports whether data is a skill file seagull wrote: the marker is
// a line of its frontmatter.
func generated(data []byte) bool {
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) == 0 || string(bytes.TrimSpace(lines[0])) != "---" {
		return false
	}
	for _, l := range lines[1:] {
		switch string(bytes.TrimSpace(l)) {
		case "---":
			return false
		case marker:
			return true
		}
	}
	return false
}

// Install writes the skill into a's skills dir (the project one when project
// is set), as <dir>/seagull/SKILL.md, and returns that path. A file that
// already exists is replaced only with force, and only when seagull made it.
// Symlinks are never written through. Directories are created 0755, the file
// is 0644.
func Install(a Agent, p Paths, project, force bool, version string) (string, error) {
	base, err := a.Dir(p, project)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, Name)
	path := filepath.Join(dir, file)
	if fi, err := os.Lstat(dir); err == nil && (fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir()) {
		return "", fmt.Errorf("%s is not a plain directory; refusing to write there", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "", err
	case !fi.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file; refusing to replace it", path)
	default:
		old, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if !generated(old) {
			return "", fmt.Errorf("%s exists and was not made by seagull; move it aside to install", path)
		}
		if !force {
			return "", fmt.Errorf("%s exists; use -force to replace it", path)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return path, atomicfile.Write(path, []byte(Render(version)), 0o644)
}

// Uninstall removes a's seagull skill file, then its seagull dir when that is
// empty, and returns the removed path. A path that is not installed, or holds
// a file seagull did not make, is left alone and reported as a *Skip.
func Uninstall(a Agent, p Paths, project bool) (string, error) {
	base, err := a.Dir(p, project)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, Name)
	path := filepath.Join(dir, file)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", &Skip{path, "not installed"}
	}
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return "", &Skip{path, "not a plain directory"}
	}
	fi, err = os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", &Skip{path, "not installed"}
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", &Skip{path, "not a regular file"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !generated(data) {
		return "", &Skip{path, "not made by seagull"}
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	_ = os.Remove(dir) // fails, harmlessly, while other files remain
	return path, nil
}
