package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// bareRepo is an empty bare repository and its file:// URL.
func bareRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v: %s", err, out)
	}
	return "file://" + dir
}

// publishTo publishes the draft's sealed history to url on main, with the
// draft's name as confirm.
func publishTo(t *testing.T, c *Controller, name, url string) model.PublishResult {
	t.Helper()
	res, err := c.PublishDraft(context.Background(), name, model.PublishSpec{URL: url, Branch: "main", History: "full", Confirm: name})
	if err != nil {
		t.Fatalf("publish %s: %v", name, err)
	}
	return res
}

// appCfg is the config of a controller with one mem host and the drafts dir of
// base, plus apps.
func appCfg(base string, apps ...config.App) *config.Config {
	return &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:   apps,
	}
}

// liveIDs are the container ids of a compose project on the mock host.
func liveIDs(t *testing.T, c *Controller, project string) string {
	t.Helper()
	rt, ok := c.RuntimeFor("mock")
	if !ok {
		t.Fatal("no mock host")
	}
	live, err := rt.ListContainers(context.Background(), project)
	if err != nil {
		t.Fatalf("list %s: %v", project, err)
	}
	var ids []string
	for _, ct := range live {
		ids = append(ids, ct.ID)
	}
	return strings.Join(ids, ",")
}

// runDraft seals and deploys the draft web on the mock host.
func runDraft(t *testing.T, c *Controller, name string) {
	t.Helper()
	sealDraft(t, c, name, "first cut")
	if st := c.Reconcile(context.Background(), name, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("draft %s did not deploy: %+v", name, st)
	}
}

func TestPublishPushesSealedHistoryAndReturnsTheSnippet(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	sealDraft(t, c, "web", "second")
	writeDraft(t, c, "web", "notes.txt", "unsealed\n")
	url := bareRepo(t)

	res := publishTo(t, c, "web", url)
	for _, want := range []string{"apps:", "name: web", "repo: " + url, "ref: main", "path: compose.yaml", "host: mock", "autoSync: false"} {
		if !strings.Contains(res.Snippet, want) {
			t.Errorf("snippet lacks %q:\n%s", want, res.Snippet)
		}
	}
	if len(res.Unsealed) != 1 || res.Unsealed[0].Path != "notes.txt" {
		t.Errorf("unsealed = %+v, want notes.txt reported and left out", res.Unsealed)
	}
	info := c.Drafts()[0]
	if info.Published == nil || info.Published.Commit != res.Commit || info.Published.URL != url {
		t.Errorf("published record = %+v, want commit %s", info.Published, res.Commit)
	}
	det, err := c.DraftDetail("web")
	if err != nil || det.Snippet != res.Snippet {
		t.Errorf("detail snippet = %q, %v; want the publish snippet", det.Snippet, err)
	}
}

func TestPublishSquashNeedsAMessageAndKeepsTheRecord(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	url := bareRepo(t)
	spec := model.PublishSpec{URL: url, Branch: "main", History: "squash", Confirm: "web"}
	if _, err := c.PublishDraft(context.Background(), "web", spec); err == nil {
		t.Fatal("squash without a message: want refusal")
	}
	spec.Message = "release one"
	res, err := c.PublishDraft(context.Background(), "web", spec)
	if err != nil {
		t.Fatalf("squash: %v", err)
	}
	if res.Commit == "" || c.Drafts()[0].Published.Commit != res.Commit {
		t.Errorf("squash result %+v, record %+v", res, c.Drafts()[0].Published)
	}
}

func TestPublishRefusals(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	url := bareRepo(t)
	ctx := context.Background()
	spec := model.PublishSpec{URL: url, Branch: "main", History: "full", Confirm: "web"}

	if _, err := c.PublishDraft(ctx, "web", spec); err == nil {
		t.Error("unsealed draft: want refusal")
	}
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	bad := spec
	bad.Confirm = "wrong"
	if _, err := c.PublishDraft(ctx, "web", bad); err == nil {
		t.Error("publish without the draft name: want refusal")
	}
	for _, repo := range []string{"https://user:secret@example.com/x.git", "https://token@example.com/x.git", "--upload-pack=x", "https://example.com/x.git#frag", "user:secret@example.com:x.git"} {
		creds := spec
		creds.URL = repo
		_, err := c.PublishDraft(ctx, "web", creds)
		if err == nil {
			t.Errorf("repo %q: want refusal", repo)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
			t.Errorf("refusal echoes the credential: %v", err)
		}
	}
	if c.Drafts()[0].Published != nil {
		t.Error("a refused publish recorded a repo")
	}
}

// A config app of the draft's name on the published repo, ref and path takes
// the draft over: the containers stay, the draft is read-only, and the app's
// first diff is empty.
func TestHandoverOnReloadKeepsContainers(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	before := liveIDs(t, c, "web")
	if before == "" {
		t.Fatal("no containers after the first seal")
	}
	url := bareRepo(t)
	publishTo(t, c, "web", url)

	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !c.Drafts()[0].HandedOver {
		t.Fatal("published draft with a matching app is not handed over")
	}
	if _, err := c.DraftWrite("web", "compose.yaml", draftCompose2, ""); err == nil {
		t.Error("handed-over draft accepts a write")
	}
	if err := c.SetDraftAutoSync("web", true); err == nil {
		t.Error("handed-over draft accepts an autosync change")
	}
	st := c.Reconcile(ctx, "web", false)
	if st == nil || st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("app's first pass = %+v, want synced with an empty diff", st)
	}
	if after := liveIDs(t, c, "web"); after != before {
		t.Errorf("containers changed on handover: %s -> %s", before, after)
	}
}

// Publishing with the app already in the config hands over at once.
func TestPublishHandsOverAnAppAlreadyInConfig(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if c.Drafts()[0].HandedOver {
		t.Fatal("unpublished draft is handed over")
	}
	publishTo(t, c, "web", url)
	if !c.Drafts()[0].HandedOver {
		t.Error("publish did not hand the draft over to the matching app")
	}
}

// An app of the draft's name that does not match is blocked: an error status,
// no reconcile, and the draft's containers stay as they are.
func TestMismatchedAppIsBlockedAndDraftKeepsRunning(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	before := liveIDs(t, c, "web")
	publishTo(t, c, "web", bareRepo(t))

	other := config.App{Name: "web", Host: "mock", Repo: bareRepo(t), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, other), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if c.Drafts()[0].HandedOver {
		t.Fatal("a mismatched app took the draft over")
	}
	st := c.Reconcile(ctx, "web", true)
	if st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "project owned by draft web") {
		t.Fatalf("blocked app's pass = %+v, want an error naming the draft", st)
	}
	if after := liveIDs(t, c, "web"); after != before {
		t.Errorf("a blocked app touched the containers: %s -> %s", before, after)
	}
}

// Discarding a handed-over draft removes its folder, store and record only:
// the app's containers keep running.
func TestDiscardHandedOverDraftLeavesContainers(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	before := liveIDs(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	c.mu.Lock()
	c.stateLocked("web").goodRev = "deployedrev" // the app's deployed revision
	c.mu.Unlock()
	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	c.mu.Lock()
	kept := c.peekLocked("web").goodRev
	c.mu.Unlock()
	if kept != "deployedrev" {
		t.Errorf("discarding the handed-over draft dropped the app's deployed revision: %q", kept)
	}
	if after := liveIDs(t, c, "web"); after != before || after == "" {
		t.Errorf("discard touched the app's containers: %s -> %s", before, after)
	}
	if len(c.Drafts()) != 0 {
		t.Error("discarded draft is still listed")
	}
	if _, ok := c.appFor("web"); !ok {
		t.Error("the app that took the draft over is gone")
	}
}

// A published draft nobody took over is discarded as before: compose down.
func TestDiscardPublishedDraftStillRunsComposeDown(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	publishTo(t, c, "web", bareRepo(t))
	if err := c.DiscardDraft(context.Background(), "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if after := liveIDs(t, c, "web"); after != "" {
		t.Errorf("containers left after discarding an unowned draft: %s", after)
	}
}

// gitIn runs git in dir for a test, with a fixed identity.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// composeRepo is a file:// repo whose main branch holds compose.yaml.
func composeRepo(t *testing.T, compose string) string {
	t.Helper()
	dir := t.TempDir()
	bare := filepath.Join(dir, "repo.git")
	work := filepath.Join(dir, "work")
	gitIn(t, dir, "init", "--bare", "-q", "--initial-branch=main", bare)
	gitIn(t, dir, "init", "-q", "--initial-branch=main", work)
	if err := os.WriteFile(filepath.Join(work, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", "compose.yaml")
	gitIn(t, work, "commit", "-q", "-m", "compose")
	gitIn(t, work, "push", "-q", bare, "main")
	return "file://" + bare
}

// namedCompose is a compose file whose project is name.
func namedCompose(name string) string {
	return "name: " + name + "\nservices:\n  web:\n    image: nginx:1.27\n"
}

// A config app whose compose name is a running draft's name cannot reconcile
// the draft's project: its load is refused and the containers stay.
func TestAppWithADraftsProjectNameIsRefused(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	before := liveIDs(t, c, "web")

	api := config.App{Name: "api", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, api), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	st := c.Reconcile(context.Background(), "api", true)
	if st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "project web owned by web") {
		t.Fatalf("api's pass = %+v, want the project owned by web", st)
	}
	if after := liveIDs(t, c, "web"); after != before {
		t.Errorf("api touched the draft's containers: %s -> %s", before, after)
	}
}

// Two apps with one compose name: the first owns the project, the second is
// refused; when the first is removed from the config, the second takes it.
func TestTwoAppsWithOneComposeNameAndRelease(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	a := config.App{Name: "a", Host: "mock", Repo: composeRepo(t, namedCompose("shop")), Ref: "main", Path: "compose.yaml"}
	b := config.App{Name: "b", Host: "mock", Repo: composeRepo(t, namedCompose("shop")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, a, b), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("first app's pass = %+v, want synced", st)
	}
	before := liveIDs(t, c, "shop")
	if st := c.Reconcile(ctx, "b", true); st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "project shop owned by a") {
		t.Fatalf("second app's pass = %+v, want the project owned by a", st)
	}
	if after := liveIDs(t, c, "shop"); after != before {
		t.Errorf("second app touched the project: %s -> %s", before, after)
	}

	if _, err := c.Reload(appCfg(base, b), false); err != nil {
		t.Fatalf("reload without a: %v", err)
	}
	if st := c.Reconcile(ctx, "b", true); st == nil || st.Error != "" {
		t.Fatalf("after a is removed, b's pass = %+v, want no error", st)
	}
}

// A handover is kept when the app's repo, ref or path change later: the draft
// stays read-only, and the app is not blocked. It survives a restart too.
func TestHandoverIsKeptWhenTheAppChanges(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	app.Ref = "prod" // a ref that does not exist: the app's own pass fails
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload with a new ref: %v", err)
	}
	if !c.handedOver("web") {
		t.Fatal("changing the app's ref gave the draft back")
	}
	if st, ok := c.Store.Get("web"); ok && strings.Contains(st.Error, "owned by draft") {
		t.Errorf("the handed-over app is blocked: %s", st.Error)
	}
	if _, err := c.DraftWrite("web", "compose.yaml", draftCompose2, ""); err == nil {
		t.Error("handed-over draft accepts a write")
	}

	again, err := New(appCfg(base, app), filepath.Join(base, "repos"))
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !again.handedOver("web") {
		t.Error("the handover did not survive a restart")
	}
}

// An app that took a draft over and names another project in its compose file
// keeps that project at a reload: no other app can take it.
func TestReloadKeepsTheProjectOfAHandedOverApp(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	web := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, web), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	web.Repo = composeRepo(t, namedCompose("shop"))
	other := config.App{Name: "other", Host: "mock", Repo: composeRepo(t, namedCompose("shop")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, web), false); err != nil {
		t.Fatalf("reload with the new repo: %v", err)
	}
	if st := c.Reconcile(ctx, "web", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("web's pass = %+v, want synced", st)
	}
	if _, err := c.Reload(appCfg(base, web, other), false); err != nil {
		t.Fatalf("reload with other: %v", err)
	}
	if owner, _ := c.claimedBy("mock", "shop"); owner != "web" {
		t.Errorf("after the reload shop is owned by %q, want web", owner)
	}
	if st := c.Reconcile(ctx, "other", true); st == nil || !strings.Contains(st.Error, "project shop owned by web") {
		t.Errorf("other's pass = %+v, want the project owned by web", st)
	}
	if st := c.Reconcile(ctx, "web", false); st == nil || st.Sync != model.SyncSynced {
		t.Errorf("web's pass after the reload = %+v, want synced", st)
	}
}

// An app that took a draft over gives its project back when it leaves the config,
// also while another app holds the draft's own project: the same app under a new
// name syncs it.
func TestHandedOverAppThatLeavesFreesItsProject(t *testing.T) {
	for _, tc := range []struct {
		name             string
		renamed, webBusy bool
	}{{"renamed", true, false}, {"renamed, draft's project taken", true, true}, {"removed", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			c, base := draftController(t)
			ctx := context.Background()
			createDraft(t, c, "web")
			writeDraft(t, c, "web", "compose.yaml", draftCompose1)
			runDraft(t, c, "web")
			url := bareRepo(t)
			publishTo(t, c, "web", url)
			app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
			if _, err := c.Reload(appCfg(base, app), false); err != nil {
				t.Fatalf("reload: %v", err)
			}
			app.Repo = composeRepo(t, namedCompose("shop"))
			if _, err := c.Reload(appCfg(base, app), false); err != nil {
				t.Fatalf("reload with the new repo: %v", err)
			}
			if st := c.Reconcile(ctx, "web", true); st == nil || st.Sync != model.SyncSynced {
				t.Fatalf("web's pass = %+v, want synced", st)
			}
			wantWeb := "web"
			if tc.webBusy {
				wantWeb = "api"
				c.mu.Lock()
				c.claimLocked("mock", "web", "api")
				c.mu.Unlock()
			}

			next := appCfg(base)
			if tc.renamed {
				app.Name = "shopapp"
				next = appCfg(base, app)
			}
			if _, err := c.Reload(next, false); err != nil {
				t.Fatalf("reload without web: %v", err)
			}
			if owner, held := c.claimedBy("mock", "shop"); held {
				t.Errorf("shop is still owned by %s", owner)
			}
			if owner, _ := c.claimedBy("mock", "web"); owner != wantWeb {
				t.Errorf("the draft's project is owned by %q, want %s", owner, wantWeb)
			}
			if !tc.renamed {
				return
			}
			if st := c.Reconcile(ctx, "shopapp", true); st == nil || st.Sync != model.SyncSynced {
				t.Errorf("shopapp's pass = %+v, want synced", st)
			}
			if owner, _ := c.claimedBy("mock", "shop"); owner != "shopapp" {
				t.Errorf("shop is owned by %q, want shopapp", owner)
			}
		})
	}
}

// Discarding a draft that blocked a config app lets the app run: it is listed
// and it reconciles without a config edit.
func TestDiscardingABlockedDraftLetsTheAppRun(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	app := config.App{Name: "web", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if st, ok := c.Store.Get("web"); !ok || !strings.Contains(st.Error, "owned by draft web") {
		t.Fatalf("status before the discard = %+v, want the block", st)
	}
	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if _, ok := c.appFor("web"); !ok {
		t.Fatal("the app is not listed after the discard")
	}
	st := c.Reconcile(ctx, "web", true)
	if st == nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("app's pass after the discard = %+v, want synced", st)
	}
}

// A remote that never answers fails the publish at the timeout, and the draft
// stays writable meanwhile: the push holds no draft lock.
func TestPublishToAHungRemoteReleasesTheDraft(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")

	dir := t.TempDir()
	ssh := filepath.Join(dir, "silent-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", ssh)
	old := draft.PublishTimeout
	draft.PublishTimeout = 300 * time.Millisecond
	t.Cleanup(func() { draft.PublishTimeout = old })

	done := make(chan error, 1)
	go func() {
		_, err := c.PublishDraft(context.Background(), "web", model.PublishSpec{URL: "ssh://example.invalid/x.git",
			Branch: "main", History: "full", Confirm: "web"})
		done <- err
	}()
	written := make(chan error, 1)
	go func() {
		_, err := c.DraftWrite("web", "notes.txt", "while publishing\n", "")
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("write during the publish: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write waited for a publish to a hung remote")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no answer") {
			t.Fatalf("publish to a hung remote: %v, want a no-answer error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("publish did not return")
	}
	if c.Drafts()[0].Published != nil {
		t.Error("a failed publish recorded a repo")
	}
}

// A seal made while a publish is pushing is not lost: the record is written
// from a fresh read of the draft.
func TestSealDuringAPushIsKept(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	url := bareRepo(t)
	marker := filepath.Join(t.TempDir(), "pushing")
	hook := filepath.Join(strings.TrimPrefix(url, "file://"), "hooks", "pre-receive")
	script := "#!/bin/sh\ncat > /dev/null\ntouch " + marker + "\nsleep 2\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		res model.PublishResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := c.PublishDraft(context.Background(), "web", model.PublishSpec{URL: url, Branch: "main", History: "full", Confirm: "web"})
		done <- outcome{res, err}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the push never reached the remote")
		}
		time.Sleep(20 * time.Millisecond)
	}
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	sealDraft(t, c, "web", "second")

	out := <-done
	if out.err != nil {
		t.Fatalf("publish: %v", out.err)
	}
	info := c.Drafts()[0]
	if info.Seals != 2 || info.LastMessage != "second" {
		t.Errorf("the seal made during the push was lost: seals=%d last=%q", info.Seals, info.LastMessage)
	}
	if info.Published == nil || info.Published.Commit != out.res.Commit {
		t.Errorf("published record = %+v, want commit %s", info.Published, out.res.Commit)
	}
}

// Repo URLs: a user name is fine; a password, a token or a query string is not.
func TestCheckPublishURL(t *testing.T) {
	for _, ok := range []string{
		"ssh://git@git.example.net/ops/ledger.git", "ssh://host/ops/x.git", "git@host:ops/x.git",
		"https://example.com/x.git", "file:///srv/x.git", "git+ssh://git@host/x.git",
	} {
		if err := checkPublishURL(ok); err != nil {
			t.Errorf("%s: %v, want accepted", ok, err)
		}
	}
	for _, bad := range []string{
		"https://token@example.com/x.git", "https://user:pw@example.com/x.git", "http://user@example.com/x.git",
		"ssh://user:pw@host/x.git", "user:secret@host:x.git", "https://example.com/x.git?private_token=abc",
		"ssh://host/x.git?a=b", "https://example.com/x.git#frag", "--upload-pack=x",
	} {
		err := checkPublishURL(bad)
		if err == nil {
			t.Errorf("%s: want refusal", bad)
			continue
		}
		for _, secret := range []string{"secret", "pw", "private_token", "abc"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the refusal echoes %q: %v", bad, secret, err)
			}
		}
	}
}

// A branch is a branch git takes: not HEAD, not an option.
func TestPublishRefusesHEADAndOptionBranches(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	for _, b := range []string{"HEAD", "-x"} {
		spec := model.PublishSpec{URL: bareRepo(t), Branch: b, History: "full", Confirm: "web"}
		if _, err := c.PublishDraft(context.Background(), "web", spec); err == nil {
			t.Errorf("branch %q: want refusal", b)
		}
	}
}

// After a restart, a draft that has not reconciled yet still owns its project:
// a config app whose compose name is the draft's name is refused.
func TestRestartKeepsADraftsProjectFromAConfigApp(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")

	api := config.App{Name: "api", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	again, err := New(appCfg(base, api), filepath.Join(base, "repos"))
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	st := again.Reconcile(context.Background(), "api", true)
	if st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "project web owned by web") {
		t.Fatalf("api's pass after restart = %+v, want the project owned by the draft web", st)
	}
}

// A draft cannot be created on a project another app holds: the app keeps it.
func TestCreateDraftRefusesAProjectAnAppClaimed(t *testing.T) {
	c, base := draftController(t)
	api := config.App{Name: "api", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, api), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	c.Reconcile(context.Background(), "api", false)
	if owner, held := c.claimedBy("mock", "web"); !held || owner != "api" {
		t.Fatalf("claim of web = %q, %v, want api", owner, held)
	}
	_, err := c.CreateDraft(context.Background(), model.DraftSpec{Name: "web", Host: "mock"})
	if err == nil || !strings.Contains(err.Error(), "owned by api") {
		t.Fatalf("CreateDraft web: %v, want the project owned by api", err)
	}
	if n := len(c.Drafts()); n != 0 {
		t.Errorf("a refused draft was kept: %d drafts", n)
	}
}

// Discarding an orphan (handed over, its app left the config) stops its
// containers with the volumes kept, and frees the project for another app.
func TestDiscardingAnOrphanStopsItsContainersAndFreesTheProject(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, err := c.Reload(appCfg(base), false); err != nil {
		t.Fatalf("reload without the app: %v", err)
	}
	if !c.orphaned("web") {
		t.Fatal("the draft is not an orphan after its app left the config")
	}
	if liveIDs(t, c, "web") == "" {
		t.Fatal("no containers to stop")
	}

	rec := &downRecorder{Runtime: c.runtimes["mock"].(*mem.Runtime)}
	c.runtimes["mock"] = rec
	err := c.DiscardDraft(ctx, "web", "web")
	c.runtimes["mock"] = rec.Runtime
	if err != nil {
		t.Fatalf("discard: %v", err)
	}
	if got := liveIDs(t, c, "web"); got != "" {
		t.Errorf("containers still run after the discard: %s", got)
	}
	if !slices.Equal(rec.projects, []string{"web"}) {
		t.Errorf("compose down of %q, want one of web", rec.projects)
	}
	if owner, held := c.claimedBy("mock", "web"); held {
		t.Errorf("the project is still claimed by %s", owner)
	}

	api := config.App{Name: "api", Host: "mock", Repo: composeRepo(t, namedCompose("web")), Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, api), false); err != nil {
		t.Fatalf("reload with api: %v", err)
	}
	if st := c.Reconcile(ctx, "api", true); st == nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("api's pass after the discard = %+v, want synced", st)
	}
}

// gateSource holds each load until release is closed, and says when one starts.
type gateSource struct {
	orc.Source
	started chan struct{}
	release chan struct{}
}

func (g gateSource) Load(ctx context.Context, app model.App) (*model.ComposeProject, string, error) {
	select {
	case g.started <- struct{}{}:
	default:
	}
	<-g.release
	return g.Source.Load(ctx, app)
}

// A load that finishes after its app left the config claims nothing, so the
// project is free for the app that replaced it.
func TestLoadFinishingAfterItsAppLeftClaimsNothing(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	shop := composeRepo(t, namedCompose("shop"))
	a := config.App{Name: "a", Host: "mock", Repo: shop, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, a), false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	fs := c.source.(*fetchLogSource)
	gate := gateSource{Source: fs.Source, started: make(chan struct{}, 1), release: make(chan struct{})}
	fs.Source = gate

	done := make(chan *model.AppStatus, 1)
	go func() { done <- c.Reconcile(ctx, "a", false) }()
	select {
	case <-gate.started:
	case <-time.After(20 * time.Second):
		t.Fatal("a's load never started")
	}
	b := config.App{Name: "b", Host: "mock", Repo: shop, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, b), false); err != nil {
		t.Fatalf("reload with b: %v", err)
	}
	close(gate.release)
	<-done

	if owner, held := c.claimedBy("mock", "shop"); held {
		t.Fatalf("project shop claimed by %s after its app left the config", owner)
	}
	if st := c.Reconcile(ctx, "b", true); st == nil || st.Error != "" {
		t.Fatalf("b's pass = %+v, want no error", st)
	}
}
