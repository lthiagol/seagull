package sync

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestConfigChanges(t *testing.T) {
	cases := []struct {
		name string
		svc  model.Service
		c    model.Container
		want []model.FieldChange
	}{
		{
			name: "identical config has no changes",
			svc:  model.Service{Image: "nginx:1.27", Env: map[string]string{"A": "1"}},
			c:    model.Container{Image: "nginx:1.27", Env: map[string]string{"A": "1"}},
			want: nil,
		},
		{
			name: "image old is live, new is desired",
			svc:  model.Service{Image: "nginx:1.27"},
			c:    model.Container{Image: "nginx:1.26"},
			want: []model.FieldChange{{Field: "image", Old: "nginx:1.26", New: "nginx:1.27"}},
		},
		{
			name: "command and entrypoint are joined argv",
			svc:  model.Service{Image: "x", Command: []string{"sleep", "10"}, Entrypoint: []string{"/bin/sh"}},
			c:    model.Container{Image: "x", Command: []string{"sleep", "5"}, Entrypoint: []string{"/bin/bash"}},
			want: []model.FieldChange{
				{Field: "command", Old: "sleep 5", New: "sleep 10"},
				{Field: "entrypoint", Old: "/bin/bash", New: "/bin/sh"},
			},
		},
		{
			// Only changed or missing keys are listed, sorted, never values.
			name: "env lists changed and missing keys without values",
			svc:  model.Service{Image: "x", Env: map[string]string{"ZED": "new-secret", "FOO": "bar", "NEW": "v"}},
			c: model.Container{Image: "x", Env: map[string]string{
				"ZED": "old-secret", "FOO": "bar", "IMAGE_INJECTED": "p"}},
			want: []model.FieldChange{{Field: "env", Keys: []string{"NEW", "ZED"}, Added: []string{"NEW"}}},
		},
		{
			name: "labels list changed keys without values",
			svc:  model.Service{Image: "x", Labels: map[string]string{"tier": "web", "owner": "ops"}},
			c:    model.Container{Image: "x", Labels: map[string]string{"tier": "db", "owner": "ops"}},
			want: []model.FieldChange{{Field: "labels", Keys: []string{"tier"}}},
		},
		{
			name: "labels the container lacks are added, sorted",
			svc:  model.Service{Image: "x", Labels: map[string]string{"zone": "a", "tier": "", "owner": "ops"}},
			c:    model.Container{Image: "x", Labels: map[string]string{"owner": "dev", "image.injected": "p"}},
			want: []model.FieldChange{{Field: "labels", Keys: []string{"owner", "tier", "zone"}, Added: []string{"tier", "zone"}}},
		},
		{
			name: "ports are formatted and sorted",
			svc: model.Service{Image: "x", Ports: []model.Port{
				{Host: 8080, HostIP: "127.0.0.1", Ctl: 80, Proto: "tcp"}}},
			c: model.Container{Image: "x", Ports: []model.Port{
				{Host: 9090, Ctl: 80, Proto: "tcp"}, {Host: 0, Ctl: 443, Proto: "tcp"}}},
			want: []model.FieldChange{{Field: "ports",
				Old: "443/tcp, 9090->80/tcp", New: "127.0.0.1:8080->80/tcp"}},
		},
		{
			name: "container name and restart policy",
			svc:  model.Service{Image: "x", ContainerName: "web-1", Restart: "always"},
			c:    model.Container{Image: "x", Name: "x-web-1", RestartPolicy: "no"},
			want: []model.FieldChange{
				{Field: "container name", Old: "x-web-1", New: "web-1"},
				{Field: "restart policy", Old: "no", New: "always"},
			},
		},
		{
			name: "volumes and networks show old and new lists",
			svc:  model.Service{Image: "x", Volumes: []string{"/a:/b"}, Networks: []string{"proj_default"}},
			c:    model.Container{Image: "x", Volumes: []string{"/a:/b", "/c:/d"}, Networks: []string{"other"}},
			want: []model.FieldChange{
				{Field: "volumes", Old: "/a:/b, /c:/d", New: "/a:/b"},
				{Field: "networks", Old: "other", New: "proj_default"},
			},
		},
		{
			// Fields the compose file does not specify are never compared.
			name: "unspecified fields are not drift",
			svc:  model.Service{Image: "x"},
			c: model.Container{Image: "x", Command: []string{"default"}, Entrypoint: []string{"e"},
				Env: map[string]string{"PATH": "/usr/bin"}, Labels: map[string]string{"maintainer": "x"},
				Ports: []model.Port{{Host: 1, Ctl: 2, Proto: "tcp"}}, RestartPolicy: "always",
				Volumes: []string{"/v:/v"}, Networks: []string{"n"}, Name: "anything"},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ConfigChanges(&tc.svc, &tc.c)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ConfigChanges:\n got %+v\nwant %+v", got, tc.want)
			}
			// The reason is the summary of the same changes.
			if reason := ConfigDiff(&tc.svc, &tc.c); reason != reasonOf(got) {
				t.Errorf("ConfigDiff = %q, want %q", reason, reasonOf(got))
			}
		})
	}
}

// TestConfigChangesReasonUnchanged pins the one-line reason format the TUI
// and the events already show; structured changes must not alter it.
func TestConfigChangesReasonUnchanged(t *testing.T) {
	svc := model.Service{Image: "nginx:1.27", Env: map[string]string{"FOO": "bar"}}
	c := model.Container{Image: "nginx:1.26", Env: map[string]string{"FOO": "old"}}
	want := "image nginx:1.26 != nginx:1.27; env changed"
	if got := ConfigDiff(&svc, &c); got != want {
		t.Errorf("ConfigDiff = %q, want %q", got, want)
	}
}

// TestConfigChangesNeverLeaksValues: env and label values are secrets
// (interpolated from the secret env file), so no formatted output may carry
// them.
func TestConfigChangesNeverLeaksValues(t *testing.T) {
	svc := model.Service{Image: "x",
		Env:    map[string]string{"TOKEN": "t0k3n-secret"},
		Labels: map[string]string{"auth": "lbl-secret"}}
	c := model.Container{Image: "x", Env: map[string]string{"TOKEN": "old-secret"},
		Labels: map[string]string{"other": "old-lbl"}}
	changes := ConfigChanges(&svc, &c)
	if len(changes) != 2 {
		t.Fatalf("want env and labels changes, got %+v", changes)
	}
	for _, ch := range changes {
		text := ch.Field + ch.Old + ch.New + strings.Join(ch.Keys, ",") + strings.Join(ch.Added, ",")
		for _, secret := range []string{"t0k3n-secret", "old-secret", "lbl-secret", "old-lbl"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s change leaks value %q: %+v", ch.Field, secret, ch)
			}
		}
	}
}

// TestConfigChangesMasksArgvSecrets: a credential interpolated into command or
// entrypoint must not reach a FieldChange; the change itself is still reported.
func TestConfigChangesMasksArgvSecrets(t *testing.T) {
	cases := []struct {
		name    string
		desired []string
		live    []string
		secrets []string // values that must appear in no field
		want    string   // the masked desired argv
	}{
		{name: "flag=value", desired: []string{"app", "--password=hunter2"},
			live: []string{"app", "--password=old"}, secrets: []string{"hunter2", "old"},
			want: "app --password=*** (secret changed)"},
		{name: "bare flag then value", desired: []string{"app", "--db-password", "hunter2"},
			live: []string{"app", "--db-password", "old"}, secrets: []string{"hunter2", "old"},
			want: "app --db-password *** (secret changed)"},
		{name: "KEY=value in sh -c", desired: []string{"sh", "-c", "API_TOKEN=abc run"},
			live: []string{"sh", "-c", "API_TOKEN=old run"}, secrets: []string{"abc", "old"},
			want: "sh -c API_TOKEN=*** (secret changed)"},
		{name: "secrets anywhere in sh -c", desired: []string{"sh", "-c", "PORT=8080 DB_PASS=hunter2 ./run"},
			live: []string{"sh", "-c", "PORT=80 DB_PASS=old ./run"}, secrets: []string{"hunter2", "old"},
			want: "sh -c PORT=8080 DB_PASS=***"},
		{name: "bare flag inside sh -c", desired: []string{"sh", "-c", "exec app --password hunter2"},
			live: []string{"sh", "-c", "exec app --password old"}, secrets: []string{"hunter2", "old"},
			want: "sh -c exec app --password *** (secret changed)"},
		{name: "bare flag at the end of a token", desired: []string{"sh", "-c", "exec app --password", "hunter2"},
			live: []string{"sh", "-c", "exec app --password", "old"}, secrets: []string{"hunter2", "old"},
			want: "sh -c exec app --password *** (secret changed)"},
		{name: "URL password and secret query param", desired: []string{"app",
			"--dsn=postgres://app:s3cret@db:5432/x?sslmode=disable&password=p"},
			live: []string{"app", "--dsn=postgres://app:old@db:5432/x"}, secrets: []string{"s3cret", "password=p", "old"},
			want: "app --dsn=postgres://*** (secret changed)"},
		{name: "bare URL with userinfo", desired: []string{"app", "postgres://app:s3cret@db/x"},
			live: []string{"app", "postgres://app:old@db/x"}, secrets: []string{"s3cret", "old"},
			want: "app postgres://*** (secret changed)"},
		{name: "URL token param", desired: []string{"app", "--url=http://h/?token=abc&x=1"},
			live: []string{"app", "--url=http://h/"}, secrets: []string{"abc"},
			want: "app --url=http://h/?token=***"},
		{name: "-flag=value", desired: []string{"app", "-auth-key=k1"},
			live: []string{"app", "-auth-key=k0"}, secrets: []string{"k1", "k0"},
			want: "app -auth-key=*** (secret changed)"},
		{name: "--auth-key=value", desired: []string{"app", "--auth-key=k1"},
			live: []string{"app", "--auth-key=k0"}, secrets: []string{"k1", "k0"},
			want: "app --auth-key=*** (secret changed)"},
		{name: "URL token as userinfo", desired: []string{"git", "clone", "https://ghp_new@github.com/o/r.git"},
			live: []string{"git", "clone", "https://ghp_old@github.com/o/r.git"}, secrets: []string{"ghp_new", "ghp_old"},
			want: "git clone https://*** (secret changed)"},
		{name: "unescaped slash in URL password", desired: []string{"app", "postgres://u:pa/ss@h/db"},
			live: []string{"app", "postgres://u:old@h/db"}, secrets: []string{"pa/ss", "old"},
			want: "app postgres://*** (secret changed)"},
		{name: "unescaped hash in URL password", desired: []string{"app", "redis://:p#w@h"},
			live: []string{"app", "redis://:old@h"}, secrets: []string{"p#w", "old"},
			want: "app redis://*** (secret changed)"},
		{name: "quoted flag value with a space", desired: []string{"sh", "-c", `exec app --password "hunter 2"`},
			live: []string{"sh", "-c", `exec app --password "old"`}, secrets: []string{"hunter 2", "hunter", "old"},
			want: `sh -c exec app --password *** (secret changed)`},
		{name: "quoted env value with a space", desired: []string{"sh", "-c", `PASS='x y' ./run`},
			live: []string{"sh", "-c", `PASS='o' ./run`}, secrets: []string{"x y", "old"},
			want: `sh -c PASS=*** (secret changed)`},
		{name: "unbalanced quote masks to the end", desired: []string{"sh", "-c", `exec app --password "hunter 2`},
			live: []string{"sh", "-c", `exec app --password "old`}, secrets: []string{"hunter 2", "old"},
			want: `sh -c exec app --password *** (secret changed)`},
		{name: "non-secret flag kept verbatim", desired: []string{"app", "--port=8080"},
			live: []string{"app", "--port=80"}, want: "app --port=8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := model.Service{Image: "x", Command: tc.desired}
			c := model.Container{Image: "x", Command: tc.live}
			changes := ConfigChanges(&svc, &c)
			if len(changes) != 1 || changes[0].Field != "command" {
				t.Fatalf("want one command change, got %+v", changes)
			}
			if changes[0].New != tc.want {
				t.Errorf("New = %q, want %q", changes[0].New, tc.want)
			}
			assertNoSecret(t, changes[0], tc.secrets...)
		})
	}
}

// TestConfigChangesSecretOnlyChangeMarked: when only a secret differs, the
// displays match, so New carries a marker; the reason and the change itself
// are unchanged.
func TestConfigChangesSecretOnlyChangeMarked(t *testing.T) {
	svc := model.Service{Image: "x", Command: []string{"app", "--password=hunter2"}}
	c := model.Container{Image: "x", Command: []string{"app", "--password=old"}}
	changes := ConfigChanges(&svc, &c)
	want := []model.FieldChange{{Field: "command",
		Old: "app --password=***", New: "app --password=*** (secret changed)"}}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("ConfigChanges:\n got %+v\nwant %+v", changes, want)
	}
	if reason := ConfigDiff(&svc, &c); reason != "command changed" {
		t.Errorf("ConfigDiff = %q, want %q", reason, "command changed")
	}
	assertNoSecret(t, changes[0], "hunter2", "old")
}

// TestConfigChangesVisibleArgvChangeUnmarked: a change that shows in the
// masked display carries no marker.
func TestConfigChangesVisibleArgvChangeUnmarked(t *testing.T) {
	svc := model.Service{Image: "x", Command: []string{"app", "--password=hunter2", "--port=8080"}}
	c := model.Container{Image: "x", Command: []string{"app", "--password=old", "--port=80"}}
	changes := ConfigChanges(&svc, &c)
	if len(changes) != 1 || changes[0].New != "app --password=*** --port=8080" {
		t.Fatalf("got %+v, want the port change shown without a marker", changes)
	}
}

// TestConfigChangesMasksEntrypoint: the entrypoint branch uses the same masking.
func TestConfigChangesMasksEntrypoint(t *testing.T) {
	svc := model.Service{Image: "x", Entrypoint: []string{"tool", "--password", "hunter2"}}
	c := model.Container{Image: "x", Entrypoint: []string{"tool", "--password", "old"}}
	changes := ConfigChanges(&svc, &c)
	if len(changes) != 1 || changes[0].Field != "entrypoint" {
		t.Fatalf("want one entrypoint change, got %+v", changes)
	}
	want := model.FieldChange{Field: "entrypoint", Old: "tool --password ***", New: "tool --password *** (secret changed)"}
	if !reflect.DeepEqual(changes[0], want) {
		t.Errorf("got %+v, want %+v", changes[0], want)
	}
	assertNoSecret(t, changes[0], "hunter2", "old")
}

func assertNoSecret(t *testing.T, ch model.FieldChange, secrets ...string) {
	t.Helper()
	text := ch.Field + " " + ch.Old + " " + ch.New + " " + strings.Join(ch.Keys, " ")
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s change leaks %q: %+v", ch.Field, secret, ch)
		}
	}
}

// TestDiffCreateImage: a create names the image it starts, without the credentials that a
// reference may carry; no other type has it.
func TestDiffCreateImage(t *testing.T) {
	for image, want := range map[string]string{
		"nginx:1.27":                             "nginx:1.27",
		"keycloak:26":                            "keycloak:26",
		"reg.example.net:5000/ops/web:2":         "reg.example.net:5000/ops/web:2",
		"reg.example.net/ops/web@sha256:abc123":  "reg.example.net/ops/web@sha256:abc123",
		"bob:hunter2@reg.example.net/ops/web:2":  "***@reg.example.net/ops/web:2",
		"https://bob:hun/ter2@reg.example/web:2": "***@reg.example/web:2",
	} {
		proj := &model.ComposeProject{Services: map[string]model.Service{
			"web": {Image: image}, "db": {Image: "postgres:16"}}}
		live := []model.Container{{Name: "p-db-1", Service: "db", Image: "postgres:15", State: "running"},
			{Name: "p-old-1", Service: "old", Image: "old:1", State: "running"}}
		var got []string
		for _, it := range Diff("p", proj, live, "/srv").Items {
			got = append(got, string(it.Type)+" "+it.Service+" "+it.Image)
		}
		slices.Sort(got)
		if want := []string{"Create web " + want, "Remove old ", "Update db "}; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
}
