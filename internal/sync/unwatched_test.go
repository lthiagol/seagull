package sync_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

const unwatched = "changes in these bound folders are not seen: "

// warns runs n passes (a check, then syncs), which must all end Synced with
// exactly the warnings want.
func (g *gitRig) warns(t *testing.T, n int, want ...string) {
	t.Helper()
	for i := range n {
		st, err := g.rec.Reconcile(context.Background(), g.app, i > 0)
		if err != nil || st.Error != "" || st.Sync != model.SyncSynced || !slices.Equal(st.Warnings, want) {
			t.Fatalf("pass %d: %+v, %v; want Synced with the warnings %q", i, st, err, want)
		}
	}
}

func (g *gitRig) link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(g.repo, name)); err != nil {
		t.Fatal(err)
	}
}

// One warning names each folder of the checkout that is not watched, with the
// reason, and stays the same from pass to pass. Folders with nothing tracked,
// folders outside the checkout and folders that hold links give none.
func TestUnwatchedFoldersWarn(t *testing.T) {
	outside := t.TempDir()
	for i := range 201 {
		writeFile(t, filepath.Join(outside, fmt.Sprint(i)), "")
	}
	vols := []string{"./ok:/a", "./many:/b", "./big:/c", "./link:/d", "./own:/e", "./out:/f", "./ownlink:/g", "./one:/h"}
	g := newGitRig(t, "compose.yaml", vols, map[string]string{"ok/real/f": "1", "one": "x"})
	for i := range 201 {
		g.write(t, fmt.Sprintf("many/%03d", i), "")
	}
	g.write(t, "big/f", string(make([]byte, 2<<20+1)))
	g.link(t, "real", "ok/current")
	g.link(t, "gone", "ok/broken")
	g.link(t, "ok", "link")
	g.link(t, outside, "out")
	g.link(t, "own", "ownlink")
	g.commit(t)
	g.sync(t, "first sync")
	for i := range 201 {
		writeFile(t, g.checkout(fmt.Sprintf("own/%d", i)), "")
	}
	g.warns(t, 3, unwatched+"./big (more than 200 files or 2 MiB), ./link (it is a link), ./many (more than 200 files or 2 MiB)")

	g.git(t, "rm", "-rq", "many", "big", "link")
	g.commit(t)
	g.sync(t, "the folders removed")
	g.warns(t, 2)
}

// While git cannot list the files the warning says so, for the folders of the
// checkout alone, and it goes when git works again.
func TestFailedFolderListingWarns(t *testing.T) {
	_, fail := lsFilesGit(t)
	g := newGitRig(t, "compose.yaml", []string{"./conf:/a", "./out:/b", "./one:/c"}, map[string]string{"conf/f": "1", "one": "x"})
	g.link(t, t.TempDir(), "out")
	g.commit(t)
	g.sync(t, "first sync")
	writeFile(t, fail, "")
	g.warns(t, 3, unwatched+"./conf (git could not list its files)")
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	g.warns(t, 2)
}

// A bind that is a link to the checkout's root is named too.
func TestLinkToTheRootWarns(t *testing.T) {
	g := newGitRig(t, "app/compose.yaml", []string{"./all:/repo"}, map[string]string{"f": "1"})
	g.link(t, "..", "app/all")
	g.commit(t)
	g.sync(t, "first sync")
	g.warns(t, 3, unwatched+"./all (it is a link)")
}

// A folder in the checkout's root that only its container may read, and a link
// to itself, are told of.
func TestUnreadableInRootWarns(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	g := newGitRig(t, "app/compose.yaml", []string{"../:/repo"}, nil)
	g.link(t, "loop", "loop")
	g.commit(t)
	g.sync(t, "first sync")
	g.warns(t, 3, unwatched+"../ (it holds a link, a pipe or a device that cannot be read)")
	g.git(t, "rm", "-q", "loop")
	g.commit(t)
	data := g.checkout("data")
	if err := os.Mkdir(data, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(data, 0o755) })
	g.warns(t, 3, unwatched+"../ (it holds a file or folder that seagull may not read)")
}

// The checkout's root is watched by content: it warns for a link that it cannot
// read, or for its size.
func TestUnwatchedRootWarns(t *testing.T) {
	g := newGitRig(t, "app/compose.yaml", []string{"../:/repo", "../../:/cache"}, map[string]string{"real/f": "1"})
	g.link(t, "gone", "broken")
	g.commit(t)
	g.sync(t, "first sync")
	g.warns(t, 2, unwatched+"../ (it holds a link, a pipe or a device that cannot be read)")
	g.git(t, "rm", "-q", "broken")
	g.write(t, "big", string(make([]byte, 2<<20+1)))
	g.commit(t)
	g.sync(t, "a big file")
	g.warns(t, 2, unwatched+"../ (more than 200 files or 2 MiB)")
}
