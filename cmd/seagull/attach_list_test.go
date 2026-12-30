package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// writeAttachConfig writes body as a config file and returns its path.
func writeAttachConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// parseAttach parses args the way main does: the attach flag, then the
// positional targets.
func parseAttach(t *testing.T, args ...string) (attachFlag, []string) {
	t.Helper()
	fs := flag.NewFlagSet("seagull", flag.ContinueOnError)
	var a attachFlag
	fs.Var(&a, "attach", "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return a, fs.Args()
}

func TestAttachFlagRepeats(t *testing.T) {
	a, rest := parseAttach(t, "-attach=/run/a.sock", "-attach=ssh://lakeside")
	if !a.on || !reflect.DeepEqual(a.targets, []string{"/run/a.sock", "ssh://lakeside"}) || len(rest) != 0 {
		t.Errorf("repeated flag = %+v, rest = %v", a, rest)
	}
}

func TestAttachFlagBareAndPositional(t *testing.T) {
	a, rest := parseAttach(t, "-attach")
	if !a.on || len(a.targets) != 0 || len(rest) != 0 {
		t.Errorf("bare flag = %+v, rest = %v", a, rest)
	}
	// The flag package reads "-attach" alone as bare: the positional target is
	// then the one target (main adds it).
	a, rest = parseAttach(t, "-attach", "/run/x.sock")
	if !a.on || len(a.targets) != 0 || !reflect.DeepEqual(rest, []string{"/run/x.sock"}) {
		t.Errorf("one target as a positional = %+v, rest = %v", a, rest)
	}
	if a, _ := parseAttach(t); a.on {
		t.Error("no --attach: the flag is off")
	}
}

// The documented form: a space between the flag and its target, repeated.
func TestAttachFlagRepeatsWithSpaces(t *testing.T) {
	for _, tc := range []struct {
		args, targets, rest []string
	}{
		{args: []string{"--attach", "a=ssh://lakeside", "--attach", "ssh://seashore"}, targets: []string{"a=ssh://lakeside", "ssh://seashore"}},
		{args: []string{"-attach", "/run/a.sock", "-attach=/run/b.sock"}, targets: []string{"/run/a.sock", "/run/b.sock"}},
		{args: []string{"--attach"}},
		{args: []string{"--attach", "--", "/run/a.sock"}, rest: []string{"/run/a.sock"}},
	} {
		a, rest := parseAttach(t, joinAttach(tc.args)...)
		if !a.on || strings.Join(a.targets, " ") != strings.Join(tc.targets, " ") || strings.Join(rest, " ") != strings.Join(tc.rest, " ") {
			t.Errorf("%v: flag = %+v, rest = %v", tc.args, a, rest)
		}
	}
}

func TestAttachListTargetsReplaceTheConfigList(t *testing.T) {
	path := writeAttachConfig(t, "attach:\n  - target: ssh://config-host\n")
	list, err := attachList([]string{"/run/a.sock", "ssh://lakeside"}, path)
	if err != nil {
		t.Fatal(err)
	}
	want := []config.Attach{{Name: "local", Target: "/run/a.sock"}, {Name: "lakeside", Target: "ssh://lakeside"}}
	if !reflect.DeepEqual(list, want) {
		t.Errorf("list = %+v, want %+v", list, want)
	}
}

func TestAttachListBareUsesTheConfigList(t *testing.T) {
	path := writeAttachConfig(t, "attach:\n  - target: ssh://lakeside\n  - target: ssh://seashore\n")
	list, err := attachList(nil, path)
	if err != nil {
		t.Fatal(err)
	}
	want := []config.Attach{{Name: "lakeside", Target: "ssh://lakeside"}, {Name: "seashore", Target: "ssh://seashore"}}
	if !reflect.DeepEqual(list, want) {
		t.Errorf("list = %+v, want %+v", list, want)
	}
}

func TestAttachListDefaultSocketWithoutAList(t *testing.T) {
	t.Setenv("SEAGULL_STATE_DIR", t.TempDir())
	path := writeAttachConfig(t, "theme: mocha\n")
	list, err := attachList(nil, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Target != config.ClientSocketPath() || list[0].Name != "local" {
		t.Errorf("list = %+v, want the default socket", list)
	}
}

func TestAttachListRefusesDuplicateHosts(t *testing.T) {
	if _, err := attachList([]string{"ssh://lakeside/a.sock", "ssh://lakeside/b.sock"}, ""); err == nil {
		t.Error("two daemons named lakeside: want an error")
	}
}

// Two unix sockets are both "local": the refusal says how to name them.
func TestAttachListRefusesTwoSocketsNamedLocal(t *testing.T) {
	_, err := attachList([]string{"/run/a.sock", "/run/b.sock"}, "")
	if err == nil || !strings.Contains(err.Error(), "NAME=TARGET") {
		t.Errorf("err = %v, want a refusal that names the NAME=TARGET form", err)
	}
}

// NAME=TARGET names a daemon; a bare target keeps its default name.
func TestAttachListNamesDaemons(t *testing.T) {
	list, err := attachList([]string{"left=/run/a.sock", "/run/b.sock", "right=ssh://lakeside"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range list {
		got = append(got, a.Name+"="+a.Target)
	}
	want := []string{"left=/run/a.sock", "local=/run/b.sock", "right=ssh://lakeside"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("attach list = %v, want %v", got, want)
	}
}

func TestClientOnlyAttachIsTheListOfAConfigWithoutHostsOrApps(t *testing.T) {
	client := writeAttachConfig(t, "attach:\n  - target: ssh://lakeside\n")
	if list := clientOnlyAttach(client); len(list) != 1 || list[0].Name != "lakeside" {
		t.Errorf("client-only config: list = %+v", list)
	}
	server := writeAttachConfig(t, "attach:\n  - target: ssh://lakeside\nhosts:\n  - name: local\n    runtime: mem\n")
	if list := clientOnlyAttach(server); list != nil {
		t.Errorf("config with a host: list = %+v, want none (a controller runs)", list)
	}
	noAttach := writeAttachConfig(t, "theme: mocha\n")
	if list := clientOnlyAttach(noAttach); list != nil {
		t.Errorf("config without attach: list = %+v", list)
	}
	broken := writeAttachConfig(t, "attach:\n  - target: ssh://lakeside\nhosts: [\n")
	if list := clientOnlyAttach(broken); list != nil {
		t.Errorf("broken config: list = %+v, want the plain run's error", list)
	}
}
