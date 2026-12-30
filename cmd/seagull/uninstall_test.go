package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/setup"
)

func TestUninstallAsks(t *testing.T) {
	for name, tc := range map[string]struct {
		args  []string
		euid  int
		stdin string
		code  int
		ran   bool
		out   string
	}{
		"print":       {[]string{"-print"}, 1000, "yes\n", 0, false, "kept: every container, still running"},
		"no root":     {nil, 1000, "yes\n", 2, false, ""},
		"no":          {nil, 0, "no\n", 1, false, "nothing was changed"},
		"no input":    {nil, 0, "", 1, false, "nothing was changed"},
		"yes":         {nil, 0, "yes\n", 1, true, "systemctl disable --now seagull"}, // failRunner fails it
		"-yes":        {[]string{"-yes"}, 0, "", 1, true, "✗ systemctl disable --now seagull"},
		"extra words": {[]string{"now"}, 0, "yes\n", 2, false, ""},
	} {
		root := t.TempDir()
		unit := filepath.Join(root, setup.UnitPath)
		if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unit, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		fr := &failRunner{}
		var out, errOut bytes.Buffer
		code := uninstallMain(tc.args, strings.NewReader(tc.stdin), &out, &errOut, tc.euid, &setup.Env{Root: root, Runner: fr})
		if code != tc.code || (len(fr.calls) > 0) != tc.ran || !strings.Contains(out.String(), tc.out) {
			t.Errorf("%s: exit %d, ran %q\n%s%s", name, code, fr.calls, out.String(), errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := uninstallMain(nil, strings.NewReader(""), &out, &errOut, 0, &setup.Env{Root: t.TempDir(), Runner: &failRunner{}}); code != 0 || !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("empty host: exit %d %s%s", code, out.String(), errOut.String())
	}
}
