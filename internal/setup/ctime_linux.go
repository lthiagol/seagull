package setup

import (
	"io/fs"
	"syscall"
	"time"
)

// changeTime is when the file was last put in place. Not its mtime: `mv` and
// `cp -p` keep the old one, so a rollback would look older than the service.
func changeTime(fi fs.FileInfo) time.Time {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Unix())
	}
	return fi.ModTime()
}
