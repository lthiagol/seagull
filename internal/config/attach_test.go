package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAttachListLoadsWithDefaultNames(t *testing.T) {
	body := "attach:\n" +
		"  - target: ssh://root@lakeside:2222/run/seagull.sock\n" +
		"  - target: /run/seagull/seagull.sock\n" +
		"  - name: seashore-box\n" +
		"    target: ssh://seashore\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []Attach{
		{Name: "lakeside", Target: "ssh://root@lakeside:2222/run/seagull.sock"},
		{Name: "local", Target: "/run/seagull/seagull.sock"},
		{Name: "seashore-box", Target: "ssh://seashore"},
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Attach, want) {
		t.Errorf("Load attach = %+v, want %+v", cfg.Attach, want)
	}
	ui, err := LoadUI(path)
	if err != nil {
		t.Fatalf("LoadUI: %v", err)
	}
	if !reflect.DeepEqual(ui.Attach, want) {
		t.Errorf("LoadUI attach = %+v, want %+v", ui.Attach, want)
	}
}

func TestAttachRefusals(t *testing.T) {
	for name, body := range map[string]string{
		"empty target":    "attach:\n  - name: a\n    target: \" \"\n",
		"no host":         "attach:\n  - target: ssh://\n",
		"same host twice": "attach:\n  - target: ssh://lakeside/a.sock\n  - target: ssh://lakeside/b.sock\n",
		"slash in name":   "attach:\n  - name: a/b\n    target: ssh://x\n",
		"space in name":   "attach:\n  - name: my box\n    target: ssh://x\n",
		"name twice":      "attach:\n  - name: a\n    target: ssh://x\n  - name: a\n    target: ssh://y\n",
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadUI(path); err == nil || !strings.Contains(err.Error(), "attach") {
			t.Errorf("%s: LoadUI err = %v, want an attach error", name, err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "attach") {
			t.Errorf("%s: Load err = %v, want an attach error", name, err)
		}
	}
}

func TestParseAttachTakesANameOnlyWhenWellFormed(t *testing.T) {
	for in, want := range map[string]Attach{
		"left=ssh://lakeside": {Name: "left", Target: "ssh://lakeside"},
		"ssh://lakeside":      {Target: "ssh://lakeside"},
		"/run/a=b.sock":       {Target: "/run/a=b.sock"},
		"=/run/a.sock":        {Target: "=/run/a.sock"},
		"left=":               {Target: "left="},
		"my box=/run/a.sock":  {Target: "my box=/run/a.sock"},
		"./x.sock":            {Target: "./x.sock"},
	} {
		if got := ParseAttach(in); got != want {
			t.Errorf("ParseAttach(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestAttachNameOfTargets(t *testing.T) {
	for target, want := range map[string]string{
		"ssh://lakeside":                 "lakeside",
		"ssh://u@lakeside:22/run/s.sock": "lakeside",
		"ssh://[fd00::1]:2222":           "fd00::1",
		"/run/seagull.sock":              "local",
		"relative.sock":                  "local",
	} {
		if got := AttachName(target); got != want {
			t.Errorf("AttachName(%q) = %q, want %q", target, got, want)
		}
	}
}
