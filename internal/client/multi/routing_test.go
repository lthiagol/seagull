package multi

import (
	"context"
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The methods of rec that only these tests call: each notes every argument it
// gets, a spec with all its fields.

func (r *rec) Credentials(context.Context) ([]model.Credential, error) {
	return []model.Credential{{Host: "git.example.com", Username: r.user, UsedBy: []string{"web"}}}, nil
}

func (r *rec) Refresh(_ context.Context, app string) error {
	r.note("refresh %s", app)
	return nil
}

func (r *rec) Logs(_ context.Context, app, container string, tail int) ([]model.LogLine, error) {
	r.note("app logs %s %s tail=%d", app, container, tail)
	return nil, nil
}

func (r *rec) Image(_ context.Context, app, container string) (model.ImageInfo, error) {
	r.note("image %s %s", app, container)
	return model.ImageInfo{}, nil
}

func (r *rec) Compose(_ context.Context, app string) (model.ComposeView, error) {
	r.note("compose %s", app)
	return model.ComposeView{}, nil
}

func (r *rec) DraftDetail(_ context.Context, draft string) (model.DraftDetail, error) {
	r.note("detail %s", draft)
	return model.DraftDetail{}, nil
}

func (r *rec) DraftRead(_ context.Context, draft, path string) (model.DraftFile, error) {
	r.note("read %s %s", draft, path)
	return model.DraftFile{}, nil
}

func (r *rec) DraftWrite(_ context.Context, draft, path, content, version string) (string, error) {
	r.note("write %s %s %s %s", draft, path, content, version)
	return "", nil
}

func (r *rec) DraftRemove(_ context.Context, draft, path string) error {
	r.note("remove %s %s", draft, path)
	return nil
}

func (r *rec) DraftMkdir(_ context.Context, draft, path string) error {
	r.note("mkdir %s %s", draft, path)
	return nil
}

func (r *rec) SealPreview(_ context.Context, draft string) (model.SealPreview, error) {
	r.note("seal preview %s", draft)
	return model.SealPreview{}, nil
}

func (r *rec) SealDraft(_ context.Context, draft, token, message string) (model.DraftSeal, error) {
	r.note("seal %s %s %s", draft, token, message)
	return model.DraftSeal{}, nil
}

func (r *rec) RollbackDraft(_ context.Context, draft, seal, confirm string) error {
	r.note("rollback %s %s confirm=%s", draft, seal, confirm)
	return nil
}

func (r *rec) SetDraftAutoSync(_ context.Context, draft string, on bool) error {
	r.note("autosync %s %v", draft, on)
	return nil
}

func (r *rec) PublishDraft(_ context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error) {
	r.note("publish %s %+v", draft, spec)
	return model.PublishResult{}, nil
}

func (r *rec) SetPreviewExpiry(_ context.Context, preview, expire string) error {
	r.note("expiry %s %s", preview, expire)
	return nil
}

func (r *rec) DiscardPreview(_ context.Context, preview, confirm string) error {
	r.note("discard preview %s confirm=%s", preview, confirm)
	return nil
}

func (r *rec) CheckApp(_ context.Context, spec model.AppSpec) (model.AppCheck, error) {
	r.note("check app %+v", spec)
	return model.AppCheck{}, nil
}

func (r *rec) AddApp(_ context.Context, spec model.AppSpec) (model.AppCheck, error) {
	r.note("add app %+v", spec)
	return model.AppCheck{}, nil
}

func (r *rec) RemoveApp(_ context.Context, name, confirm string) error {
	r.note("remove app %s confirm=%s", name, confirm)
	return nil
}

func (r *rec) SetApp(_ context.Context, name string, s model.AppSettings) error {
	r.note("set app %s %s", name, *s.Interval)
	return nil
}

func (r *rec) CheckCredential(_ context.Context, spec model.CredSpec) (model.CredCheck, error) {
	r.note("check cred %+v", spec)
	return model.CredCheck{}, nil
}

func (r *rec) SaveCredential(_ context.Context, spec model.CredSpec) (model.CredCheck, error) {
	r.note("save cred %+v", spec)
	return model.CredCheck{}, nil
}

func (r *rec) RemoveCredential(_ context.Context, host, confirm string) error {
	r.note("remove cred %s confirm=%s", host, confirm)
	return nil
}

// everyDaemon are the Backend methods that take no name: they read or command
// all the daemons, and have tests of their own.
var everyDaemon = map[string]bool{"Snapshot": true, "Orphans": true, "Watch": true, "CheckUpdates": true, "Credentials": true}

func appSpec(key string) model.AppSpec {
	return model.AppSpec{Name: key, Repo: "url", Ref: "main", Path: "a.yml", Host: key, SecretEnv: "sops.env"}
}

func credSpec(key string) model.CredSpec {
	return model.CredSpec{Host: key, Username: "bot", Token: "tok", TestRepo: "url"}
}

// routed is, for each Backend method that takes a name, a call with the key of
// "web" on one daemon (in every field that takes a name, a typed confirm
// too), and what that daemon must get.
var routed = map[string]struct {
	call func(ctx context.Context, b client.Backend, key string) error
	want string
}{
	"Events": {func(ctx context.Context, b client.Backend, key string) error {
		_, _, err := b.Events(ctx, client.EventQuery{App: key, Host: key})
		return err
	}, `events app="web" host="web"`},
	"Sync":    {func(ctx context.Context, b client.Backend, key string) error { return b.Sync(ctx, key) }, "sync web"},
	"Refresh": {func(ctx context.Context, b client.Backend, key string) error { return b.Refresh(ctx, key) }, "refresh web"},
	"Lifecycle": {func(ctx context.Context, b client.Backend, key string) error {
		return b.Lifecycle(ctx, key, "stop")
	}, "lifecycle web stop"},
	"SetPaused": {func(ctx context.Context, b client.Backend, key string) error {
		return b.SetPaused(ctx, key, true)
	}, "paused web true"},
	"Logs": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.Logs(ctx, key, "c1", 5)
		return err
	}, "app logs web c1 tail=5"},
	"Image": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.Image(ctx, key, "c1")
		return err
	}, "image web c1"},
	"Inventory": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.Inventory(ctx, key)
		return err
	}, "inventory web"},
	"HostContainerLogs": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.HostContainerLogs(ctx, key, "c1", 5)
		return err
	}, "logs web c1 tail=5"},
	"HostContainerStats": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.HostContainerStats(ctx, key, "c1")
		return err
	}, "stats web c1"},
	"Compose": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.Compose(ctx, key)
		return err
	}, "compose web"},
	"CreateDraft": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.CreateDraft(ctx, model.DraftSpec{Name: "new", Host: key, Starter: "web", SecretEnv: "env", From: key, UseAppSecret: true})
		return err
	}, "create {Name:new Host:web Starter:web SecretEnv:env From:web UseAppSecret:true}"},
	"DraftDetail": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.DraftDetail(ctx, key)
		return err
	}, "detail web"},
	"DraftRead": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.DraftRead(ctx, key, "a.yml")
		return err
	}, "read web a.yml"},
	"DraftWrite": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.DraftWrite(ctx, key, "a.yml", "text", "v1")
		return err
	}, "write web a.yml text v1"},
	"DraftRemove": {func(ctx context.Context, b client.Backend, key string) error {
		return b.DraftRemove(ctx, key, "a.yml")
	}, "remove web a.yml"},
	"DraftMkdir": {func(ctx context.Context, b client.Backend, key string) error {
		return b.DraftMkdir(ctx, key, "conf")
	}, "mkdir web conf"},
	"SealPreview": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.SealPreview(ctx, key)
		return err
	}, "seal preview web"},
	"SealDraft": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.SealDraft(ctx, key, "tok", "msg")
		return err
	}, "seal web tok msg"},
	"RollbackDraft": {func(ctx context.Context, b client.Backend, key string) error {
		return b.RollbackDraft(ctx, key, "s1", key)
	}, "rollback web s1 confirm=web"},
	"SetDraftAutoSync": {func(ctx context.Context, b client.Backend, key string) error {
		return b.SetDraftAutoSync(ctx, key, true)
	}, "autosync web true"},
	"DiscardDraft": {func(ctx context.Context, b client.Backend, key string) error {
		return b.DiscardDraft(ctx, key, key)
	}, "discard web confirm=web"},
	"PublishDraft": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.PublishDraft(ctx, key, model.PublishSpec{URL: "url", Branch: "main", Path: "a", History: "seals", Message: "msg", Confirm: key})
		return err
	}, "publish web {URL:url Branch:main Path:a History:seals Message:msg Confirm:web}"},
	"CreatePreview": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.CreatePreview(ctx, model.PreviewSpec{Name: "new", App: key, Branch: "b", Host: key, Expire: "24h", AppSecret: true})
		return err
	}, "preview {App:web Branch:b Name:new Host:web Expire:24h AppSecret:true}"},
	"SetPreviewExpiry": {func(ctx context.Context, b client.Backend, key string) error {
		return b.SetPreviewExpiry(ctx, key, "24h")
	}, "expiry web 24h"},
	"DiscardPreview": {func(ctx context.Context, b client.Backend, key string) error {
		return b.DiscardPreview(ctx, key, key)
	}, "discard preview web confirm=web"},
	"CheckApp": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.CheckApp(ctx, appSpec(key))
		return err
	}, "check app {Name:web Repo:url Ref:main Path:a.yml Host:web SecretEnv:sops.env}"},
	"AddApp": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.AddApp(ctx, appSpec(key))
		return err
	}, "add app {Name:web Repo:url Ref:main Path:a.yml Host:web SecretEnv:sops.env}"},
	"RemoveApp": {func(ctx context.Context, b client.Backend, key string) error {
		return b.RemoveApp(ctx, key, key)
	}, "remove app web confirm=web"},
	"SetApp": {func(ctx context.Context, b client.Backend, key string) error {
		every := "15m"
		return b.SetApp(ctx, key, model.AppSettings{Interval: &every})
	}, "set app web 15m"},
	"SetSettings": {func(ctx context.Context, b client.Backend, key string) error {
		every := "15m"
		return b.SetSettings(ctx, key, model.Settings{Interval: &every})
	}, `settings "web" 15m`},
	"CheckCredential": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.CheckCredential(ctx, credSpec(key))
		return err
	}, "check cred {Host:web Username:bot Token:tok TestRepo:url}"},
	"SaveCredential": {func(ctx context.Context, b client.Backend, key string) error {
		_, err := b.SaveCredential(ctx, credSpec(key))
		return err
	}, "save cred {Host:web Username:bot Token:tok TestRepo:url}"},
	"RemoveCredential": {func(ctx context.Context, b client.Backend, key string) error {
		return b.RemoveCredential(ctx, key, key)
	}, "remove cred web confirm=web"},
}

// TestEveryNamedCallReachesOnlyItsDaemon: each Backend method that takes a name
// calls the daemon the key names, once, with the names that daemon knows, and
// no other daemon. Both daemons have the same names, so a wrong one would
// answer too. A method that is in neither list fails: say where it goes.
func TestEveryNamedCallReachesOnlyItsDaemon(t *testing.T) {
	methods := reflect.TypeFor[client.Backend]()
	for i := range methods.NumMethod() {
		name := methods.Method(i).Name
		if _, ok := routed[name]; ok == everyDaemon[name] {
			t.Errorf("Backend.%s: want it in one of routed and everyDaemon", name)
		}
	}
	for name, tc := range routed {
		if _, ok := methods.MethodByName(name); !ok {
			t.Errorf("%s is not a Backend method", name)
		}
		for _, daemon := range []string{"lakeside", "seashore"} {
			be, its, other := two(t)
			if daemon == "seashore" {
				its, other = other, its
			}
			if err := tc.call(context.Background(), be, daemon+"/web"); err != nil {
				t.Errorf("%s on %s: %v", name, daemon, err)
			}
			if got := its.Calls(); !reflect.DeepEqual(got, []string{tc.want}) {
				t.Errorf("%s on %s: it got %q, want %q", name, daemon, got, tc.want)
			}
			if got := other.Calls(); len(got) != 0 {
				t.Errorf("%s on %s: the other daemon got %q", name, daemon, got)
			}
		}
	}
}

// TestCredentialsNameTheirDaemon: the credentials of both daemons are listed, each
// with the key of its own daemon, also for the same git host.
func TestCredentialsNameTheirDaemon(t *testing.T) {
	be, a, b := two(t)
	a.user, b.user = "bot-a", "bot-b"
	got, err := be.Credentials(context.Background())
	want := []model.Credential{
		{Host: "lakeside/git.example.com", Username: "bot-a", UsedBy: []string{"lakeside/web"}},
		{Host: "seashore/git.example.com", Username: "bot-b", UsedBy: []string{"seashore/web"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Credentials = %+v, %v; want %+v", got, err, want)
	}
}
