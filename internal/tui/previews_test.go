package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// previewModel is the golden model with the preview of blog under it, and
// the cursor on the preview row (host, blog, preview).
func previewModel(t *testing.T) Model {
	t.Helper()
	m := goldenModel(t, 120, 32)
	goldenPreviewFixture(testBackend(m))
	m = mustUpdate(t, m, tickMsg(goldenNow))
	return pressKeys(t, m, "down", "down")
}

// TestPreviewRowUnderApp: the preview is listed once, under its app, and is
// the selection of its own row; the app row is not a preview.
func TestPreviewRowUnderApp(t *testing.T) {
	m := previewModel(t)
	if got := m.selectedPreview(); got != "blog-feature-x" {
		t.Fatalf("selected preview = %q, want blog-feature-x", got)
	}
	n := 0
	for _, r := range m.sidebarRows() {
		if r.app == "blog-feature-x" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("preview listed %d times, want once", n)
	}
	if m.isPreview("blog") {
		t.Fatal("the app row is a preview")
	}
}

// TestPreviewOrphanRowListed: a preview whose app is no longer in the config
// is still listed, under its host.
func TestPreviewOrphanRowListed(t *testing.T) {
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	b.Previews = []model.PreviewInfo{{Name: "gone-feature", App: "gone", Branch: "feature", Host: "demo", Project: "gone-feature"}}
	b.Apps = append(b.Apps, model.AppStatus{App: "gone-feature", Host: "demo", Sync: model.SyncError, Error: "source app gone is no longer in the config"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	found := false
	for _, r := range m.sidebarRows() {
		if r.kind == rowPreview && r.app == "gone-feature" {
			found = true
		}
	}
	if !found {
		t.Fatal("orphan preview is not listed")
	}
}

// TestPreviewKeysOpenTheirModals: E and D act on the selected preview only;
// W is refused on a preview; D needs the typed name, then discards it.
func TestPreviewKeysOpenTheirModals(t *testing.T) {
	m := previewModel(t)
	if m2 := pressKeys(t, m, "W"); m2.draftUI != nil {
		t.Fatalf("W on a preview opened %v, want nothing", m2.draftUI.kind)
	}
	m = pressKeys(t, m, "E")
	if m.draftUI == nil || m.draftUI.kind != dkPreviewExpiry || m.draftUI.draft != "blog-feature-x" {
		t.Fatalf("E on a preview: draftUI = %+v", m.draftUI)
	}
	m = pressKeys(t, m, "esc", "D")
	if m.draftUI == nil || m.draftUI.kind != dkPreviewDiscard {
		t.Fatalf("D on a preview: draftUI = %+v", m.draftUI)
	}
	m = pressKeys(t, m, "enter")
	if m.draftUI == nil || m.draftUI.err == "" {
		t.Fatal("discard with no typed name: want the refusal in the box")
	}
	for _, r := range "blog-feature-x" {
		m = pressKeys(t, m, string(r))
	}
	m = pressKeys(t, m, "enter")
	if m.draftUI != nil {
		t.Fatalf("typed name: the modal stayed open: %+v", m.draftUI)
	}
	if got := testBackend(m).PreviewCalls; len(got) != 1 || got[0] != "discard blog-feature-x" {
		t.Fatalf("preview calls = %v, want one discard", got)
	}
}

// TestPreviewCreateNeedsBranch: the create form refuses an empty branch and
// stays open; a branch makes the preview through the backend.
func TestPreviewCreateNeedsBranch(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = pressKeys(t, m, "down", "W", "enter")
	if m.draftUI == nil || m.draftUI.kind != dkPreviewNew || !strings.Contains(m.draftUI.err, "branch") {
		t.Fatalf("empty branch: draftUI = %+v", m.draftUI)
	}
	m = pressKeys(t, m, "f", "e", "a", "t", "enter")
	if m.draftUI != nil {
		t.Fatalf("created: the form stayed open: %+v", m.draftUI)
	}
	if got := testBackend(m).PreviewCalls; len(got) != 1 || got[0] != "create blog-feat" {
		t.Fatalf("preview calls = %v", got)
	}
}

// TestPreviewSlug: branch names become the default name's slug.
func TestPreviewSlug(t *testing.T) {
	for in, want := range map[string]string{"feature/x": "feature-x", "Fix  Bug!": "fix-bug", "main": "main", "-x-": "x"} {
		if got := previewSlug(in); got != want {
			t.Errorf("previewSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPreviewSyncRefusalOpensClashes: a sync of a preview that a blocking
// clash refuses opens the clash list, from the fresh snapshot.
func TestPreviewSyncRefusalOpensClashes(t *testing.T) {
	m := previewModel(t)
	m = pressKeys(t, m, "s")
	if m.draftUI == nil || m.draftUI.kind != dkClashes || m.draftUI.draft != "blog-feature-x" {
		t.Fatalf("refused sync: draftUI = %+v", m.draftUI)
	}
	if m.draftUI.stops != "sync" || len(m.draftUI.clashes) != 1 {
		t.Fatalf("clash list = stops %q, %d clashes; want sync, 1", m.draftUI.stops, len(m.draftUI.clashes))
	}
}

// TestPreviewRowExpiry: the row shows an expiry only when there is one, for the branch
// needs the room.
func TestPreviewRowExpiry(t *testing.T) {
	m := previewModel(t)
	row := func(at time.Time) string {
		m.snap.Previews[0].ExpiresAt = at
		return stripANSI(hitSegment(t, m, "app:blog-feature-x"))
	}
	if got := row(time.Time{}); !strings.Contains(got, "feature/x") || strings.Contains(got, "no expiry") {
		t.Errorf("no expiry: %q", got)
	}
	if got := row(goldenNow.Add(50 * time.Hour)); !strings.Contains(got, "2d left") {
		t.Errorf("expiry: %q", got)
	}
}

// failingDiscard is a backend whose discard of a preview fails.
type failingDiscard struct{ *fake.Backend }

func (failingDiscard) DiscardPreview(context.Context, string, string) error {
	return errors.New("docker does not answer")
}

// TestPreviewOtherFailureOpensNoClashes: on a preview whose last sync a clash refused,
// another action that fails says its own error, and no clash list opens.
func TestPreviewOtherFailureOpensNoClashes(t *testing.T) {
	m := pressKeys(t, previewModel(t), "s", "esc")
	if !refusedPreview(m.snap, "blog-feature-x") {
		t.Fatal("the preview does not have the refusal of its sync")
	}
	m.backend = failingDiscard{testBackend(m)}
	m = pressKeys(t, m, "D", "blog-feature-x", "enter")
	if m.draftUI != nil || m.pendingUI != nil {
		t.Errorf("the failed discard opened %+v", m.draftUI)
	}
	if detail, ok := lastToast(t, m); ok || !strings.Contains(detail, "docker does not answer") {
		t.Errorf("toast = %q ok=%v, want the discard's error", detail, ok)
	}
}
