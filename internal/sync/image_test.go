package sync

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestRedactImageInfo: no argv secret or secret label value survives, env
// names pass through, and harmless fields are kept byte-for-byte.
func TestRedactImageInfo(t *testing.T) {
	in := model.ImageInfo{
		ID:         "sha256:abc",
		Entrypoint: []string{"sh", "-c", `su -c 'run --password hunter2'`},
		Cmd:        []string{"app", "--token", "tok-SECRET", "--url", "https://u:pw-SECRET@db/x", "--port", "80"},
		Labels: map[string]string{
			"org.opencontainers.image.source": "https://github.com/x/y",
			"com.example.api_key":             "key-SECRET",
			"com.example.dsn":                 "postgres://u:dsn-SECRET@db/x",
			"com.example.note":                "PASSWORD=note-SECRET",
		},
		EnvNames: []string{"PATH", "DB_PASSWORD"},
	}
	out := RedactImageInfo(in)
	if s := fmt.Sprint(out); strings.Contains(s, "SECRET") || strings.Contains(s, "hunter2") {
		t.Fatalf("secret leaked: %s", s)
	}
	if got := strings.Join(out.Cmd, " "); got != "app --token *** --url https://*** --port 80" {
		t.Errorf("cmd = %q", got)
	}
	if got := out.Entrypoint[:2]; got[0] != "sh" || got[1] != "-c" {
		t.Errorf("entrypoint head = %q", got)
	}
	if out.Labels["com.example.api_key"] != "***" || out.Labels["org.opencontainers.image.source"] != "https://github.com/x/y" {
		t.Errorf("labels = %v", out.Labels)
	}
	if fmt.Sprint(out.EnvNames) != "[PATH DB_PASSWORD]" {
		t.Errorf("env names = %v", out.EnvNames)
	}
	if in.Labels["com.example.api_key"] != "key-SECRET" {
		t.Error("the input labels were changed in place")
	}
	if got := displayArgv(in.Cmd); got != strings.Join(out.Cmd, " ") {
		t.Errorf("displayArgv %q and RedactImageInfo %q disagree", got, strings.Join(out.Cmd, " "))
	}
}

// TestRedactImageInfoU24Shapes: image metadata masks packed tool flags,
// cookie headers and punctuated flags.
func TestRedactImageInfoU24Shapes(t *testing.T) {
	out := RedactImageInfo(model.ImageInfo{
		Entrypoint: []string{"/usr/bin/redis-cli", "-a", "SECRET1"},
		Cmd:        []string{"sh", "-c", "mysql -pSECRET2 && curl -HCookie:SECRET3 (--token SECRET4)"},
		Labels:     map[string]string{"x.note": "app --password;SECRET5"},
	})
	if got := strings.Join(RedactImageInfo(model.ImageInfo{Cmd: []string{"curl", "-H", "Authorization:", "Bearer", "SECRET6", "u"}}).Cmd, " "); got != "curl -H Authorization:*** *** *** u" {
		t.Errorf("scheme cmd = %q", got)
	}
	if s := fmt.Sprint(out); strings.Contains(s, "SECRET") {
		t.Fatalf("secret leaked: %s", s)
	}
	if got := strings.Join(out.Entrypoint, " "); got != "/usr/bin/redis-cli -a ***" {
		t.Errorf("entrypoint = %q", got)
	}
}
