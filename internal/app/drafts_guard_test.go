package app

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

func TestDraftRollbackNeedsTheDraftName(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	first := sealDraft(t, c, "web", "one")
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	for _, confirm := range []string{"", "wrong"} {
		if err := c.RollbackDraft("web", first.Hash, confirm); err == nil {
			t.Errorf("rollback with confirm %q: want refusal", confirm)
		}
	}
	if f, _ := c.DraftRead("web", "compose.yaml"); f.Content != draftCompose2 {
		t.Errorf("a refused rollback changed the folder: %q", f.Content)
	}
	if err := c.RollbackDraft("web", first.Hash, "web"); err != nil {
		t.Fatalf("rollback with the name: %v", err)
	}
}

// sealCount is the number of seals the draft's store holds.
func sealCount(t *testing.T, c *Controller, name string) int {
	t.Helper()
	seals, err := c.draftStore(name).Seals()
	if err != nil {
		t.Fatal(err)
	}
	return len(seals)
}

func TestDraftSealRefusesFileSwappedAfterPreview(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	writeDraft(t, c, "web", "notes.txt", "one\n")
	sealDraft(t, c, "web", "first")
	writeDraft(t, c, "web", "notes.txt", "two\n")

	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token == "" {
		t.Fatalf("preview: %+v, %v", pv, err)
	}
	// Between the preview and the seal, the file is replaced by a text edit.
	writeDraft(t, c, "web", "notes.txt", "three\n")
	if _, err := c.SealDraft(context.Background(), "web", pv.Token, "swapped"); err == nil {
		t.Fatal("seal after a text swap: want refusal")
	}
	// Or by a symlink to a file outside the draft.
	outside := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pv, _ = c.SealPreview(context.Background(), "web")
	notes := filepath.Join(c.draftFolder("web").Root, "notes.txt")
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, notes); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SealDraft(context.Background(), "web", pv.Token, "symlink"); err == nil {
		t.Fatal("seal after a symlink swap: want refusal")
	}
	if n := sealCount(t, c, "web"); n != 1 {
		t.Fatalf("refused seals landed: %d seals, want 1", n)
	}
}

// A token names the head it was made at: the first seal that uses it lands,
// and the rest are refused, even when they race.
func TestDraftTokenSealsOnce(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token == "" {
		t.Fatalf("preview: %+v, %v", pv, err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.SealDraft(context.Background(), "web", pv.Token, "double"); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d seals with one token, want 1", ok)
	}
	if n := sealCount(t, c, "web"); n != 1 {
		t.Fatalf("store has %d seals, want 1", n)
	}
	if _, err := c.SealDraft(context.Background(), "web", pv.Token, "again"); err == nil {
		t.Fatal("a token from before another seal sealed again")
	}
}

func TestDraftPreviewRefusesOtherProjectName(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", "name: shop\n"+draftCompose1)
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Token != "" || !strings.Contains(pv.Error, "its own project") {
		t.Fatalf("preview with name: shop = %+v, want no token and a project refusal", pv)
	}
	writeDraft(t, c, "web", "compose.yaml", "name: web\n"+draftCompose1)
	if pv, _ := c.SealPreview(context.Background(), "web"); pv.Token == "" {
		t.Fatalf("preview with the draft's own name refused: %+v", pv)
	}
}

func TestDraftPreviewCarriesDiffs(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	sealDraft(t, c, "web", "first")
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Diffs) != 1 || pv.Diffs[0].Kind != "changed" || !strings.Contains(pv.Diffs[0].Text, "+    image: redis:7") {
		t.Fatalf("diffs = %+v, want the changed compose.yaml", pv.Diffs)
	}
	if pv.Changes[0].Kind != "changed" {
		t.Errorf("change kind = %q, want changed", pv.Changes[0].Kind)
	}
}

func TestDraftAutoSyncToggleSurvivesSeal(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	if err := c.SetDraftAutoSync("web", true); err != nil {
		t.Fatal(err)
	}
	if !c.Drafts()[0].AutoSync {
		t.Fatal("autoSync is not on in the draft list")
	}
	if a, _ := c.appFor("web"); !a.AutoSync {
		t.Fatal("the draft's app does not have autoSync on")
	}
	sealDraft(t, c, "web", "first")
	if e, _ := c.drafts.Get("web"); !e.AutoSync || e.Seals != 1 {
		t.Fatalf("registry after seal = %+v, want autoSync kept and one seal", e)
	}
	if err := c.SetDraftAutoSync("web", false); err != nil {
		t.Fatal(err)
	}
	if a, _ := c.appFor("web"); a.AutoSync {
		t.Fatal("autoSync still on after turning it off")
	}
	if err := c.SetDraftAutoSync("nope", true); err == nil {
		t.Fatal("autoSync on an unknown draft: want error")
	}
}

// TestDraftAutoSyncShowsAtOnce: a draft's autoSync toggle shows in Statuses at
// once, before and after a pass has copied the old value into the status.
func TestDraftAutoSyncShowsAtOnce(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	ctx := context.Background()
	c.Reconcile(ctx, "web", false)
	if err := c.SetDraftAutoSync("web", true); err != nil {
		t.Fatal(err)
	}
	if !statusOf(t, c, "web").AutoSync {
		t.Error("draft autoSync on: Statuses still shows off")
	}
	c.Reconcile(ctx, "web", false)
	if err := c.SetDraftAutoSync("web", false); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, c, "web").AutoSync {
		t.Error("draft autoSync off: Statuses still shows on")
	}
}

func TestDraftAutoSyncSurvivesRestart(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	if err := c.SetDraftAutoSync("web", true); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	again, err := New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if a, ok := again.appFor("web"); !ok || !a.AutoSync {
		t.Errorf("after restart the draft's app autoSync = %v, %v; want on", a.AutoSync, ok)
	}
}

func TestReloadWarnsWhenDraftsDirChanges(t *testing.T) {
	base := t.TempDir()
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	var buf bytes.Buffer
	c, err := New(cfg, filepath.Join(base, "repos"), WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatal(err)
	}
	changed := *cfg
	changed.Drafts = config.Drafts{Dir: filepath.Join(base, "elsewhere")}
	if _, err := c.Reload(&changed, false); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(buf.String(), "needs a restart") {
		t.Errorf("reload log %q has no restart warning", buf.String())
	}
	if c.draftDir != filepath.Join(base, "drafts") {
		t.Errorf("draftDir = %q: the running value changed without a restart", c.draftDir)
	}
}
