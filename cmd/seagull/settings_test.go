package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
)

func settingsCmd(sock string, args ...string) (string, error) {
	var out bytes.Buffer
	err := settingsRun(append(args, "-socket", sock), &out)
	return out.String(), err
}

// TestSettingsCLI: settings prints the global git interval, -interval sets it
// and prints the new one, and a daemon that reports none is too old.
func TestSettingsCLI(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.GitInterval = "30m"
	sock := fakeSocket(t, fb)
	if out, err := settingsCmd(sock); err != nil || out != "git interval: 30m\n" {
		t.Fatalf("show: %q %v", out, err)
	}
	if len(fb.AppCalls) != 0 {
		t.Errorf("show changed something: %q", fb.AppCalls)
	}
	if out, err := settingsCmd(sock, "-interval", "15m"); err != nil || out != "git interval: 15m\n" {
		t.Fatalf("set: %q %v", out, err)
	}
	if got := strings.Join(fb.AppCalls, ","); got != "settings  interval=15m" {
		t.Errorf("calls = %q", got)
	}
	if out, err := settingsCmd(sock, "extra"); exitOf(err) != 2 || out != "" {
		t.Errorf("an argument: exit %d, %q %v", exitOf(err), out, err)
	}
	var help bytes.Buffer
	if err := settingsRun([]string{"-h"}, &help); err != nil || !strings.Contains(help.String(), "-interval") {
		t.Errorf("-h: %v\n%s", err, help.String())
	}

	old := fakeSocket(t, fake.New(nil, nil))
	if out, err := settingsCmd(old); !errors.Is(err, client.ErrOldDaemon) || out != "" {
		t.Errorf("an old daemon: %q %v", out, err)
	}
}
