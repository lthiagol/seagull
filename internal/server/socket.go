package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Listen opens the unix socket at path with perm mode (0600, or 0660 for a
// group that may attach). A missing parent dir is created 0700; an existing
// one is never changed, and must be a directory owned by us and not group- or
// world-writable (a symlinked parent is resolved and its target checked).
// Servers serialize on an exclusive flock of <path>.lock, held until the
// listener is closed. The socket is bound in a private temp dir and renamed
// into place, and chmodded to mode before that, so it is never looser than
// asked. A socket a live server answers on is an error; a dead one is
// removed; any other file at path is refused.
func Listen(path string, mode os.FileMode) (net.Listener, error) {
	dir, err := socketDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	final := filepath.Join(dir, filepath.Base(path))
	// Both final and the temp bind path <dir>/.oXXXXXX/s must fit sun_path.
	limit := len(syscall.RawSockaddrUnix{}.Path)
	if n := max(len(final), len(dir)+len("/.o123456/s")); n >= limit {
		return nil, fmt.Errorf("socket path too long (%d bytes, max %d): %s", n, limit-1, path)
	}
	lock, err := lockSocket(final + ".lock")
	if err != nil {
		return nil, err
	}
	ln, err := listenLocked(path, final, dir, mode.Perm())
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &lockedListener{Listener: ln, path: final, lock: lock}, nil
}

// lockSocket takes the exclusive server lock, or reports who holds it.
func lockSocket(lpath string) (*os.File, error) {
	fd, err := syscall.Open(lpath, syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("socket lock %s: %w", lpath, err)
	}
	f := os.NewFile(uintptr(fd), lpath)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another seagull serve holds %s", lpath)
		}
		return nil, fmt.Errorf("socket lock %s: %w", lpath, err)
	}
	return f, nil
}

// listenLocked binds the socket at final (in the resolved dir) with mode; the
// caller holds the server lock.
func listenLocked(path, final, dir string, mode os.FileMode) (net.Listener, error) {
	if fi, err := os.Lstat(final); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s: exists and is not a socket", path)
		}
		if c, err := net.DialTimeout("unix", final, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s: another seagull serve is running", path)
		}
		if err := os.Remove(final); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	tmp, err := shortTempDir(dir)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	tpath := filepath.Join(tmp, "s")
	ln, err := net.Listen("unix", tpath)
	if err != nil {
		return nil, err
	}
	// The listener would unlink tpath on Close; the file lives at final now.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(tpath, mode); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Rename(tpath, final); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// shortTempDir creates <dir>/.oXXXXXX (6 random chars) mode 0700; the name
// is kept short so the bind path fits sun_path.
func shortTempDir(dir string) (string, error) {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	for i := 0; ; i++ {
		var b [6]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		for j := range b {
			b[j] = chars[int(b[j])%len(chars)]
		}
		tmp := filepath.Join(dir, ".o"+string(b[:]))
		err := os.Mkdir(tmp, 0o700)
		if err == nil {
			return tmp, os.Chmod(tmp, 0o700)
		}
		if !os.IsExist(err) || i == 9 {
			return "", err
		}
	}
}

// lockedListener removes the socket and releases the server lock on Close,
// in that order, so a removal never hits a successor's socket.
type lockedListener struct {
	net.Listener
	path string
	lock *os.File
	once sync.Once
	err  error
}

func (l *lockedListener) Close() error {
	l.once.Do(func() {
		l.err = l.Listener.Close()
		_ = os.Remove(l.path)
		l.lock.Close()
	})
	return l.err
}

// socketDir creates dir (and missing ancestors) 0700, or checks that an
// existing dir is private enough to hold the socket. It returns dir with
// symlinks resolved; the checks apply to that target.
func socketDir(dir string) (string, error) {
	if err := makeSocketDir(dir); err != nil {
		return "", err
	}
	rdir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("socket dir %s: %w", dir, err)
	}
	fi, err := os.Stat(rdir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("socket dir %s: not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return "", fmt.Errorf("socket dir %s: not owned by uid %d", dir, os.Geteuid())
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("socket dir %s: group- or world-writable (mode %o)", dir, fi.Mode().Perm())
	}
	return rdir, nil
}

// makeSocketDir creates a missing dir and its missing ancestors 0700.
func makeSocketDir(dir string) error {
	_, err := os.Stat(dir)
	if os.IsNotExist(err) {
		var created []string
		for d := dir; ; d = filepath.Dir(d) {
			if _, err := os.Lstat(d); err == nil || filepath.Dir(d) == d {
				break
			}
			created = append(created, d)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for _, d := range created {
			if err := os.Chmod(d, 0o700); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

// Serve serves h on the socket at path until ctx is done, then shuts down
// gracefully (open watch streams are cut) and removes the socket file.
func Serve(ctx context.Context, path string, h http.Handler) error {
	ln, err := Listen(path, 0o600)
	if err != nil {
		return err
	}
	return ServeOn(ctx, ln, h)
}

// shutdownWait is how long requests in flight get to end at shutdown. A var so
// tests can shrink it.
var shutdownWait = 5 * time.Second

// unusedConns are the connections that sent no request yet. Shutdown would wait
// for them until they are 5 s old, and a client may open a spare one at any
// time, so they are closed instead.
type unusedConns struct {
	mu       sync.Mutex
	conns    map[net.Conn]bool
	stopping bool
}

// track is the server's ConnState hook.
func (u *unusedConns) track(c net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case state != http.StateNew:
		delete(u.conns, c)
	case u.stopping: // accepted just before the listener closed
		c.Close()
	default:
		u.conns[c] = true
	}
}

// close closes the unused connections, and any that still arrives.
func (u *unusedConns) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopping = true
	for c := range u.conns {
		c.Close()
	}
}

// ServeOn is Serve on a listener that Listen opened. A request that outlasts
// the shutdown is cut: the stop was asked for, so that is no error.
func ServeOn(ctx context.Context, ln net.Listener, h http.Handler) error {
	var err error
	unused := &unusedConns{conns: map[net.Conn]bool{}}
	srv := &http.Server{Handler: h, ConnState: unused.track, ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return context.WithValue(ctx, serveCtxKey{}, ctx) }}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		unused.close()
		sctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
		err = srv.Shutdown(sctx)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			err = srv.Close()
		}
		<-done
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}
