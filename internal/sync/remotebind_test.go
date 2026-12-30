package sync

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestRemoteBindRefusals: a remote daemon cannot read the checkout. Relative
// sources (including . and ..) and absolute sources inside the checkout are
// refused; named volumes and absolute paths outside it pass.
func TestRemoteBindRefusals(t *testing.T) {
	checkout := t.TempDir()
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Volumes: []string{
			"./nginx.conf:/etc/nginx/nginx.conf:ro",
			"../shared/x:/x",
			filepath.Join(checkout, "data") + ":/data",
			"/srv/seagull/web:/srv",
			"named:/named",
			".:/app",
			"..:/repo",
		}},
		"db": {Volumes: []string{
			"/srv/seagull/db:/db",
			checkout + ":/whole-checkout",
		}},
	}}
	got := remoteBindRefusals(proj, checkout, checkout)
	want := []string{
		"service db binds " + checkout,
		"service web binds ./nginx.conf",
		"service web binds ../shared/x",
		"service web binds " + filepath.Join(checkout, "data"),
		"service web binds .",
		"service web binds ..",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("remoteBindRefusals:\n got %q\nwant %q", got, want)
	}
}

// TestRemoteBindRefusalsNone: a clean compose file (named volumes, data-root
// binds) produces no refusal.
func TestRemoteBindRefusalsNone(t *testing.T) {
	checkout := t.TempDir()
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Volumes: []string{"/srv/seagull/web:/data", "named:/named"}},
	}}
	if got := remoteBindRefusals(proj, checkout, checkout); len(got) != 0 {
		t.Errorf("got %q, want none", got)
	}
}

// TestRemoteBindRefusalsHome: ~ expands to the client's home before the
// inside-checkout test. A home outside the checkout passes; a home inside it
// is refused.
func TestRemoteBindRefusalsHome(t *testing.T) {
	checkout := t.TempDir()
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Volumes: []string{"~/certs:/certs:ro"}},
	}}

	t.Setenv("HOME", t.TempDir())
	if got := remoteBindRefusals(proj, checkout, checkout); len(got) != 0 {
		t.Errorf("home outside checkout: got %q, want none", got)
	}

	t.Setenv("HOME", checkout)
	want := []string{"service web binds " + filepath.Join(checkout, "certs")}
	if got := remoteBindRefusals(proj, checkout, checkout); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("home inside checkout: got %q, want %q", got, want)
	}
}

// TestRemoteFileMountRefusals: compose binds the file of a config or secret too.
// One whose value is in the compose file or the environment is copied in, and
// passes, as does a file outside the checkout.
func TestRemoteFileMountRefusals(t *testing.T) {
	checkout := t.TempDir()
	proj, err := ParseProject([]byte(`services:
  web:
    image: nginx
    configs: [site, inline, {source: host, target: /etc/host.conf}]
    secrets: [token, fromenv]
configs:
  site: {file: site.conf}
  inline: {content: x}
  host: {file: /srv/seagull/web/host.conf}
secrets:
  token: {file: `+checkout+`/token.txt}
  fromenv: {environment: TOKEN}
`), nil, "web")
	if err != nil {
		t.Fatal(err)
	}
	got := remoteBindRefusals(proj, checkout, checkout)
	want := []string{
		"service web has a config or secret from the file site.conf",
		"service web has a config or secret from the file " + filepath.Join(checkout, "token.txt"),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A ~ in the file of a config or secret is the client's home, as in a bind.
func TestRemoteFileMountRefusalsHome(t *testing.T) {
	checkout := t.TempDir()
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {FileMounts: []string{"~/token.txt:/run/secrets/token"}}}}
	t.Setenv("HOME", t.TempDir())
	if got := remoteBindRefusals(proj, checkout, checkout); len(got) != 0 {
		t.Errorf("home outside checkout: got %q, want none", got)
	}
}
