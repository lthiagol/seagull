package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

var _ runtime.Verifier = (*Runtime)(nil)

// TestUpPullsAndUpNoPullDoesNot pins the compose commands of both, as a
// stand-in docker on PATH records them. Up stops when its pull fails.
func TestUpPullsAndUpNoPullDoesNot(t *testing.T) {
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := "#!/bin/sh\necho \"$@\" >> \"$FAKE_ARGV\"\n[ \"$6\" != \"$FAKE_FAIL\" ] || { echo nope >&2; exit 1; }\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("FAKE_ARGV", argv)

	const (
		pull = "compose -p shop -f /x/compose.yml pull --quiet --ignore-buildable\n"
		up   = "compose -p shop -f /x/compose.yml up -d --remove-orphans\n"
	)
	rt := &Runtime{}
	for _, tc := range []struct {
		name, fail, want, wantErr string
		call                      func(context.Context, model.App, *model.ComposeProject, string) error
	}{
		{"up", "none", pull + up, "", rt.Up},
		{"up, pull fails", "pull", pull, "compose pull: exit status 1: nope", rt.Up},
		{"no pull", "none", up, "", rt.UpNoPull},
		{"no pull, up fails", "up", up, "compose up: exit status 1: nope", rt.UpNoPull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_FAIL", tc.fail)
			if err := os.WriteFile(argv, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			got := ""
			if err := tc.call(context.Background(), model.App{Name: "shop"}, nil, "/x/compose.yml"); err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Errorf("error %q, want %q", got, tc.wantErr)
			}
			b, err := os.ReadFile(argv)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.want {
				t.Errorf("docker ran:\n%swant:\n%s", b, tc.want)
			}
		})
	}
	if err := rt.UpNoPull(context.Background(), model.App{Name: "shop"}, nil, ""); err == nil || !strings.Contains(err.Error(), "needs a compose file") {
		t.Errorf("no compose file: %v", err)
	}
}

// TestShortOutput: an error keeps the end of a long output, from a line start,
// and never a part of a line: half a secret would not be masked.
func TestShortOutput(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	for _, tc := range []struct{ name, out, want string }{
		{"short", " \npulling\nno such image\n", "\npulling\nno such image"},
		{"at the limit", x(maxOutput), x(maxOutput)},
		{"the limit falls inside a line", "first\nTOKEN" + x(100) + "\n" + x(maxOutput-50) + "\ncause\n",
			outputCut + "\n" + x(maxOutput-50) + "\ncause"},
		{"the limit falls on a line start", "first\n" + x(maxOutput-6) + "\ncause",
			outputCut + "\n" + x(maxOutput-6) + "\ncause"},
		{"long last line", "first\nTOKEN" + x(maxOutput), outputCut + "\nTOKEN" + x(maxOutput)},
		{"one long line", "TOKEN" + x(maxOutput), "TOKEN" + x(maxOutput)},
		{"huge last line", "first\n" + x(maxOutputLine+1), "(output left out: its last line has 32769 bytes)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shortOutput([]byte(tc.out)); got != tc.want {
				t.Errorf("got %d bytes %.80q, want %d bytes %.80q", len(got), got, len(tc.want), tc.want)
			}
		})
	}
}

// TestComposeErrorsAreShort: a compose command that fails after a lot of
// progress gives an error with the end of the output, for apply and for down.
func TestComposeErrorsAreShort(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nhead -c 200000 /dev/zero | tr '\\0' '\\n' | sed 's/^/layer/'\necho no such image >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("TMPDIR", t.TempDir()) // Down writes its dummy compose file there
	rt := &Runtime{}
	// 680 lines of 6 bytes and the cause are the whole lines in the last 4 KiB.
	end := outputCut + "\n" + strings.Repeat("layer\n", 680) + "no such image"
	for verb, err := range map[string]error{
		"pull": rt.Up(context.Background(), model.App{Name: "shop"}, nil, "/x/compose.yml"),
		"down": rt.Down(context.Background(), "shop"),
	} {
		if want := "compose " + verb + ": exit status 1: " + end; err == nil || err.Error() != want {
			t.Errorf("%s: error %.200q, want %.200q", verb, fmt.Sprint(err), want)
		}
	}
}
