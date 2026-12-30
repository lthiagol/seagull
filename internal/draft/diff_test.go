package draft

import (
	"fmt"
	"strings"
	"testing"
)

func TestUnifiedShowsChangeWithContext(t *testing.T) {
	old := "a\nb\nc\nd\ne\nf\ng\nh\n"
	got := Unified([]byte(old), []byte(strings.Replace(old, "d\n", "X\n", 1)))
	for _, want := range []string{"@@ -1,7 +1,7 @@", "-d", "+X", " c", " e"} {
		if !strings.Contains(got, want) {
			t.Errorf("diff misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, " h") {
		t.Errorf("line beyond the context is shown:\n%s", got)
	}
}

func TestUnifiedAddedAndRemoved(t *testing.T) {
	if got := Unified(nil, []byte("x\ny\n")); got != "@@ -1,0 +1,2 @@\n+x\n+y" {
		t.Errorf("added file diff = %q", got)
	}
	if got := Unified([]byte("x\n"), nil); got != "@@ -1,1 +1,0 @@\n-x" {
		t.Errorf("removed file diff = %q", got)
	}
	if got := Unified([]byte("same\n"), []byte("same\n")); got != "" {
		t.Errorf("equal texts diff = %q, want empty", got)
	}
}

func TestUnifiedSeparateChangesAreSeparateHunks(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	old := b.String()
	changed := strings.Replace(old, "line 2\n", "two\n", 1)
	changed = strings.Replace(changed, "line 29\n", "twenty-nine\n", 1)
	if n := strings.Count(Unified([]byte(old), []byte(changed)), "@@"); n != 4 {
		t.Errorf("hunk headers = %d, want 2 hunks (4 markers)", n)
	}
}

func TestUnifiedIsCapped(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, "new %d\n", i)
	}
	got := Unified(nil, []byte(b.String()))
	if !strings.HasSuffix(got, "\n... 301 more lines are not shown: this is not the whole change") || len(strings.Split(got, "\n")) > maxDiffLines+1 {
		t.Errorf("long diff is not capped at %d lines", maxDiffLines)
	}
}

// numbered is n lines, each with its number.
func numbered(word string, n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%s %d\n", word, i)
	}
	return b.String()
}

// TestUnifiedLocalChangeInALongFile: the length of the file does not matter, only that of
// the part that changed.
func TestUnifiedLocalChangeInALongFile(t *testing.T) {
	old := numbered("line", 2100)
	got := Unified([]byte(old), []byte(strings.Replace(old, "line 2050\n", "line 2050\nprivileged: true\n", 1)))
	want := "@@ -2048,6 +2048,7 @@\n line 2048\n line 2049\n line 2050\n+privileged: true\n line 2051\n line 2052\n line 2053"
	if got != want {
		t.Errorf("diff = %q, want %q", got, want)
	}
	got = Unified([]byte(old), []byte(strings.Replace(old, "line 10\n", "line 10\nprivileged: true\n", 1)))
	if !strings.HasPrefix(got, "@@ -8,6 +8,7 @@\n") {
		t.Errorf("a change near the top: %q", got)
	}
	// A repeated line at the edge of the change belongs to one side only.
	if got := Unified([]byte("a\na\n"), []byte("a\na\na\n")); got != "@@ -1,2 +1,3 @@\n a\n a\n+a" {
		t.Errorf("a line repeated: %q", got)
	}
}

func TestUnifiedSaysWhenItCannotShowTheChange(t *testing.T) {
	got := Unified([]byte(numbered("old", 2100)), []byte(numbered("new", 2200)))
	if want := "the change is not shown: too much of the file changed to compare (2100 lines before, 2200 now)"; got != want {
		t.Errorf("diff = %q, want %q", got, want)
	}
}

func TestStoreDiffsAgainstLastSeal(t *testing.T) {
	s, f := newStore(t)
	if _, err := f.Write("compose.yaml", []byte("image: a\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seal(snap(t, f), "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("compose.yaml", []byte("image: b\n"), mustVersion(t, f, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("notes.txt", []byte("hi\n"), ""); err != nil {
		t.Fatal(err)
	}
	diffs, err := s.Diffs(snap(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 2 {
		t.Fatalf("diffs = %+v, want 2", diffs)
	}
	if diffs[0].Path != "compose.yaml" || diffs[0].Kind != "changed" || !strings.Contains(diffs[0].Text, "-image: a") || !strings.Contains(diffs[0].Text, "+image: b") {
		t.Errorf("changed file diff = %+v", diffs[0])
	}
	if diffs[1].Path != "notes.txt" || diffs[1].Kind != "added" || !strings.Contains(diffs[1].Text, "+hi") {
		t.Errorf("added file diff = %+v", diffs[1])
	}
}
