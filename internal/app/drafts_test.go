package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

const draftCompose1 = "services:\n  web:\n    image: nginx:1.27\n"
const draftCompose2 = "services:\n  web:\n    image: nginx:1.27\n  cache:\n    image: redis:7\n"

// draftController is a controller with one mem host, a drafts dir and state
// dir of the test's own.
func draftController(t *testing.T, apps ...config.App) (*Controller, string) {
	t.Helper()
	base := t.TempDir()
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:   apps,
	}
	c, err := New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, base
}

func createDraft(t *testing.T, c *Controller, name string) {
	t.Helper()
	if _, err := c.CreateDraft(context.Background(), model.DraftSpec{Name: name, Host: "mock"}); err != nil {
		t.Fatalf("CreateDraft %s: %v", name, err)
	}
}

// sealDraft previews and seals the folder as it is now.
func sealDraft(t *testing.T, c *Controller, name, msg string) model.DraftSeal {
	t.Helper()
	pv, err := c.SealPreview(context.Background(), name)
	if err != nil || pv.Error != "" || pv.Token == "" {
		t.Fatalf("preview %s: %+v, %v", name, pv, err)
	}
	seal, err := c.SealDraft(context.Background(), name, pv.Token, msg)
	if err != nil {
		t.Fatalf("seal %s: %v", name, err)
	}
	return seal
}

func writeDraft(t *testing.T, c *Controller, name, rel, content string) {
	t.Helper()
	ver := ""
	if f, err := c.DraftRead(name, rel); err == nil {
		ver = f.Version
	}
	if _, err := c.DraftWrite(name, rel, content, ver); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestDraftCreateStarterAndRefusals(t *testing.T) {
	c, _ := draftController(t, config.App{Name: "gitea", Host: "mock", Repo: "file:///x"})
	ctx := context.Background()
	info, err := c.CreateDraft(ctx, model.DraftSpec{Name: "web", Host: "mock", Starter: "minimal"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if info.Path != "compose.yaml" || info.Seals != 0 {
		t.Errorf("info = %+v", info)
	}
	f, err := c.DraftRead("web", "compose.yaml")
	if err != nil || !strings.Contains(f.Content, "services: {}") {
		t.Errorf("starter = %q, %v", f.Content, err)
	}
	for name, spec := range map[string]model.DraftSpec{
		"bad name":      {Name: "Web", Host: "mock"},
		"app clash":     {Name: "gitea", Host: "mock"},
		"draft clash":   {Name: "web", Host: "mock"},
		"unknown host":  {Name: "api", Host: "nope"},
		"bad starter":   {Name: "api", Host: "mock", Starter: "full"},
		"relative path": {Name: "api", Host: "mock", SecretEnv: "x\ny"},
	} {
		if _, err := c.CreateDraft(ctx, spec); err == nil {
			t.Errorf("%s: want refusal", name)
		}
	}
	if _, err := c.CreateDraft(ctx, model.DraftSpec{Name: "web", Host: "mock"}); err == nil {
		t.Error("second create of web: want refusal")
	}
	if got := c.Drafts(); len(got) != 1 {
		t.Errorf("drafts = %+v, want only web", got)
	}
}

func TestDraftRefusesProjectRunningOnHost(t *testing.T) {
	c, _ := draftController(t)
	rt, _ := c.RuntimeFor("mock")
	// A running project named "old" blocks a draft called old.
	if err := rt.Up(context.Background(), model.App{Name: "old"}, &model.ComposeProject{Services: map[string]model.Service{"x": {Image: "a"}}}, ""); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := c.CreateDraft(context.Background(), model.DraftSpec{Name: "old", Host: "mock"}); err == nil {
		t.Error("create over a running project: want refusal")
	}
}

func TestDraftUnsealedStatusAndSealSyncs(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	st := c.Reconcile(ctx, "web", false)
	if st == nil || st.Sync != model.SyncUnknown || st.Error != "" || len(st.Warnings) == 0 {
		t.Fatalf("unsealed status = %+v", st)
	}
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	seal := sealDraft(t, c, "web", "first")
	if seal.Hash == "" || seal.Message != "first" {
		t.Errorf("seal = %+v", seal)
	}
	if got := c.Drafts()[0]; got.Seals != 1 || got.LastMessage != "first" {
		t.Errorf("drafts after seal = %+v", got)
	}
	st = c.Reconcile(ctx, "web", true)
	if st == nil || st.Error != "" || st.Sync == model.SyncError {
		t.Fatalf("sync after seal = %+v", st)
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, "web"); len(live) != 1 {
		t.Errorf("containers after sync = %d, want 1", len(live))
	}
}

func TestDraftSealPreviewBlocksBadCompose(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token != "" || !strings.Contains(pv.Error, "compose.yaml not found") {
		t.Fatalf("no compose file: preview = %+v, %v", pv, err)
	}
	writeDraft(t, c, "web", "compose.yaml", "services: [\n")
	pv, err = c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token != "" || pv.Error == "" {
		t.Fatalf("broken compose: preview = %+v, %v", pv, err)
	}
	if _, err := c.SealDraft(context.Background(), "web", "anything", "x"); err == nil {
		t.Error("seal with a broken compose: want refusal")
	}
}

func TestDraftSealRefusesChangedFolder(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token == "" {
		t.Fatalf("preview: %+v, %v", pv, err)
	}
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	if _, err := c.SealDraft(context.Background(), "web", pv.Token, "late"); err == nil || !strings.Contains(err.Error(), "preview") {
		t.Errorf("changed folder: want refusal to seal the old preview, got %v", err)
	}
	if got := c.Drafts()[0]; got.Seals != 0 {
		t.Errorf("refused seal still counted: %+v", got)
	}
}

func TestDraftSealRefusesEnvFile(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	if err := os.WriteFile(filepath.Join(c.draftFolder("web").Root, ".env"), []byte("T=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token != "" || !strings.Contains(pv.Error, ".env") {
		t.Errorf("preview with .env = %+v, %v", pv, err)
	}
}

func TestDraftWriteVersionConflict(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	v, err := c.DraftWrite("web", "compose.yaml", draftCompose1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DraftWrite("web", "compose.yaml", "x", "stale"); !errors.Is(err, draft.ErrConflict) {
		t.Errorf("stale write: want ErrConflict, got %v", err)
	}
	if _, err := c.DraftWrite("web", "compose.yaml", draftCompose2, v); err != nil {
		t.Errorf("current write: %v", err)
	}
	if _, err := c.DraftWrite("web", "../x", "x", ""); err == nil {
		t.Error("traversal write: want error")
	}
	if _, err := c.DraftRead("nope", "compose.yaml"); err == nil {
		t.Error("read of an unknown draft: want error")
	}
}

func TestDraftRollbackRestoresFiles(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	first := sealDraft(t, c, "web", "one")
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	sealDraft(t, c, "web", "two")
	if err := c.RollbackDraft("web", "not-a-seal", "web"); err == nil {
		t.Error("rollback to an unknown seal: want error")
	}
	if err := c.RollbackDraft("web", first.Hash, "web"); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	f, err := c.DraftRead("web", "compose.yaml")
	if err != nil || f.Content != draftCompose1 {
		t.Errorf("after rollback compose = %q, %v", f.Content, err)
	}
	det, err := c.DraftDetail("web")
	if err != nil || len(det.Seals) != 2 {
		t.Fatalf("detail after rollback = %+v, %v", det, err)
	}
	if len(det.Pending) != 1 {
		t.Errorf("after rollback the folder differs from the newest seal: pending = %+v", det.Pending)
	}
}

// TestDraftDetailCountsLines: each file has its line count, also in a folder
// that cannot be sealed; the list of files keeps its shape.
func TestDraftDetailCountsLines(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	writeDraft(t, c, "web", "open.txt", "a\nb")
	want := map[string]int{"compose.yaml": strings.Count(draftCompose1, "\n"), "open.txt": 2}
	det, err := c.DraftDetail("web")
	if err != nil || !maps.Equal(det.Lines, want) || len(det.Files) != 2 {
		t.Fatalf("lines = %v, files %v, %v; want %v", det.Lines, det.Files, err, want)
	}
	root := c.draftFolder("web").Root
	for name, data := range map[string]string{".env": "T=1\n", "logo.png": "\x89PNG\x00"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want[".env"] = 1
	det, err = c.DraftDetail("web")
	if err != nil || !maps.Equal(det.Lines, want) || len(det.Files) != 4 {
		t.Errorf("not sealable: lines = %v, files %v, %v; want %v", det.Lines, det.Files, err, want)
	}
}

// downRecorder is a mem runtime that records the projects Down is called for.
type downRecorder struct {
	*mem.Runtime
	projects []string
}

func (d *downRecorder) Down(ctx context.Context, project string) error {
	d.projects = append(d.projects, project)
	return d.Runtime.Down(ctx, project)
}

func TestDraftDiscardNeedsNameAndKeepsVolumes(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	rec := &downRecorder{Runtime: mem.New()}
	c.mu.Lock()
	c.runtimes["mock"] = rec
	c.mu.Unlock()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "one")
	c.Reconcile(ctx, "web", true)
	if err := c.DiscardDraft(ctx, "web", "yes"); err == nil {
		t.Error("discard without the name: want refusal")
	}
	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if len(rec.projects) != 1 || rec.projects[0] != "web" {
		t.Errorf("Down projects = %v, want the draft's own project", rec.projects)
	}
	if _, err := os.Stat(filepath.Join(base, "drafts", "web")); !os.IsNotExist(err) {
		t.Errorf("folder still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "repos", "drafts", "web.git")); !os.IsNotExist(err) {
		t.Errorf("store still there: %v", err)
	}
	if _, ok := c.appFor("web"); ok {
		t.Error("discarded draft still an app")
	}
	if len(c.Drafts()) != 0 {
		t.Errorf("registry still lists web: %+v", c.Drafts())
	}
}

func TestDraftRegistrySurvivesRestart(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "kept")
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	again, err := New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	got := again.Drafts()
	if len(got) != 1 || got[0].Seals != 1 || got[0].LastMessage != "kept" {
		t.Errorf("after restart drafts = %+v", got)
	}
	if _, ok := again.appFor("web"); !ok {
		t.Error("draft is not an app after restart")
	}
}

func TestDraftSurvivesReload(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:   []config.App{{Name: "gitea", Host: "mock", Repo: "file:///x"}},
	}
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := c.appFor("web"); !ok {
		t.Error("reload dropped the draft")
	}
	// An app named like an unpublished draft blocks it: its status is an
	// error, and the draft stays an app of its own.
	clash := &config.Config{
		Drafts: cfg.Drafts,
		Hosts:  cfg.Hosts,
		Apps:   []config.App{{Name: "web", Host: "mock", Repo: "file:///x"}},
	}
	if _, err := c.Reload(clash, false); err != nil {
		t.Fatalf("reload with an app named like a draft: %v", err)
	}
	st, ok := c.Store.Get("web")
	if !ok || st.Sync != model.SyncError || !strings.Contains(st.Error, "project owned by draft web") {
		t.Errorf("blocked app status = %+v, want an error naming the draft", st)
	}
	if c.handedOver("web") {
		t.Error("an unpublished draft is handed over")
	}
}

func TestDraftHashRefusesOptionLikeInput(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	if err := c.RollbackDraft("web", "--all", "web"); err == nil {
		t.Error("option-like seal hash: want refusal")
	}
}

// TestConfigAppCountLeavesDraftsOut: the setup checklist's count is the
// config's apps only; a draft placed among the controller's apps is not one.
func TestConfigAppCountLeavesDraftsOut(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "wip")
	if n := c.ConfigAppCount(); n != 0 {
		t.Fatalf("no config app + one draft: count %d, want 0", n)
	}
	c2, _ := draftController(t, config.App{Name: "blog", Repo: "https://git.example/blog.git", Host: "mock", Path: "compose.yaml"})
	createDraft(t, c2, "wip")
	if n := c2.ConfigAppCount(); n != 1 {
		t.Fatalf("one config app + one draft: count %d, want 1", n)
	}
}

// TestDiscardDraftForgetsAppState: a discarded draft leaves no per-app entry
// behind except its publish lock, which is kept on purpose: dropping it could
// split a publish that is taking it right now in two.
func TestDiscardDraftForgetsAppState(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "one")
	c.Reconcile(ctx, "web", true)
	c.publishLock("web")
	c.mu.Lock()
	s := c.stateLocked("web")
	s.pollAt = time.Now()
	s.notConverged = "pending"
	s.failed = &failedApply{desired: "x"}
	s.paused = true
	s.gitDown, s.gitDownHost = true, "git.example"
	c.mu.Unlock()
	before := appStateLeft(c, "web")
	for _, want := range []string{"pollAt", "notConverged", "failed", "paused", "gitDown", "goodRev", "claimOf", "source.revs", "tracker", "status"} {
		if !slices.Contains(before, want) {
			t.Fatalf("before the discard %s holds no entry for web: %v", want, before)
		}
	}

	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if left := appStateLeft(c, "web"); !slices.Equal(left, []string{"pubLocks"}) {
		t.Errorf("after the discard the controller holds web in %v, want only pubLocks", left)
	}
	wantPausedFile(t, c, `{"apps":[]}`+"\n")
}

// TestDraftInfoNamesSecretEnv: a draft tells the path of its secret env file, as it was
// given, and never what is in it.
func TestDraftInfoNamesSecretEnv(t *testing.T) {
	c, _ := draftController(t)
	file := filepath.Join(t.TempDir(), "web.env")
	if err := os.WriteFile(file, []byte("PW=hunter2secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := c.CreateDraft(context.Background(), model.DraftSpec{Name: "web", Host: "mock", SecretEnv: file})
	if err != nil {
		t.Fatal(err)
	}
	if info.SecretEnv != file || c.Drafts()[0].SecretEnv != file {
		t.Errorf("secretEnv %q and %q, want %q", info.SecretEnv, c.Drafts()[0].SecretEnv, file)
	}
	if text := fmt.Sprintf("%+v", c.Drafts()); strings.Contains(text, "hunter2secret") {
		t.Errorf("the content is in %s", text)
	}
}

// A draft whose project another app owns is discarded without a compose down.
func TestDraftDiscardLeavesAnotherAppsProject(t *testing.T) {
	y := config.App{Name: "y", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	c, base := draftController(t, y)
	createDraft(t, c, "web")
	loseProject(t, c, "web", "y")
	before := liveIDs(t, c, "web")

	if err := c.DiscardDraft(context.Background(), "web", "web"); err != nil {
		t.Fatal(err)
	}
	if got := liveIDs(t, c, "web"); got != before || got == "" {
		t.Errorf("y's containers = %q, want %q", got, before)
	}
	if owner, _ := c.claimedBy("mock", "web"); owner != "y" {
		t.Errorf("project web is owned by %q, want y", owner)
	}
	if d := c.Drafts(); len(d) != 0 {
		t.Errorf("the draft is still listed: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(base, "drafts", "web")); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	want := "draft discarded: its project belongs to y, whose containers are left alone; folder and store removed"
	if evs := c.Store.Events("web", 1); len(evs) != 1 || evs[0].Summary != want {
		t.Errorf("last event = %+v, want %q", evs, want)
	}
}
