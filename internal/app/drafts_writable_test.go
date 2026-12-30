package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDraftsDirWritable(t *testing.T) {
	t.Run("missing dir is fine", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "drafts")
		if err := draftsDirWritable(dir); err != nil {
			t.Fatalf("missing dir: %v", err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the check must not create the dir: %v", err)
		}
	})

	t.Run("writable dir leaves no probe", func(t *testing.T) {
		dir := t.TempDir()
		if err := draftsDirWritable(dir); err != nil {
			t.Fatalf("writable dir: %v", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("probe left behind: %v", entries)
		}
	})

	t.Run("read-only dir is an error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes to a 0500 dir")
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		if err := draftsDirWritable(dir); err == nil {
			t.Fatal("read-only dir: want an error")
		}
	})
}

func TestDraftsWriteErrHint(t *testing.T) {
	dir := "/srv/seagull/drafts"
	for name, cause := range map[string]error{
		"EROFS":  syscall.EROFS,
		"EACCES": syscall.EACCES,
	} {
		err := draftsWriteErr(dir, &fs.PathError{Op: "mkdir", Path: dir + "/x", Err: cause})
		for _, want := range []string{"not writable by seagull", "ReadWritePaths=" + dir, cause.Error()} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q, want it to contain %q", name, err, want)
			}
		}
		if !errors.Is(err, cause) {
			t.Errorf("%s: the original error is not wrapped: %v", name, err)
		}
	}

	plain := &fs.PathError{Op: "mkdir", Path: dir + "/x", Err: syscall.ENOSPC}
	if got := draftsWriteErr(dir, plain); got != plain {
		t.Errorf("unrelated error = %q, want it unchanged", got)
	}
}
