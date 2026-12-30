package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime"
)

const scrubSecret = "hunter2secret"

// scrubConfig is a one-app mem config for app sc whose secretEnv file holds
// TOKEN=hunter2secret.
func scrubConfig(t *testing.T, name, repo string) *config.Config {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("TOKEN="+scrubSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := secretSyncConfig(name, repo)
	cfg.Apps[0].SecretEnv = secret
	return cfg
}

// upFailRuntime fails every Up with err, the way a pull that echoes a secret
// fails.
type upFailRuntime struct {
	runtime.Runtime
	err error
}

func (u *upFailRuntime) Up(context.Context, model.App, *model.ComposeProject, string) error {
	return u.err
}

// lcFailRuntime fails every lifecycle action with err.
type lcFailRuntime struct {
	runtime.Runtime
	err error
}

func (l *lcFailRuntime) Stop(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return l.err
}
func (l *lcFailRuntime) Start(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return l.err
}
func (l *lcFailRuntime) Pause(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return l.err
}
func (l *lcFailRuntime) Unpause(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return l.err
}
func (l *lcFailRuntime) Restart(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return l.err
}

// foreignDirRuntime reports every live container as deployed from dir, which
// makes the reconciler warn about another tool's stack.
type foreignDirRuntime struct {
	runtime.Runtime
	dir string
}

func (f *foreignDirRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	cs, err := f.Runtime.ListContainers(ctx, project)
	for i := range cs {
		cs[i].Labels = map[string]string{"com.docker.compose.project.working_dir": f.dir}
	}
	return cs, err
}

// removeSecretRuntime deletes the secretEnv file and then fails the observe:
// the pass has copied the file into the checkout, so it is unreadable only
// when the status is scrubbed.
type removeSecretRuntime struct {
	runtime.Runtime
	secret string
	err    error
}

func (r *removeSecretRuntime) ListContainers(context.Context, string) ([]model.Container, error) {
	os.Remove(r.secret)
	return nil, r.err
}

// TestScrubSecrets pins the masking rules: exact text, short values left
// alone, the longest of overlapping values masked whole.
func TestScrubSecrets(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		secrets []string
		want    string
	}{
		{"value in an error", "pull access denied: token=hunter2secret", []string{"hunter2secret"}, "pull access denied: token=***"},
		{"three bytes left alone", "flag ON=yes set", []string{"yes"}, "flag ON=yes set"},
		{"blank value skipped", "unchanged", []string{""}, "unchanged"},
		{"longer value masked whole", "x abcdef", []string{"abcd", "abcdef"}, "x ***"},
		{"shorter value in a longer one's text", "abcdXYZ", []string{"abcd", "abcdef"}, "***XYZ"},
		{"no value, no change", "plain text", nil, "plain text"},
		{"quoted with a quote", `parse port "hunter\"2xyz": bad`, []string{`hunter"2xyz`}, `parse port "***": bad`},
		{"quoted with a backslash", `parse port "hunter\\2xyz": bad`, []string{`hunter\2xyz`}, `parse port "***": bad`},
		{"quoted with a line break", `parse port "hunter2\nxyz": bad`, []string{"hunter2\nxyz"}, `parse port "***": bad`},
		{"one quoted line of several", `line "say \"hi\"" is bad`, []string{"first\nsay \"hi\""}, `line "***" is bad`},
		{"plain with a quote", `got hunter"2xyz`, []string{`hunter"2xyz`}, "got ***"},
		{"quoted, longest first", `"ab\"cdef"`, []string{`ab"c`, `ab"cdef`}, `"***"`},
		{"short value with a quote left alone", `"a\"b"`, []string{`a"b`}, `"a\"b"`},
	}
	for _, tc := range cases {
		if got := scrubSecrets(tc.text, tc.secrets); got != tc.want {
			t.Errorf("%s: scrubSecrets(%q) = %q, want %q", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestSecretValuesUnreadable: a missing or unparsable secret file gives no
// values, so the pass that asks for them carries on.
func TestSecretValuesUnreadable(t *testing.T) {
	if got := secretValues(model.App{SecretEnv: filepath.Join(t.TempDir(), "gone.env")}); got != nil {
		t.Fatalf("missing file: values = %v, want none", got)
	}
	if got := secretValues(model.App{}); got != nil {
		t.Fatalf("no secretEnv: values = %v, want none", got)
	}
}

// TestReconcileScrubsSecretError: a sync whose apply echoes the secret stores,
// records and notifies the masked error only.
func TestReconcileScrubsSecretError(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(scrubConfig(t, "sc", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	c.runtimes["mock"] = &upFailRuntime{Runtime: c.runtimes["mock"],
		err: errors.New("pull access denied: token=" + scrubSecret)}

	const want = "apply: pull access denied: token=***"
	st := c.Reconcile(context.Background(), "sc", true)
	if st == nil || st.Error != want {
		t.Fatalf("returned error = %q, want %q", errText(st), want)
	}
	stored, ok := c.Store.Get("sc")
	if !ok || stored.Error != want {
		t.Fatalf("stored error = %q, want %q", errText(stored), want)
	}
	evs := c.Store.Events("sc", 10)
	if len(evs) == 0 || evs[0].Summary != want {
		t.Fatalf("event summary = %+v, want %q", evs, want)
	}
	if len(rec.evs) != 1 || rec.evs[0].Kind != notify.Failed || rec.evs[0].Summary != want {
		t.Fatalf("notifications = %+v, want one failed with %q", rec.evs, want)
	}
}

// TestReconcileScrubsSecretWarning: a warning that carries the secret (here, a
// foreign working dir named after it) is stored masked.
func TestReconcileScrubsSecretWarning(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(scrubConfig(t, "sc", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "sc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.runtimes["mock"] = &foreignDirRuntime{Runtime: c.runtimes["mock"], dir: "/srv/" + scrubSecret}

	st := c.Reconcile(ctx, "sc", false)
	if st == nil || len(st.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want one", st)
	}
	if strings.Contains(st.Warnings[0], scrubSecret) || !strings.Contains(st.Warnings[0], "/srv/***") {
		t.Fatalf("warning = %q, want the secret masked", st.Warnings[0])
	}
	stored, _ := c.Store.Get("sc")
	if len(stored.Warnings) != 1 || stored.Warnings[0] != st.Warnings[0] {
		t.Fatalf("stored warnings = %q, want the masked one", stored.Warnings)
	}
}

// TestLifecycleScrubsSecretError: a failed lifecycle action returns, stores
// and records its error masked.
func TestLifecycleScrubsSecretError(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(scrubConfig(t, "sc", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "sc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.runtimes["mock"] = &lcFailRuntime{Runtime: c.runtimes["mock"],
		err: errors.New("stop failed: token=" + scrubSecret)}

	const want = "stop failed: token=***; some containers may have stopped, so the app stays paused until you resume it"
	st := c.Lifecycle(ctx, "sc", "stop")
	if st == nil || st.Error != want {
		t.Fatalf("returned error = %q, want %q", errText(st), want)
	}
	stored, _ := c.Store.Get("sc")
	if stored.Error != want {
		t.Fatalf("stored error = %q, want %q", stored.Error, want)
	}
	evs := c.Store.Events("sc", 10)
	if len(evs) == 0 || evs[0].Summary != want {
		t.Fatalf("event summary = %+v, want %q", evs, want)
	}
}

// TestReconcileUnreadableSecretFile: when the secret file cannot be read at
// the time the status is scrubbed, the pass completes, and the values it was
// seen with before are masked still.
func TestReconcileUnreadableSecretFile(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := scrubConfig(t, "sc", repo)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "sc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	secret := cfg.Apps[0].SecretEnv
	c.runtimes["mock"] = &removeSecretRuntime{Runtime: c.runtimes["mock"], secret: secret,
		err: errors.New("daemon said token=" + scrubSecret)}

	st := c.Reconcile(ctx, "sc", false)
	if st == nil || st.Sync != model.SyncError {
		t.Fatalf("pass = %+v, want a completed SyncError pass", st)
	}
	if !strings.HasSuffix(st.Error, "daemon said token="+redacted) {
		t.Fatalf("error = %q, want the value masked", st.Error)
	}
	if _, err := os.Stat(secret); !os.IsNotExist(err) {
		t.Fatalf("secret file still present: %v", err)
	}
}

// TestScrubMultiLineSecret: a secret that spans lines is masked whole, and line
// by line where a text shows only some of it or escapes its line breaks. Lines
// under minSecretLen stay, as short secrets do, unless the whole value is there.
func TestScrubMultiLineSecret(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(file, []byte("KEY=\"-----BEGIN-----\r\n  c2VjcmV0\nabc\nabcd\n\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := secretValues(model.App{SecretEnv: file})
	if len(secrets) != 1 {
		t.Fatalf("secretValues = %q, want the one value", secrets)
	}
	for in, want := range map[string]string{
		"got " + secrets[0] + "!":                      "got " + redacted + "!",
		"line 2: c2VjcmV0 is bad":                      "line 2: " + redacted + " is bad",
		`"-----BEGIN-----\r\n  c2VjcmV0\nabc\nabcd\n"`: `"` + redacted + `"`,
		"abc stays": "abc stays",
	} {
		if got := scrubSecrets(in, secrets); got != want {
			t.Errorf("scrubSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

// errText is the error of a status, or "<nil>" for none.
func errText(st *model.AppStatus) string {
	if st == nil {
		return "<nil>"
	}
	return st.Error
}

// reloadingLCRuntime fails stop after running hook (a reload mid-action).
type reloadingLCRuntime struct {
	*lcFailRuntime
	hook func()
}

func (r *reloadingLCRuntime) Stop(ctx context.Context, a model.App, p *model.ComposeProject, path string, svcs []string) error {
	r.hook()
	return r.lcFailRuntime.Stop(ctx, a, p, path, svcs)
}

// TestLifecycleScrubsAfterAppRemoved: a reload that drops the app while its
// lifecycle action runs does not unmask the action's error.
func TestLifecycleScrubsAfterAppRemoved(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := scrubConfig(t, "sc", repo)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "sc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	empty := *cfg
	empty.Apps = nil
	c.runtimes["mock"] = &reloadingLCRuntime{
		lcFailRuntime: &lcFailRuntime{Runtime: c.runtimes["mock"], err: errors.New("stop failed: token=" + scrubSecret)},
		hook:          func() { c.Reload(&empty, false) },
	}
	st := c.Lifecycle(ctx, "sc", "stop")
	if st == nil || strings.Contains(st.Error, scrubSecret) {
		t.Fatalf("returned error = %q, want the secret masked", errText(st))
	}
	for _, ev := range c.Store.Events("sc", 10) {
		if strings.Contains(ev.Summary, scrubSecret) {
			t.Fatalf("event summary %q has the secret", ev.Summary)
		}
	}
}

// emptyRuntime takes every lifecycle action and has no containers after it.
type emptyRuntime struct{ lcFailRuntime }

func (*emptyRuntime) ListContainers(context.Context, string) ([]model.Container, error) {
	return nil, nil
}

// TestScrubCreateImage: a secretEnv value in the image of a service to be created is masked
// in the status of a pass and of an action, as the compose view masks it.
func TestScrubCreateImage(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: reg.example.net/${TOKEN}/web:1\n  db:\n    image: postgres:16\n")
	c, err := New(scrubConfig(t, "sc", repo), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	images := func(what string) {
		t.Helper()
		st, ok := c.Store.Get("sc")
		if !ok || st.Diff == nil {
			t.Fatalf("%s: no diff: %+v", what, st)
		}
		got := map[string]string{}
		for _, it := range st.Diff.Items {
			got[it.Service] = it.Image
		}
		if want := map[string]string{"web": "reg.example.net/***/web:1", "db": "postgres:16"}; !maps.Equal(got, want) {
			t.Errorf("%s: images %q, want %q", what, got, want)
		}
	}
	c.Reconcile(ctx, "sc", false)
	images("check")
	c.runtimes["mock"] = &emptyRuntime{lcFailRuntime{Runtime: c.runtimes["mock"]}}
	if st := c.Lifecycle(ctx, "sc", "stop"); st == nil || st.Error != "" {
		t.Fatalf("stop: %+v", st)
	}
	images("stop")
	chk := &model.AppCheck{Diff: &model.Diff{Items: []model.DiffItem{{Image: "a/" + scrubSecret,
		Changes: []model.FieldChange{{Keys: []string{scrubSecret}, Added: []string{scrubSecret}}}}}}}
	scrubCheck(chk, []string{scrubSecret})
	if it := chk.Diff.Items[0]; it.Image != "a/***" || it.Changes[0].Keys[0] != redacted || it.Changes[0].Added[0] != redacted {
		t.Errorf("an app's check: %+v", it)
	}
}

// TestScrubCommand: a secretEnv value in a command, with nothing that marks it as a secret,
// is masked in the command of a container, the pending and the applied changes and the
// history; also the value from before the file changed, which the container still runs with.
func TestScrubCommand(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"serve\", \"${TOKEN}\", \"--dsn=${TOKEN}\"]\n")
	cfg := scrubConfig(t, "sc", repo)
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const rotated = "correcthorse"
	clean := func(what string) {
		t.Helper()
		st, _ := c.Store.Get("sc")
		if st.Error != "" {
			t.Fatalf("%s: %s", what, st.Error)
		}
		text := fmt.Sprintf("%+v %+v %+v", st.Diff, st.Applied, c.Store.Events("sc", 50))
		info, err := c.Image(ctx, "sc", "sc-web-1")
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"serve", "***", "--dsn=***"}; !slices.Equal(info.Command, want) {
			t.Errorf("%s: command %q, want %q", what, info.Command, want)
		}
		if strings.Contains(text, scrubSecret) || strings.Contains(text, rotated) {
			t.Errorf("%s: a secret shows: %s", what, text)
		}
	}
	c.Reconcile(ctx, "sc", true)
	clean("first sync")
	if err := os.WriteFile(cfg.Apps[0].SecretEnv, []byte("TOKEN="+rotated+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clean("file changed")
	st := c.Reconcile(ctx, "sc", false)
	clean("check")
	want := model.FieldChange{Field: "command", Old: "serve *** --dsn=***", New: "serve *** --dsn=*** (secret changed)"}
	if st.Diff.Empty() || len(st.Diff.Items[0].Changes) != 1 || !reflect.DeepEqual(st.Diff.Items[0].Changes[0], want) {
		t.Errorf("pending: %+v", st.Diff)
	}
	st = c.Reconcile(ctx, "sc", true)
	clean("second sync")
	if len(st.Applied) != 1 || !reflect.DeepEqual(st.Applied[0].FieldChange, want) {
		t.Errorf("applied: %+v", st.Applied)
	}
}

// TestScrubCommandUnknownValue: a value that no file of now has is masked as well, whether
// the app got another secretEnv file, lost it, or the file changed while no daemon ran. An
// image keeps its versions.
func TestScrubCommandUnknownValue(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:${TAG}\n    command: [\"serve\", \"--port\", \"80\", \"${TOKEN}\", \"${DSN}\"]\n")
	write := func(text string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "s.env")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	oldEnv := "TAG=1.36.0\nTOKEN=" + scrubSecret + "\nDSN=Host=olddb;Password=x1\n"
	newEnv := "TAG=1.37.0\nTOKEN=correcthorse\nDSN=Host=newdb;Password=x2\n"
	ctx := context.Background()
	for _, how := range []string{"other file", "no file", "daemon down"} {
		t.Run(how, func(t *testing.T) {
			cfg := scrubConfig(t, "sc", repo)
			cfg.Apps[0].SecretEnv = write(oldEnv)
			dir := t.TempDir()
			c, err := New(cfg, dir)
			if err != nil {
				t.Fatal(err)
			}
			if st := c.Reconcile(ctx, "sc", true); st.Sync != model.SyncSynced {
				t.Fatalf("first sync: %+v", st)
			}
			next := *cfg
			next.Apps = slices.Clone(cfg.Apps)
			next.Apps[0].SecretEnv = write(newEnv)
			switch how {
			case "no file":
				next.Apps[0].SecretEnv = ""
				fallthrough
			case "other file":
				if _, err := c.Reload(&next, false); err != nil {
					t.Fatal(err)
				}
			case "daemon down":
				rt := c.runtimes["mock"]
				if c, err = New(&next, dir); err != nil {
					t.Fatal(err)
				}
				c.runtimes["mock"] = rt
			}
			check := func(what string) {
				t.Helper()
				info, err := c.Image(ctx, "sc", "sc-web-1")
				if err != nil {
					t.Fatal(err)
				}
				st, _ := c.Store.Get("sc")
				text := fmt.Sprintf("%q %+v %+v %+v", info.Command, st.Diff, st.Applied, c.Store.Events("sc", 50))
				for _, secret := range []string{scrubSecret, "correcthorse", "olddb", "newdb"} {
					if strings.Contains(text, secret) {
						t.Errorf("%s: %s shows: %s", what, secret, text)
					}
				}
			}
			st := c.Reconcile(ctx, "sc", false)
			check("check")
			if how != "no file" {
				var got []string
				for _, ch := range st.Diff.Items[0].Changes {
					got = append(got, ch.Old+" > "+ch.New)
				}
				if want := []string{"busybox:1.36.0 > busybox:1.37.0", "serve --port 80 *** *** > serve --port 80 *** *** (secret changed)"}; !slices.Equal(got, want) {
					t.Errorf("changes %q, want %q", got, want)
				}
			}
			c.Reconcile(ctx, "sc", true)
			check("sync")
		})
	}
}

// TestCheckTeachesNoSecrets: a check of an app described by a client masks with the file it
// names, and leaves nothing behind for the app that has the name.
func TestCheckTeachesNoSecrets(t *testing.T) {
	var s secretMemory
	file := filepath.Join(t.TempDir(), "s.env")
	if err := os.WriteFile(file, []byte("A=ordinary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.ofSpec(model.App{Name: "web", SecretEnv: file}); !slices.Equal(got, []string{"ordinary"}) {
		t.Errorf("the check masks %q", got)
	}
	if got := s.of(model.App{Name: "web"}); len(got) != 0 {
		t.Errorf("web learned %q", got)
	}
}

// TestPreviewErrorMasksSecret: the load error of a new preview quotes no secretEnv value.
func TestPreviewErrorMasksSecret(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    ports: [\"${TOKEN}\"]\n")
	c, err := New(scrubConfig(t, "sc", repo), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreatePreview(context.Background(), model.PreviewSpec{App: "sc", Branch: "main", AppSecret: true})
	if err == nil || !strings.Contains(err.Error(), redacted) || strings.Contains(err.Error(), scrubSecret) {
		t.Errorf("error %v, want the value masked", err)
	}
}

// TestMaskUnknown: a value from before a change that no daemon saw is masked whole, also when
// a known value or a marker hides a part of it; with nothing changed every word stays.
func TestMaskUnknown(t *testing.T) {
	now := []string{"shop", "correcthorse", "Host=newdb;User=admin8;Password=x2", "Host=newdb;User=admin8;Password=***"}
	for _, tc := range []struct{ name, old, new, wantOld, wantNew string }{
		{"starts with a known value", "serve shop-9f8a7b6c5d", "serve correcthorse", "serve ***", "serve *** (secret changed)"},
		{"cut at its marker", "serve Host=olddb;User=admin7;Password=***", "serve Host=newdb;User=admin8;Password=***", "serve ***", "serve *** (secret changed)"},
		{"twice, one old", "run correcthorse oldhorse", "run correcthorse correcthorse", "run *** ***", "run *** *** (secret changed)"},
		{"another word changed", "serve --port 80 correcthorse", "serve --port 81 correcthorse", "serve --port 80 ***", "serve --port 81 ***"},
	} {
		ch := model.FieldChange{Field: "command", Old: tc.old, New: tc.new}
		if scrubArgvChange(&ch, now); ch.Old != tc.wantOld || ch.New != tc.wantNew {
			t.Errorf("%s: %q > %q, want %q > %q", tc.name, ch.Old, ch.New, tc.wantOld, tc.wantNew)
		}
	}
	live := []string{"serve", "--db", "Host=olddb;User=admin7;Password=x1"}
	if got := scrubArgv(live, []string{"serve", "--db", now[2]}, now); !slices.Equal(got, []string{"serve", "--db", "***"}) {
		t.Errorf("argv %q", got)
	}
	if got := scrubArgv([]string{"/entrypoint.sh", "nginx"}, nil, now); !slices.Equal(got, []string{"/entrypoint.sh", "nginx"}) {
		t.Errorf("an argv from the image: %q", got)
	}
}
