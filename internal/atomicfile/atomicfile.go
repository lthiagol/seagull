// Package atomicfile replaces the files seagull keeps: a reader, or a start
// after a power cut, finds the old file or the new one, never a part of one.
package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// syncFile flushes a file or a folder to disk. Tests replace it to see the
// order of the calls and to make one fail.
var syncFile = (*os.File).Sync

// Write replaces path with data. The folder must exist. On an error the old
// file is still in place and no temp file is left.
func Write(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".seagull-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed into place
	if err := Fill(tmp, data, mode, nil); err != nil {
		return err
	}
	return Rename(tmp.Name(), path)
}

// Fill writes data to the new temp file f with the given mode, syncs it to disk
// and closes it. own, when set, gives it its owner before the data is in it. For
// a caller that has something to do before Rename; it removes f itself.
func Fill(f *os.File, data []byte, mode fs.FileMode, own func() error) error {
	err := f.Chmod(mode)
	if err == nil && own != nil {
		err = own()
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = syncFile(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Rename puts the filled temp file tmp in the place of path and syncs the
// folder, which makes the rename last. An error of that sync is not reported:
// the file is already replaced, and some filesystems refuse to sync a folder.
func Rename(tmp, path string) error {
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = syncFile(d)
		d.Close()
	}
	return nil
}

// KeepOwner calls chown with the owner and group of fi, the file about to be
// replaced. A service user cannot give a root-owned file to root, so when the
// owner change is refused the group alone is kept: that is what the config's
// group access depends on. EPERM from that is ignored too; the new file then
// keeps the process's own owner and group.
func KeepOwner(fi fs.FileInfo, chown func(uid, gid int) error) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	err := chown(int(st.Uid), int(st.Gid))
	if errors.Is(err, syscall.EPERM) {
		err = chown(-1, int(st.Gid))
	}
	if errors.Is(err, syscall.EPERM) {
		return nil
	}
	return err
}
