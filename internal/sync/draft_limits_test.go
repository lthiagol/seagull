package sync

import (
	"fmt"
	"strings"
	"testing"
)

// SetProjectName decodes the file itself, so it checks the limits first. A file
// that is not YAML gets the answer it got before.
func TestSetProjectNameLimits(t *testing.T) {
	var keys strings.Builder
	for i := range 1001 {
		fmt.Fprintf(&keys, "  k%d: 1\n", i)
	}
	for want, raw := range map[string]string{
		"compose: the file is larger than 1 MiB":                 "name: a\n#" + strings.Repeat("x", 1<<20),
		"compose: line 3: a mapping with more than 1000 keys":    "name: a\nx-a:\n" + keys.String(),
		"compose: line 2: an anchor contains an alias of itself": "name: a\nx-a: &a [*a]\n",
	} {
		if _, err := SetProjectName([]byte(raw), "b"); err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if out, err := SetProjectName([]byte("a: ["), "b"); err != nil || string(out) != "a: [" {
		t.Errorf("not YAML: %q, %v", out, err)
	}
}
