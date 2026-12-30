package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// gullLines are the rendered (stripped) rows of art, as mascotRows draws them.
func gullLines(m Model, art []string) []string {
	var out []string
	for _, ln := range renderGull(r(m.opts.Theme), art) {
		out = append(out, strings.TrimRight(stripANSI(ln), " "))
	}
	return out
}

// hasArt reports whether every row of art appears, in order, in the screen.
func hasArt(m Model, screen string, art []string) bool {
	want := gullLines(m, art)
	lines := strings.Split(screen, "\n")
	for i := range lines {
		ok := true
		for j, w := range want {
			if strings.TrimSpace(w) == "" {
				continue
			}
			if i+j >= len(lines) || !strings.Contains(lines[i+j], strings.TrimLeft(w, " ")) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestMascotSize(t *testing.T) {
	for _, c := range []struct {
		w, h int
		want string
	}{{120, 40, "big"}, {120, 32, "big"}, {120, 24, "small"}, {79, 40, "none"}} {
		m := goldenModel(t, c.w, c.h)
		screen := stripANSI(m.View().Content)
		// Any mood's art counts: the default state has a pending change (side-eye).
		shows := func(arts ...[]string) bool {
			for _, a := range arts {
				if hasArt(m, screen, a) {
					return true
				}
			}
			return false
		}
		got := "none"
		switch {
		case shows(gullBig, gullBigOpen, gullBigSide, gullBigPuzzled):
			got = "big"
		case shows(gullSmall, gullSmallOpen, gullSmallSide, gullSmallPuzzled):
			got = "small"
		}
		if got != c.want {
			t.Errorf("%dx%d: mascot %s, want %s\n%s", c.w, c.h, got, c.want, screen)
		}
	}
}

// moodSetups put the fake backend in each mood's state at 120x40.
var moodSetups = []struct {
	name  string
	mood  gullMood
	setup func(t *testing.T, m Model) Model
}{
	{"content", moodContent, func(t *testing.T, m Model) Model {
		return setApp(t, m, "blog", func(st *model.AppStatus) {
			st.Sync, st.Health, st.Diff = model.SyncSynced, model.HealthHealthy, nil
		})
	}},
	{"side-eye", moodSideEye, func(t *testing.T, m Model) Model { return m }},
	{"mine", moodMine, func(t *testing.T, m Model) Model {
		return pressKeys(t, m, "down", "enter", "s") // heals blog: MINE! toast
	}},
	{"puzzled", moodPuzzled, func(t *testing.T, m Model) Model {
		return setApp(t, m, "blog", func(st *model.AppStatus) {
			st.Sync, st.Health = model.SyncSynced, model.HealthDegraded
		})
	}},
}

// TestGoldenMoods keeps the sidebar with the big mascot at 120x40, one golden
// per mood. Side-eye and content differ only in colour, so their goldens
// match; TestMoodArtColours checks the colours.
func TestGoldenMoods(t *testing.T) {
	for _, c := range moodSetups {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, goldenModel(t, 120, 40))
			goldenCompare(t, "120x40-mood-"+c.name, 120, stripANSI(m.View().Content)+"\n")
		})
	}
}

// TestMoodArtColours: each mood's big art is on screen with its colours (the
// stripped goldens cannot show a colour-only change).
func TestMoodArtColours(t *testing.T) {
	for _, c := range moodSetups {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, goldenModel(t, 120, 40))
			if got := m.mascotMood(); got != c.mood {
				t.Fatalf("mood %d, want %d", got, c.mood)
			}
			big, _ := gullFrames(c.mood)
			for _, ln := range renderGull(r(m.opts.Theme), big) {
				if !strings.Contains(m.View().Content, ln) {
					t.Fatalf("row of the %s art not on screen: %q", c.name, ln)
				}
			}
		})
	}
}

// setApp sets one app of the fake backend and ticks the model to its state.
func setApp(t *testing.T, m Model, app string, set func(*model.AppStatus)) Model {
	t.Helper()
	b := testBackend(m)
	for i := range b.Apps {
		if b.Apps[i].App == app {
			set(&b.Apps[i])
		}
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// TestMascotNeverDisplacesApps: with no free rows the list draws as before.
func TestMascotNeverDisplacesApps(t *testing.T) {
	m := goldenModel(t, 120, 40)
	if g := m.mascotRows(3, 22); g != nil {
		t.Errorf("3 free rows drew %d mascot rows", len(g))
	}
	if g := m.mascotRows(14, 22); len(g) != 13 {
		t.Errorf("14 free rows: %d rows, want big art + label (13)", len(g))
	}
	if g := m.mascotRows(13, 22); len(g) != 6 {
		t.Errorf("13 free rows: %d rows, want small art + label (6)", len(g))
	}
}

func TestMascotHatIsBorder(t *testing.T) {
	m := goldenModel(t, 120, 40)
	rl := r(m.opts.Theme)
	// Hat pixels fill both halves of the cell: fg and bg are Border (the tricorn).
	hat := lipgloss.NewStyle().Foreground(rl.Border).Background(rl.Border).Render("▀")
	if !strings.Contains(renderGull(rl, gullBig)[0], hat) {
		t.Fatalf("hat cell not Border: %q", renderGull(rl, gullBig)[0])
	}
	// The whole hat row is on screen, so a recoloured hat fails here.
	if !strings.Contains(m.View().Content, renderGull(rl, gullBig)[0]) {
		t.Error("screen lacks the Border hat row")
	}
	// T recolours it: another flavor gives another hat.
	m.opts.Theme = "latte"
	rl2 := r("latte")
	if !strings.Contains(m.View().Content, renderGull(rl2, gullBig)[0]) {
		t.Error("latte hat row not latte Border")
	}
}

func TestOpenGridsSameSize(t *testing.T) {
	for _, p := range [][2][]string{
		{gullBig, gullBigOpen}, {gullSmall, gullSmallOpen},
		{gullBig, gullBigSide}, {gullSmall, gullSmallSide},
		{gullBig, gullBigPuzzled}, {gullSmall, gullSmallPuzzled},
	} {
		if len(p[0]) != len(p[1]) {
			t.Fatalf("rows %d vs %d", len(p[0]), len(p[1]))
		}
		for i := range p[0] {
			if len(p[0][i]) != len(p[1][i]) {
				t.Errorf("row %d: %d vs %d", i, len(p[0][i]), len(p[1][i]))
			}
		}
	}
}

func TestHealToastSaysMine(t *testing.T) {
	m := goldenModel(t, 120, 40)
	m = pressKeys(t, m, "down", "enter", "s") // blog is OutOfSync
	screen := stripANSI(m.View().Content)
	if !strings.Contains(screen, "MINE! blog is back in line") {
		t.Fatalf("no MINE toast:\n%s", screen)
	}
	if !hasArt(m, screen, gullBigOpen) {
		t.Errorf("beak not open while MINE shows:\n%s", screen)
	}
	m.dismissTop()
	if screen := stripANSI(m.View().Content); !hasArt(m, screen, gullBig) {
		t.Errorf("beak still open after the toast:\n%s", screen)
	}

	// A sync of an app already Synced is no heal.
	m = goldenModel(t, 120, 40)
	m = pressKeys(t, m, "down", "down", "enter", "s") // shop
	if screen := stripANSI(m.View().Content); strings.Contains(screen, "MINE!") {
		t.Errorf("MINE on a non-heal:\n%s", screen)
	}
}

func TestFailureToastSquawks(t *testing.T) {
	m := goldenModel(t, 120, 40)
	testBackend(m).Err = errors.New("boom")
	m = pressKeys(t, m, "down", "enter", "s")
	if screen := stripANSI(m.View().Content); !strings.Contains(screen, "SQUAWK! blog · sync") {
		t.Fatalf("no SQUAWK toast:\n%s", screen)
	}
	// The ops log stays plain.
	if slices.ContainsFunc(m.ops, func(o opEntry) bool { return strings.Contains(o.text, "SQUAWK") }) {
		t.Error("joke leaked into the ops log")
	}
}

func TestSeriousMode(t *testing.T) {
	m := goldenModel(t, 120, 40)
	m.opts.Serious = true
	m = pressKeys(t, m, "down", "enter", "s")
	screen := stripANSI(m.View().Content)
	if strings.Contains(screen, "MINE!") || !strings.Contains(screen, "blog · sync") {
		t.Errorf("serious toast not plain:\n%s", screen)
	}
	if !hasArt(m, screen, gullBig) {
		t.Errorf("serious mode: bird gone or beak open:\n%s", screen)
	}

	m = goldenModel(t, 120, 40)
	m.opts.Serious = true
	testBackend(m).Err = errors.New("boom")
	m = pressKeys(t, m, "down", "enter", "s")
	if screen := stripANSI(m.View().Content); strings.Contains(screen, "SQUAWK") {
		t.Errorf("serious failure squawks:\n%s", screen)
	}
}

func TestPaletteTogglesSerious(t *testing.T) {
	m := goldenModel(t, 120, 40)
	for _, it := range m.paletteItems() {
		if it.label == "Turn serious mode on or off" {
			it.run(&m)
			if !m.opts.Serious {
				t.Fatal("toggle left serious off")
			}
			it.run(&m)
			if m.opts.Serious {
				t.Fatal("second toggle left serious on")
			}
			return
		}
	}
	t.Fatal("no serious mode in the palette")
}

// TestMascotMood: puzzled beats MINE!, which beats side-eye; only the apps in
// scope count; serious mode is always content.
func TestMascotMood(t *testing.T) {
	synced := func(st *model.AppStatus) { st.Sync, st.Health, st.Diff = model.SyncSynced, model.HealthHealthy, nil }
	set := func(app string, f func(*model.AppStatus)) func(*testing.T, Model) Model {
		return func(t *testing.T, m Model) Model { return setApp(t, m, app, f) }
	}
	heal := func(t *testing.T, m Model) Model { return pressKeys(t, m, "down", "enter", "s") } // blog
	cases := []struct {
		name  string
		setup func(*testing.T, Model) Model
		want  gullMood
	}{
		{"pending change is side-eye", func(t *testing.T, m Model) Model { return m }, moodSideEye},
		{"all synced is content", set("blog", synced), moodContent},
		{"error is puzzled", set("blog", func(st *model.AppStatus) { st.Sync = model.SyncError }), moodPuzzled},
		{"degraded is puzzled", set("blog", func(st *model.AppStatus) { st.Sync, st.Health = model.SyncSynced, model.HealthDegraded }), moodPuzzled},
		{"MINE beats side-eye", func(t *testing.T, m Model) Model {
			return heal(t, set("shop", func(st *model.AppStatus) { st.Sync = model.SyncOutOfSync })(t, m))
		}, moodMine},
		{"puzzled beats MINE", func(t *testing.T, m Model) Model {
			return set("shop", func(st *model.AppStatus) { st.Health = model.HealthDegraded })(t, heal(t, m))
		}, moodPuzzled},
		{"host screen ignores other hosts", func(t *testing.T, m Model) Model {
			m = set("blog", synced)(t, m)
			m = set("gitea", func(st *model.AppStatus) { st.Sync = model.SyncError })(t, m)
			m.screen = "demo"
			return m
		}, moodContent},
		{"overview counts every host", func(t *testing.T, m Model) Model {
			m = set("blog", synced)(t, m)
			return set("gitea", func(st *model.AppStatus) { st.Sync = model.SyncError })(t, m)
		}, moodPuzzled},
		{"serious is content", func(t *testing.T, m Model) Model {
			m.opts.Serious = true
			return set("blog", func(st *model.AppStatus) { st.Sync = model.SyncError })(t, m)
		}, moodContent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, goldenModel(t, 120, 40))
			if got := m.mascotMood(); got != c.want {
				t.Errorf("mood %d, want %d", got, c.want)
			}
		})
	}
}

func TestWizardGull(t *testing.T) {
	rows := WizardGull("macchiato")
	if len(rows) != (len(gullWizard)+1)/2 {
		t.Fatalf("rows %d", len(rows))
	}
	for i, row := range rows {
		if w := lipgloss.Width(row); w != len(gullWizard[0]) {
			t.Errorf("row %d width %d", i, w)
		}
	}
	for _, ln := range gullWizard {
		if len(ln) != len(gullWizard[0]) || strings.ContainsAny(ln, "ACFGHIJLNPQSTUVXZ") {
			t.Errorf("bad grid row %q", ln)
		}
	}
}
