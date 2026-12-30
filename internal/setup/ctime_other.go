//go:build !linux

package setup

import (
	"io/fs"
	"time"
)

// changeTime is the mtime: systemd hosts, the only ones setup is for, are Linux.
func changeTime(fi fs.FileInfo) time.Time { return fi.ModTime() }
