package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestTimesAreFormattedLocal: every clock time a screen formats is made local
// first. m.now() and op.start are this machine's own clock.
func TestTimesAreFormattedLocal(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	format := regexp.MustCompile(`[\w.()]+\.Format\("(2006|15)`)
	ok := regexp.MustCompile(`\.Local\(\)\.Format|m\.now\(\)\.Format|op\.start\.Format`)
	for _, f := range files {
		if matched, _ := filepath.Match("*_test.go", f); matched {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range format.FindAllString(string(src), -1) {
			if !ok.MatchString(m) {
				t.Errorf("%s: %s… shows the server's timezone; add .Local()", f, m)
			}
		}
	}
}
