package tui

import (
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestUpdateKeyChecksNow: U asks the backend for a check and logs it.
func TestUpdateKeyChecksNow(t *testing.T) {
	m := key(t, newTestModel(t), runeKey('U'))
	if n := testBackend(m).UpdateChecks; n != 1 {
		t.Fatalf("CheckUpdates calls = %d, want 1", n)
	}
	if len(m.ops) != 1 || m.ops[0].verb != "updates" || m.ops[0].state != opOK {
		t.Errorf("ops = %+v, want one OK updates operation", m.ops)
	}
}

// TestUpdateKeyFailureRaisesToast: a refused check (block off) is a toast.
func TestUpdateKeyFailureRaisesToast(t *testing.T) {
	m := newTestModel(t)
	testBackend(m).Err = model.ErrUpdatesDisabled
	m = key(t, m, runeKey('U'))
	if len(m.toasts) != 1 || m.toasts[0].ok {
		t.Fatalf("toasts = %+v, want one failure toast", m.toasts)
	}
}

// TestNewerImageText: a newer tag shows as its version and a new major is marked;
// a moved floating tag has no version, so its image and tag show.
func TestNewerImageText(t *testing.T) {
	tag := model.ServiceUpdate{Service: "web", Image: "nginx:1.27.1", Kind: "tag", Current: "1.27.1", Latest: "1.27.3"}
	both, major := tag, tag
	both.Major = "2.0.0"
	major.Latest, major.Major = "", "2.0.1"
	digest := model.ServiceUpdate{Service: "db", Image: "nginx:latest", Kind: "digest", Current: "111111111111", Latest: "222222222222"}
	for _, c := range []struct {
		us            []model.ServiceUpdate
		image, column string
	}{
		{[]model.ServiceUpdate{tag}, "1.27.3", "1.27.3"},
		{[]model.ServiceUpdate{both}, "1.27.3, 2.0.0 (major)", "1.27.3, 2.0.0 (major)"},
		{[]model.ServiceUpdate{major}, "2.0.1 (major)", "2.0.1 (major)"},
		{[]model.ServiceUpdate{digest, tag}, "nginx:latest +1", "latest"},
	} {
		if got := newerImage(c.us); got != c.image {
			t.Errorf("status line: %q, want %q", got, c.image)
		}
		if got := newerVersion(c.us[0]); got != c.column {
			t.Errorf("column: %q, want %q", got, c.column)
		}
	}
	if a, b := imageTag("registry:5000/app"), imageName("registry:5000/app"); a != "latest" || b != "registry:5000/app" {
		t.Errorf("a port and no tag: tag %q, name %q", a, b)
	}
	if got := imageName("registry:5000/app:2.1"); got != "registry:5000/app" {
		t.Errorf("name %q", got)
	}
}

// TestUpdateMarkersRender: the marker reaches the screen. The overview shows
// the sidebar badge; the app's page shows it on the status line and in the
// container's row. The goldens cannot show the glyph (a
// PUA icon reads as nothing in plain text), so this checks it.
func TestUpdateMarkersRender(t *testing.T) {
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	for i := range b.Apps {
		if b.Apps[i].App == "shop" {
			for j := range b.Apps[i].Live {
				b.Apps[i].Live[j].Service = "web"
			}
			b.Apps[i].Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27.1", Kind: "tag",
				Current: "1.27.1", Latest: "1.27.3"}}
		}
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	out := stripANSI(m.View().Content)
	if !strings.Contains(out, m.icons.ImageUpdate) {
		t.Error("overview lacks the sidebar badge")
	}

	m = pressKeys(t, m, "down", "down", "enter")
	out = stripANSI(m.View().Content)
	if !strings.Contains(out, m.icons.ImageUpdate+" newer image 1.27.3") {
		t.Error("the status line lacks the newer image")
	}
	if row := lineWith(out, "running  healthy"); !strings.Contains(row, m.icons.ImageUpdate+" 1.27.3") {
		t.Errorf("the container's row lacks the newer image: %q", row)
	}
}
