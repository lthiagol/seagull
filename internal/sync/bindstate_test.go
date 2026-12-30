package sync

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// hashSoon is hashBindFiles for paths that could block it.
func hashSoon(t *testing.T, dir string, files ...string) map[string]string {
	t.Helper()
	done := make(chan map[string]string, 1)
	go func() {
		got, _ := hashBindFiles(context.Background(), dir, files)
		done <- got
	}()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("hashing blocked")
		return nil
	}
}

// The recorded hashes outlive an upgrade: another hash for the same files would
// recreate every service that binds them. The values are those of v0.17.0.
func TestBindHashesStayValid(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"app.conf":          "port = 80\n",
		"empty":             "",
		"public/index.html": "<p>hi</p>",
		"public/css/a.css":  "p { color: red; }",
		"public/none":       "",
		"links/real":        "x",
		"dirlink/a":         "a",
	})
	symlink(t, "app.conf", filepath.Join(dir, "link.conf"))
	symlink(t, "/dev/null", filepath.Join(dir, "null.conf"))
	symlink(t, "../app.conf", filepath.Join(dir, "links", "file"))
	symlink(t, "/dev/null", filepath.Join(dir, "links", "null"))
	symlink(t, "public", filepath.Join(dir, "linkdir"))
	symlink(t, "../public", filepath.Join(dir, "dirlink", "sub"))

	want := map[string]string{
		"./app.conf":  "01ea9bc79534",
		"./empty":     "e3b0c44298fc",
		"./link.conf": "01ea9bc79534",
		"./null.conf": "e3b0c44298fc",
		"./public":    "4b8ba3d40c306cc436cefbb1",
		"./links":     "cab54052d30b96cd9107dd5f",
		"./linkdir":   bindUnknown,
		"./dirlink":   bindUnknown,
		"./gone":      "",
	}
	var files []string
	for f := range want {
		files = append(files, f)
	}
	if got := hashSoon(t, dir, files...); !maps.Equal(got, want) {
		t.Fatalf("hashes = %q\nwant %q", got, want)
	}
}

// Pipes, sockets and devices are never read, and a tree that holds one is not
// watched: a program that writes there as it runs is not drift. The null device
// is the exception (see TestBindHashesStayValid).
func TestBindSpecialFilesAreNotRead(t *testing.T) {
	// A socket path has a short limit: not t.TempDir, which has the test's name.
	dir, err := os.MkdirTemp("", "bind")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	writeFiles(t, dir, map[string]string{"pipes/app.conf": "a", "socks/app.conf": "a", "devs/app.conf": "a"})
	if err := syscall.Mkfifo(filepath.Join(dir, "pipes", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "socks", "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	symlink(t, "/dev/zero", filepath.Join(dir, "devs", "zero"))
	symlink(t, "pipes/pipe", filepath.Join(dir, "link"))

	paths := []string{"./pipes", "./socks", "./devs", "./pipes/pipe", "./socks/sock", "./devs/zero", "./link"}
	for p, h := range hashSoon(t, dir, paths...) {
		if h != bindUnknown {
			t.Errorf("%s = %q, want unknown", p, h)
		}
	}
}

// A file that became a pipe after its stat does not block.
func TestHashContentOfAFileReplacedByAPipe(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"conf": "a"})
	path := filepath.Join(dir, "conf")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := hashContent(&strings.Builder{}, path, st, 100); done <- err }()
	select {
	case err := <-done:
		if err != errNoContent {
			t.Fatalf("err = %v, want %v", err, errNoContent)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("hashing blocked")
	}
}

// The folders come sorted: in another order the same warning would be a new
// event.
func TestUnwatchedWarningIsSorted(t *testing.T) {
	why := map[string]string{}
	var list []string
	for i := range 30 {
		f := fmt.Sprintf("./d%02d", i)
		why[f] = whyLink
		list = append(list, f+" (it is a link)")
	}
	want := "changes in these bound folders are not seen: " + strings.Join(list, ", ")
	if got := unwatchedWarning(why); got != want {
		t.Fatalf("warning = %q\nwant %q", got, want)
	}
}

// A tree of exactly the byte limit is watched, one byte more is not.
func TestTreeByteLimit(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"data/a": strings.Repeat("a", maxTreeBytes-10),
		"data/b": strings.Repeat("b", 10),
	})
	if _, err := hashTree(context.Background(), filepath.Join(dir, "data")); err != nil {
		t.Fatal("a tree of exactly the limit is not watched")
	}
	writeFiles(t, dir, map[string]string{"data/b": strings.Repeat("b", 11)})
	if _, err := hashTree(context.Background(), filepath.Join(dir, "data")); err != errTreeTooBig {
		t.Fatal("a tree one byte over the limit is watched")
	}
}

// A file that grew after its stat is read up to the limit only.
func TestHashContentStopsAtLimit(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"log": ""})
	path := filepath.Join(dir, "log")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"log": "0123456789"})
	var read strings.Builder
	if _, err := hashContent(&read, path, st, 4); err != errTreeTooBig || read.String() != "0123" {
		t.Fatalf("read %q, %v; want %q, %v", read.String(), err, "0123", errTreeTooBig)
	}
}

// Big files are not held in memory: one in a tree is over the limit unread, and
// a single one is streamed.
func TestBigBindFilesStayOutOfMemory(t *testing.T) {
	const size = 32 << 20
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"data/db": ""})
	if err := os.Truncate(filepath.Join(dir, "data", "db"), size); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, _ := hashBindFiles(context.Background(), dir, []string{"./data", "./data/db"})
	runtime.ReadMemStats(&after)
	want := map[string]string{"./data": bindUnknown, "./data/db": "83ee47245398"}
	if !maps.Equal(got, want) {
		t.Fatalf("hashes = %q, want %q", got, want)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > size/8 {
		t.Fatalf("allocated %d bytes to hash a file of %d", n, size)
	}
}

// A pass that ended reads no more files; what it did not read is unknown, not
// gone.
func TestBindHashesStopWithThePass(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"app.conf": "a", "public/index.html": "b"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, _ := hashBindFiles(ctx, dir, []string{"./app.conf", "./public", "./gone"})
	want := map[string]string{"./app.conf": bindUnknown, "./public": bindUnknown, "./gone": bindUnknown}
	if !maps.Equal(got, want) {
		t.Fatalf("hashes = %q, want %q", got, want)
	}
	if _, err := hashTree(ctx, filepath.Join(dir, "public")); err == nil {
		t.Fatal("a tree was hashed after the pass ended")
	}
}
