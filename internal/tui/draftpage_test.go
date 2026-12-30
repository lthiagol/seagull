package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// draftSizes are the terminals the draft's page is tested at.
var draftSizes = [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}}

// draftPageModel is the golden model with the draft ledger as edit leaves it, its page
// open and focused, and what it shows read.
func draftPageModel(t *testing.T, w, h int, edit func(b *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, st *model.AppStatus)) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	goldenDraftFixture(b, false)
	if edit != nil {
		det := b.DraftDetails["ledger"]
		edit(b, &b.Drafts[0], &det, &b.Apps[len(b.Apps)-1])
		b.DraftDetails["ledger"] = det
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openApp("ledger", tabDetail)
	m = onMain(mustUpdate(t, m, spinMsg{}))
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m.draftShown() != "ledger" {
		t.Fatalf("%dx%d: the page of %q is on show", w, h, m.draftShown())
	}
	return m
}

// previewsOf are how many seal previews the backend was asked for.
func previewsOf(b *fake.Backend) (n int) {
	for _, c := range b.DraftCalls {
		if strings.HasPrefix(c, "preview ") {
			n++
		}
	}
	return n
}

func wantAll(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(words(text), words(s)) {
			t.Errorf("%s: no %q in\n%s", what, s, text)
		}
	}
}

func wantNone(t *testing.T, what, text string, not ...string) {
	t.Helper()
	for _, s := range not {
		if strings.Contains(words(text), words(s)) {
			t.Errorf("%s: %q in\n%s", what, s, text)
		}
	}
}

// TestDraftPageStates: what the page says in each state of a draft, at every size.
func TestDraftPageStates(t *testing.T) {
	type edit = func(*fake.Backend, *model.DraftInfo, *model.DraftDetail, *model.AppStatus)
	run := []model.Container{{Name: "ledger-web-1", Service: "web", Image: "nginx:1.27", State: "running", Health: "healthy"}}
	for _, c := range []struct {
		name      string
		edit      edit
		want, not []string
	}{
		{"changed", func(_ *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Live, info.From = run, &model.DraftFrom{App: "shop", Revision: "71c3e0b9aa"}
		}, []string{"2 files changed since the last seal", "healthy", "1/1 running, from the last seal", "folder /srv/seagull/drafts/ledger",
			"copied from demo / shop at 71c3e0b", "published never", `last seal Dec 18 16:41, "first cut"`, "auto-sync off",
			"CHANGED SINCE THE LAST SEAL 2 S seals them, then s deploys", "~ changed compose.yaml", "- image: nginx:1.27", "+ image: nginx:1.28",
			"FILES 2 e edits the selected one", "file state lines", "compose.yaml ~ changed 18", "web/index.html + added 2", "SEALS 1 R goes back to one", "4f1c2a9 first cut"},
			[]string{"synced", "PENDING CHANGES", "CLASHES", "ERROR", "APPS ENTRY", "FILES 3"}},
		{"sealed", func(b *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Pending, b.Preview, info.AutoSync = nil, model.SealPreview{Token: "t", Changes: []model.DraftChange{}}, true
		}, []string{"sealed, nothing changed", "auto-sync on", "CHANGED SINCE THE LAST SEAL 0 none", "compose.yaml sealed 18"},
			[]string{"S seals", "reading"}},
		{"files not counted", func(_ *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Files = append(slices.Clone(det.Files), model.DraftEntry{Path: "logo.png", Size: 9}, model.DraftEntry{Path: "empty", Size: 0})
			det.Lines = map[string]int{"compose.yaml": 18, "empty": 0}
			det.Pending = append(slices.Clone(det.Pending), model.DraftChange{Path: "old.conf", Kind: "removed"})
		}, []string{"file state lines", "compose.yaml ~ changed 18", "logo.png sealed —", "empty sealed 0", "old.conf - removed —"},
			[]string{"312 B"}},
		{"an older daemon", func(_ *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Lines = nil
		}, []string{"file state size", "compose.yaml ~ changed 312 B", "web/index.html + added 96 B"}, []string{"file state lines"}},
		{"never sealed", func(_ *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, st *model.AppStatus) {
			info.Seals, info.LastSeal, info.LastMessage, det.Seals = 0, time.Time{}, "", nil
			det.Pending = det.Pending[:1]
			st.Sync, st.Health = model.SyncUnknown, model.HealthMissing
		}, []string{"not sealed yet", "last seal never", "SEALS 0 none", "S seals it, then s deploys", "web/index.html not sealed"},
			[]string{"not checked yet", "R goes back"}},
		{"sealed, not checked", func(_ *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Sync, st.Health, st.LastSync = model.SyncUnknown, model.HealthMissing, time.Time{}
		}, []string{"not checked yet", "2 files changed since the last seal unknown", "CONTAINERS not known: not checked yet"}, nil},
		{"pending", func(_ *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Sync, st.Diff, info.AutoSync, st.Live = model.SyncOutOfSync, richDiff(), true, run
		}, []string{"PENDING CHANGES 3", "2 files changed", "S seals them, and auto-sync deploys", "1/1 running"}, []string{"the last seal is", "from the last seal"}},
		{"sealed, not deployed", func(_ *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Live, st.Revision = run, "0a1b2c"
		}, []string{"1/1 running, the last seal is not deployed yet"}, []string{"from the last seal"}},
		{"sealed again since the read", func(_ *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Live, info.LastSeal = run, goldenNow
		}, []string{"1/1 running"}, []string{"the last seal is", "from the last seal"}},
		{"failed", func(_ *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
			st.Sync, st.Error, st.Live, st.Revision = model.SyncError, "compose up: exit status 1", run, "0a1b2c"
		}, []string{"sync failed at 18:41", "2 files changed", "ERROR ┃ compose up: exit status 1", "1/1 running"}, []string{"the last seal is", "from the last seal"}},
		{"an error that quotes a value", func(b *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Pending, b.Preview = nil, model.SealPreview{Error: "compose: invalid variable expression ${PW:-hunter2"}
		}, []string{"cannot seal: compose: invalid variable expression ${PW:***"}, []string{"hunter2"}},
		{"handed over, no changes", func(_ *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			info.HandedOver, det.Pending = true, nil
		}, []string{"read-only", "not known: a draft that an app took over is not checked", "compose.yaml unknown"},
			[]string{"nothing changed", "LAST SEAL 0", "yaml sealed", "checking"}},
		{"handed over", func(b *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, st *model.AppStatus) {
			info.HandedOver, st.Live = true, run
			info.Published = &model.DraftPublished{URL: "ssh://git@git.example/l.git", Branch: "main", Commit: "9c2e7a1d4b"}
			det.Snippet = "apps:\n  - name: ledger\n"
			b.Preview.Clashes = goldenCreateClashes()
		}, []string{"read-only", "owner now app ledger · read-only", "published ssh://git@git.example/l.git · main · 9c2e7a1",
			"~ changed compose.yaml + added web/index.html", "APPS ENTRY", "- name: ledger"},
			[]string{"S seals", "e edits", "R goes back", "CLASHES", "reading the diff", "from the last seal", "is not deployed"}},
		{"orphaned", func(_ *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
			info.HandedOver, info.Orphaned = true, true
		}, []string{"owner app ledger left the config · D discards the draft"}, nil},
		{"clashes", func(b *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
			b.Preview.Token, b.Preview.Error = "", "1 clash(es) block the seal: see CLASHES"
			b.Preview.Clashes = []model.DraftClash{{Message: "network proxy"}, {Blocking: true, Message: "port 8080/tcp"}}
		}, []string{"CLASHES 2 blocks the seal port 8080/tcp listed network proxy", "cannot seal: 1 clash(es) block the seal", "+ image: nginx:1.28"}, nil},
		{"unreadable folder", func(b *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Pending, b.Preview = nil, model.SealPreview{Error: ".env: .env files cannot be sealed"}
		}, []string{"cannot be sealed", "cannot seal: .env: .env files cannot be sealed", "compose.yaml unknown"},
			[]string{"nothing changed", "LAST SEAL 0", "yaml sealed"}},
		{"truncated", func(b *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
			b.Preview.Truncated, b.Preview.Diffs = true, b.Preview.Diffs[:1]
		}, []string{"+ image: nginx:1.28", "+ added web/index.html no diff here: the changes are too long"}, nil},
	} {
		for _, size := range draftSizes {
			what := fmt.Sprintf("%s at %v", c.name, size)
			m := draftPageModel(t, size[0], size[1], c.edit)
			text := pageText(m)
			wantAll(t, what, text, c.want...)
			wantNone(t, what, text, c.not...)
			checkFrame(t, what, m)
			if got := frameText(m); !strings.Contains(got, "demo / ledger  draft") {
				t.Errorf("%s: the title is not the draft's:\n%s", what, got)
			}
			// The rows that the cursor knows are the ones drawn, on their lines.
			p, ids := m.currentPage(), m.pageRowIDs(m.currentApp(), m.bodyWidth())
			if !slices.Equal(p.ids(), ids) {
				t.Errorf("%s: rows %q, ids %q", what, p.ids(), ids)
			}
			lines := p.body.lines()
			for _, row := range p.rows {
				if path, ok := strings.CutPrefix(row.id, draftFileRow); ok && !strings.Contains(ansi.Strip(lines[row.line]), path) {
					t.Errorf("%s: %s is not on line %d: %q", what, path, row.line, ansi.Strip(lines[row.line]))
				}
			}
			for i := 1; i < len(p.secs); i++ {
				if p.secs[i].sec <= p.secs[i-1].sec {
					t.Errorf("%s: section %v after %v", what, p.secs[i].sec, p.secs[i-1].sec)
				}
			}
		}
	}
}

// TestDraftPageStartsAtItsTop: the diff that lands above the first row does not scroll a
// page that was just opened.
func TestDraftPageStartsAtItsTop(t *testing.T) {
	for _, size := range draftSizes {
		if m := draftPageModel(t, size[0], size[1], nil); m.mainOffset() != 0 || !strings.Contains(frameText(m), "2 files changed") {
			t.Errorf("%v: opened at line %d", size, m.mainOffset())
		}
	}
}

// TestDraftPageReads: the diff is read when the page comes on show and when the changes,
// the last seal or a write of this TUI call for it; by no tick, and not off show.
func TestDraftPageReads(t *testing.T) {
	for _, size := range draftSizes {
		now := goldenNow
		m := draftPageModel(t, size[0], size[1], nil)
		m.now = func() time.Time { return now }
		b := testBackend(m)
		want := func(what string, n int) {
			t.Helper()
			if got := previewsOf(b); got != n {
				t.Errorf("%v: %s: %d previews, want %d", size, what, got, n)
			}
			b.DraftCalls = nil
		}
		tick := func() {
			now = now.Add(draftStale)
			m = mustUpdate(t, m, tickMsg(now))
		}
		want("the page came on show", 1)
		for range 5 {
			tick()
		}
		if !slices.Contains(b.DraftCalls, "detail ledger") {
			t.Fatalf("%v: the ticks read no detail", size)
		}
		want("ticks", 0)

		det := b.DraftDetails["ledger"]
		det.Pending = det.Pending[:1]
		b.DraftDetails["ledger"] = det
		tick()
		tick()
		want("another list of changes", 1)
		det.Seals = append([]model.DraftSeal{{Hash: "aaaa"}}, det.Seals...)
		b.DraftDetails["ledger"] = det
		tick()
		want("another last seal", 1)

		det.Files = append(slices.Clone(det.Files), model.DraftEntry{Path: ".env", Size: 3})
		b.DraftDetails["ledger"] = det
		tick()
		want("another file, no change listed", 1)
		det.Files = slices.Clone(det.Files)
		det.Files[0].Size++
		b.DraftDetails["ledger"] = det
		tick()
		want("another size", 1)

		for range 19 {
			tick()
		}
		want("57 s on show", 0)
		tick()
		want("60 s on show", 1)
		b.Err = errors.New("daemon busy")
		m.draftWrote("ledger")
		m = mustUpdate(t, m, draftDetailMsg{name: "ledger", det: det})
		want("a read that fails", 1)
		b.Err = nil
		for range 19 {
			tick()
		}
		want("57 s after it", 0)
		tick()
		want("60 s after it", 1)

		// What stopped both reads is over: the diff does not wait its turn.
		m = mustUpdate(t, m, draftDiffMsg{name: "ledger", err: errors.New("x")})
		m = mustUpdate(t, m, draftDetailMsg{name: "ledger", err: errors.New("x")})
		want("both failed", 0)
		tick()
		want("the detail read again", 1)

		for _, verb := range []string{"edit", "rollback", "seal"} {
			id := m.startOp(verb, "ledger")
			m = mustUpdate(t, m, errMsg{app: "ledger", op: id, err: errors.New("x")})
			want(verb+", before the detail is read again", 0)
			tick()
			tick()
			want(verb, 1)
		}
		id := m.startOp("sync", "ledger")
		m = mustUpdate(t, m, errMsg{app: "ledger", op: id, err: errors.New("x")})
		tick()
		want("a sync", 0)

		m = pressKeys(t, m, "?")
		m.draftWrote("ledger")
		tick()
		want("under a dialog", 0)
		m = pressKeys(t, m, "esc")
		tick()
		want("the dialog closed", 1)

		m = pressKeys(t, m, "d")
		m.draftWrote("ledger")
		tick()
		want("under the Docker view", 0)
		m = pressKeys(t, m, "d")
		tick()
		want("back from it", 1)

		m.openApp("blog", tabDetail)
		tick()
		want("an app's page", 0)
		m.openApp("ledger", tabDetail)
		m = mustUpdate(t, onMain(m), spinMsg{})
		tick()
		tick()
		want("the page again", 1)
		if m.narrow() {
			m = onSidebar(m)
			m.draftWrote("ledger")
			tick()
			want("behind APPS", 0)
		}
	}
}

// TestDraftPageSaysOnlyWhatItKnows: with no change listed, the page says "sealed, nothing
// changed" and "cannot be sealed" only for the files that the last good diff was read for.
func TestDraftPageSaysOnlyWhatItKnows(t *testing.T) {
	now := goldenNow
	var sealed model.DraftDetail
	m := draftPageModel(t, 154, 87, func(b *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
		det.Pending, b.Preview = nil, model.SealPreview{Token: "t", Changes: []model.DraftChange{}}
		sealed = *det
	})
	m.now = func() time.Time { return now }
	b := testBackend(m)
	const ok, bad, wait = "sealed, nothing changed", "cannot be sealed", "checking what changed…"
	only := func(what, want string) {
		t.Helper()
		text := pageText(m)
		wantAll(t, what, text, want)
		for _, s := range []string{ok, bad, wait, "changes not known", "yaml sealed", "SEAL 0"} {
			if s != want && !(want == ok && (s == "yaml sealed" || s == "SEAL 0")) {
				wantNone(t, what, text, s)
			}
		}
	}
	only("read", ok)

	// A .env comes from a shell: the server lists no change, as before.
	env := sealed
	env.Files = append(slices.Clone(sealed.Files), model.DraftEntry{Path: ".env", Size: 9})
	unread := model.SealPreview{Error: ".env: .env files cannot be sealed"}
	b.DraftDetails["ledger"], b.Preview = env, unread
	upd, _ := m.Update(draftDetailMsg{name: "ledger", det: env})
	m = upd.(Model)
	only("another file, its read out", wait)
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: unread})
	only("the .env read", bad)
	wantAll(t, "the .env read", pageText(m), "cannot seal: .env")

	// It goes again.
	b.DraftDetails["ledger"], b.Preview = sealed, model.SealPreview{Token: "t", Changes: []model.DraftChange{}}
	upd, _ = m.Update(draftDetailMsg{name: "ledger", det: sealed})
	m = upd.(Model)
	only("the file is gone, its read out", wait)
	wantNone(t, "the file is gone, its read out", pageText(m), "cannot seal")
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: b.Preview})
	only("read again", ok)

	n := m
	m = mustUpdate(t, n, draftDiffMsg{name: "ledger", err: errors.New("no route")})
	only("a failed diff", "changes not known")
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: b.Preview})
	only("a good one", ok)
	m.draftWrote("ledger")
	only("a write of this TUI", wait)
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: model.SealPreview{Token: "t", Changes: []model.DraftChange{{Path: "a", Kind: "added"}}}})
	wantNone(t, "the diff knows of a change that the detail does not", pageText(m), ok, "yaml sealed")
}

// TestDraftDiffOneRead: one read is out at a time, and what was asked for meanwhile runs
// when it lands.
func TestDraftDiffOneRead(t *testing.T) {
	m := draftPageModel(t, 154, 87, nil)
	m.drafts["ledger"].diffDue = true
	upd, cmd := m.Update(spinMsg{})
	m = upd.(Model)
	if cmd == nil || !m.draftDiffBusy {
		t.Fatal("no read out")
	}
	m.drafts["ledger"].diffDue = true
	upd, more := m.Update(spinMsg{})
	if m = upd.(Model); more != nil {
		t.Fatal("a second read while one is out")
	}
	b := testBackend(m)
	b.DraftCalls = nil
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: b.Preview})
	if got := previewsOf(b); got != 1 || m.draftDiffBusy {
		t.Errorf("%d reads after it landed, busy %v", got, m.draftDiffBusy)
	}
}

// TestDraftPageKeepsLastGood: before a read, and when one fails, the page shows what it
// has and says so.
func TestDraftPageKeepsLastGood(t *testing.T) {
	m := draftPageModel(t, 154, 87, nil)
	bad := errors.New("daemon busy")
	good := mustUpdate(t, m, draftDiffMsg{name: "ledger", err: bad})
	wantAll(t, "a failed diff", pageText(good), "diff as of 18:41 · could not be read: daemon busy", "+ image: nginx:1.28")
	good = mustUpdate(t, m, draftDetailMsg{name: "ledger", err: bad})
	wantAll(t, "a failed detail", pageText(good), "as of 18:41 · could not be read: daemon busy", "FILES 2", "+ image: nginx:1.28")

	st := m.drafts["ledger"]
	st.err, st.diffErr, st.diffRead, st.pv = "", "", false, model.SealPreview{}
	text := pageText(m)
	wantAll(t, "no diff yet", text, "reading the diff… ~ changed compose.yaml + added web/index.html")
	wantNone(t, "no diff yet", text, "nginx")
	m = mustUpdate(t, m, draftDiffMsg{name: "ledger", err: bad})
	wantAll(t, "no diff at all", pageText(m), "the diff could not be read: daemon busy ~ changed compose.yaml")

	st.loaded = false
	text = pageText(m)
	wantAll(t, "no detail yet", text, "reading the draft…")
	wantNone(t, "no detail yet", text, "FILES", "SEALS", "nothing changed")
	m = mustUpdate(t, m, draftDetailMsg{name: "ledger", err: bad})
	wantAll(t, "no detail at all", pageText(m), "changes not known", "could not be read: daemon busy")
}

// TestDraftPageHidesSecrets: the page draws no diff of an env file and no secret value of
// another; the seal dialog, on request, shows them.
func TestDraftPageHidesSecrets(t *testing.T) {
	m := draftPageModel(t, 154, 87, func(b *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
		det.Pending = []model.DraftChange{{Path: "app.env", Kind: "changed"}, {Path: "secrets/db.txt", Kind: "added"},
			{Path: "compose.yaml", Kind: "changed"}, {Path: "compose.prod.yml", Kind: "added"}, {Path: "web.conf", Kind: "added"}}
		b.Preview = model.SealPreview{Token: "t", Changes: det.Pending, Diffs: []model.DraftDiff{
			{Path: "app.env", Text: "@@ -1 +1 @@\n-PLAIN=hunter1\n+PLAIN=hunter2"},
			{Path: "secrets/db.txt", Text: "@@ -0,0 +1 @@\n+hunter2"},
			{Path: "compose.prod.yml", Text: "@@ -0,0 +1 @@\n+x-innocent: hunter2"},
			{Path: "web.conf", Text: "@@ -0,0 +1 @@\n+listen = 80\n+token = hunter2"},
			{Path: "compose.yaml", Text: "@@ -1 +1 @@\n     image: app:2\n     environment:\n-      DB_PASSWORD: hunter1\n+      DB_PASSWORD: hunter2"},
		}}
	})
	text := pageText(m)
	wantAll(t, "the page", text, "~ changed app.env values hidden · S shows them", "+ added secrets/db.txt values hidden · S shows them",
		"+x-innocent: ***", "+listen = 80 +token = ***", "image: app:2", "- DB_PASSWORD: ***", "+ DB_PASSWORD: ***")
	wantNone(t, "the page", text, "hunter")
	m.drafts["ledger"].det.Info.Path = "" // the page goes by the snapshot's
	own := m
	own.snap.Drafts = slices.Clone(m.snap.Drafts)
	own.snap.Drafts[len(own.snap.Drafts)-1].Path = "secrets/db.txt"
	wantNone(t, "the draft's compose file has a secret word in its path", pageText(own), "db.txt values hidden", "hunter")
	wantAll(t, "the dialog", frameText(pressKeys(t, m, "S")), "PLAIN=hunter2", "DB_PASSWORD: hunter2")
}

// TestDiffMask: the lines of a diff as the page shows them.
func TestDiffMask(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"env", "+  - API_TOKEN=abc", "+  - API_TOKEN=***"},
		{"yaml", "-  password: abc # old", "-  password: ***"},
		{"json", `+{"secret":"abc"}`, `+{"secret":***`},
		{"empty", "+  password:", "+  password:"},
		{"flag", `+  command: ["x", "--auth-token", "abc"]`, `+  command: ["x", "--auth-token", "***`},
		{"flag with =", "+  command: x --password=abc", "+  command: x --password=***"},
		{"bearer", "+  header: Bearer abc", "+  header: Bearer ***"},
		{"url", "+  dsn: postgres://bob:abc@db/x", "+  dsn: postgres://***@db/x"},
		{"image", "+  image: example/authproxy:1.2", "+  image: example/authproxy:1.2"},
		{"plain", "   ports: [\"8080:80\"]", "   ports: [\"8080:80\"]"},
		{"block", "+  token: |\n+    abc\n+\n+    def\n+  image: x", "+  token: ***\n+    ***\n+\n+    ***\n+  image: x"},
		{"next line", "+  token:\n+    abc", "+  token:\n+    ***"},
		{"mapping", "+secrets:\n+  db:\n+    file: ./x", "+secrets:\n+  db:\n+    file: ***"},
		{"names below", "+auth:\n+  on: abc\n+  list:\n+  - abc\n+x: y", "+auth:\n+  on: ***\n+  list:\n+  ***\n+x: y"},
		{"list at the key's column", "+api_keys:\n+- abc\n+x: y", "+api_keys:\n+***\n+x: y"},
		{"comment before the value", "+  token:\n+    # abc\n+    abc\n+  # note\n+  x: y", "+  token:\n+    ***\n+    ***\n+  # note\n+  x: y"},
		{"value with a colon", "+  token:\n+    \"abc: abc\n+  x: y", "+  token:\n+    ***\n+  x: y"},
		{"CRLF", "+token:\r\n+  abc\r\n+x: y\r", "+token:\r\n+  ***\r\n+x: y\r"},
		{"flow map", "+a: {b: 1, password:\n+abc}\n+x: y", "+a: {b: 1, password:\n+***\n+x: y"},
		{"json", "+\t\"auth\": {\n+\t\t\"a\": \"abc\",\n+\t\t\"abc\"\n+\t},\n+\t\"x\": 1", "+\t\"auth\": {\n+\t\t\"a\": ***\n+\t\t***\n+\t},\n+\t\"x\": 1"},
		{"toml", "+key = \"\"\"\n+abc\n+abc\"\"\"\n+x = 1", "+key = ***\n+***\n+***\n+x = 1"},
		{"ini", "+password =\n+abc\n+x = 1", "+password =\n+***\n+x = 1"},
		{"flag, then its item", "+  - --password\n+  - abc\n+  - x", "+  - --password\n+  ***\n+  - x"},
		{"quoted flag, then its item", "+  \"--password\",\n+  \"abc\",\n+  \"x\"", "+  \"--password\",\n+  ***\n+  \"x\""},
		{"-p", "+run: mysqladmin -pabc ping", "+run: mysqladmin -p*** ping"},
		{"-u", "+run: curl -u bob:abc x\n+run: [curl, \"-u\", \"bob:abc\"]", "+run: curl -u bob:***\n+run: [curl, \"-u\", \"bob:***"},
		{"-a", "+run: redis-cli -a abc ping\n+run: cp -a x y", "+run: redis-cli -a ***\n+run: cp -a x y"},
		{"-u, then its item", "+  - -u\n+  - bob:abc\n+  - x", "+  - -u\n+  ***\n+  - x"},
		{"url with a slash", "+dsn: https://bob:a/bc@db/x", "+dsn: https://***@db/x"},
		{"sides", "-  token: |\n+  tokens: 1\n-    abc\n+  image: x", "-  token: ***\n+  tokens: ***\n-    ***\n+  image: x"},
		{"next hunk", "+  token: |\n@@ -9 +9 @@\n     image: x", "+  token: ***\n@@ -9 +9 @@\n     image: x"},
	} {
		if s := masked(&diffMask{}, c.in); s != c.want {
			t.Errorf("%s: %q, want %q", c.name, s, c.want)
		}
	}
	for p, want := range map[string]bool{".env": true, "a/.env.prod": true, ".ENV": true, "app.env": true, "certs/x.key": true, "x.pem": true, "secrets/db.txt": true, "ssh/id_ed25519": true, "Auth/realm.json": true, "keys.txt": true,
		"compose.yaml": false, "environment.yaml": false, "web/index.html": false} {
		if secretFile(p) != want {
			t.Errorf("secretFile(%q) = %v", p, !want)
		}
	}
}

// TestDraftPageLongDiff: of a long diff only the lines in view are drawn, and the page
// scrolls to its end and past it.
func TestDraftPageLongDiff(t *testing.T) {
	for _, size := range draftSizes {
		m := draftPageModel(t, size[0], size[1], func(b *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
			var text strings.Builder
			for i := range 3000 {
				fmt.Fprintf(&text, "+    image: line-%04d\n", i)
			}
			b.Preview.Diffs[0].Text = text.String()
		})
		p, off, bodyH := m.pageWindow()
		drawn := 0
		for _, ln := range p.body.rows(m.bodyWidth(), off, off+bodyH).lines {
			if strings.Contains(ln, "line-") {
				drawn++
			}
		}
		if drawn == 0 || drawn > bodyH {
			t.Errorf("%v: %d lines of the diff drawn, %d fit", size, drawn, bodyH)
		}
		m.selectPageRow(draftFileRow + "compose.yaml")
		if m = mustUpdate(t, m, spinMsg{}); !strings.Contains(frameText(m), "compose.yaml") || m.pageRowShown() != draftFileRow+"compose.yaml" {
			t.Errorf("%v: the file's row is not on show", size)
		}
		m.scrollPage(-6)
		if got := frameText(mustUpdate(t, m, spinMsg{})); !strings.Contains(got, "ledger</h1>") && !strings.Contains(got, "line-2999") {
			t.Errorf("%v: the end of the diff is not above FILES:\n%s", size, got)
		}
	}
}

// TestDraftPageUntrusted: names and text of a draft cannot style or reorder the screen.
func TestDraftPageUntrusted(t *testing.T) {
	const evil = "x\x1b[31m\u202e\ny"
	m := draftPageModel(t, 154, 87, func(b *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
		info.LastMessage, info.Folder = evil, evil
		info.From = &model.DraftFrom{App: evil, Revision: "\x1b[31m"}
		det.Files = append(det.Files, model.DraftEntry{Path: evil})
		det.Seals[0].Message = evil
		det.Pending = append(det.Pending, model.DraftChange{Path: evil, Kind: evil})
		det.Snippet = evil
		b.Preview.Error, b.Preview.Clashes = evil, []model.DraftClash{{Message: evil}}
		b.Preview.Diffs[0].Text = "+" + evil
	})
	raw := strings.Join(pageLines(m), "\n") + m.View().Content
	if strings.Contains(raw, "\x1b[31m") || strings.Contains(raw, "\u202e") {
		t.Error("a control or format character reached the screen")
	}
	wantAll(t, "the page", pageText(m), `x\x1b[31m‹U+202E›␊y`)
	checkFrame(t, "untrusted", m)
}

// TestDraftPageFileKeys: e edits the file under the cursor and R goes back to the seal
// under it; with the cursor elsewhere, or out of sight, both open their list.
func TestDraftPageFileKeys(t *testing.T) {
	for _, size := range draftSizes {
		m := draftPageModel(t, size[0], size[1], func(_ *fake.Backend, _ *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			det.Pending = append(det.Pending, model.DraftChange{Path: "old.txt", Kind: "removed"})
			det.Seals = append(det.Seals, model.DraftSeal{Hash: "bbbbbbbbbb", Message: "zero"})
		})
		at := func(id string) Model {
			n := m
			n.selectPageRow(id)
			return mustUpdate(t, n, spinMsg{})
		}
		b := testBackend(m)
		b.DraftCalls = nil
		n := pressKeys(t, at(draftFileRow+"web/index.html"), "e")
		if n.draftUI != nil || !slices.Equal(b.DraftCalls, []string{"read ledger web/index.html"}) {
			t.Errorf("%v: e on a file: dialog %+v, calls %q", size, n.draftUI, b.DraftCalls)
		}
		b.DraftCalls = nil
		if n = pressKeys(t, at(draftFileRow+"old.txt"), "e"); n.draftUI != nil || len(b.DraftCalls) != 0 || !strings.Contains(n.msg, "old.txt is removed") {
			t.Errorf("%v: e on a removed file: dialog %+v, calls %q, says %q", size, n.draftUI, b.DraftCalls, n.msg)
		}
		if n = pressKeys(t, at(draftSealRow+"bbbbbbbbbb"), "e"); n.draftUI == nil || n.draftUI.kind != dkEditPick {
			t.Errorf("%v: e on a seal: %+v, want the list", size, n.draftUI)
		}
		if n = pressKeys(t, at(draftFileRow+"web/index.html"), "R"); n.draftUI == nil || n.draftUI.kind != dkRollbackPick {
			t.Errorf("%v: R on a file: %+v, want the list", size, n.draftUI)
		}
		n = pressKeys(t, at(draftSealRow+"bbbbbbbbbb"), "R")
		if n.draftUI == nil || n.draftUI.kind != dkRollbackConfirm || slices.ContainsFunc(b.DraftCalls, func(c string) bool { return strings.HasPrefix(c, "rollback") }) {
			t.Fatalf("%v: R on a seal: %+v, calls %q, want it to ask", size, n.draftUI, b.DraftCalls)
		}
		if pressKeys(t, n, "y"); !slices.Contains(b.DraftCalls, "rollback ledger bbbbbbbbbb") {
			t.Errorf("%v: y: calls %q", size, b.DraftCalls)
		}
		// From APPS no row is under a cursor.
		if n = pressKeys(t, onSidebar(at(draftFileRow+"web/index.html")), "e"); n.draftUI == nil || n.draftUI.kind != dkEditPick {
			t.Errorf("%v: e from APPS: %+v, want the list", size, n.draftUI)
		}
		n = at(draftFileRow + "web/index.html")
		n.pageKept.shown = false // scrolled away
		if n = pressKeys(t, n, "e"); n.draftUI == nil || n.draftUI.kind != dkEditPick {
			t.Errorf("%v: e with the row out of sight: %+v, want the list", size, n.draftUI)
		}
		// enter on such a row does nothing, and the bar does not offer it.
		if n = at(draftFileRow + "web/index.html"); n.enterDoes() != "" || pageState(pressKeys(t, n, "enter")) != pageState(n) {
			t.Errorf("%v: enter on a file: says %q", size, n.enterDoes())
		}
	}
}

// TestDraftPageClickRow: a click on a file selects it, and does not open it.
func TestDraftPageClickRow(t *testing.T) {
	m := draftPageModel(t, 154, 87, nil)
	for range 2 {
		m = mustClickHit(t, m, "hp:"+draftFileRow+"web/index.html")
		if m.pageRowShown() != draftFileRow+"web/index.html" || m.draftUI != nil || m.focus != focusMain {
			t.Fatalf("the cursor is on %q, dialog %+v, focus %v", m.pageRowShown(), m.draftUI, m.focus)
		}
	}
}

// TestDraftPageKeysOnItsOwn: from every panel, the keys of an app act on the draft of the
// page or on nothing; on the DRAFTS header on nothing.
func TestDraftPageKeysOnItsOwn(t *testing.T) {
	for _, size := range draftSizes {
		m := draftPageModel(t, size[0], size[1], nil)
		for _, f := range []focus{focusSidebar, focusMain, focusActivity, focusLogs, focusEvents} {
			if !m.focusShown(f) {
				continue
			}
			for _, k := range appKeys {
				n := m
				n.focus = f
				n = pressKeys(t, n, k)
				for _, op := range n.ops {
					if op.app != "ledger" {
						t.Errorf("%v, focus %v, %s: an operation on %q", size, f, k, op.app)
					}
				}
				if n.draftUI != nil && n.draftUI.draft != "" && n.draftUI.draft != "ledger" || n.actionsOpen && n.actionsFor != "ledger" {
					t.Errorf("%v, focus %v, %s: a dialog on %+v or %q", size, f, k, n.draftUI, n.actionsFor)
				}
			}
			if f != focusEvents {
				n := m
				n.focus = f
				if n = pressKeys(t, n, "s"); len(n.ops) != 1 || n.ops[0].app != "ledger" {
					t.Errorf("%v, focus %v: s ran %+v", size, f, n.ops)
				}
			}
		}
		head := onSidebar(m)
		head.clickHeader(sideRow{kind: rowDraftHead, host: "demo"})
		for _, k := range []string{"s", "r", "a", "P", "e", "S", "R", "B", "A", "D"} {
			if n := pressKeys(t, head, k); len(n.ops) != 0 || n.draftUI != nil || n.actionsOpen {
				t.Errorf("%v, on DRAFTS, %s: ran %+v, dialog %+v", size, k, n.ops, n.draftUI)
			}
		}
	}
}

// TestDraftPageLog: with the cursor on a file, LOGS stays on the draft's container.
func TestDraftPageLog(t *testing.T) {
	m := draftPageModel(t, 310, 87, func(_ *fake.Backend, _ *model.DraftInfo, _ *model.DraftDetail, st *model.AppStatus) {
		st.Live = []model.Container{{Name: "ledger-web-1", State: "running"}, {Name: "ledger-db-1", State: "running"}}
	})
	m.selectPageRow("ctr:ledger-db-1")
	m = mustUpdate(t, m, spinMsg{})
	m = mustUpdate(t, m, logRestMsg{m.logRestSeq})
	m.selectPageRow(draftFileRow + "compose.yaml")
	m = mustUpdate(t, m, spinMsg{})
	if app, name := m.logTarget(); app != "ledger" || name != "ledger-db-1" {
		t.Errorf("the log is of %q of %q", name, app)
	}
}

// TestDraftPageLostDraft: a draft that leaves takes its page and what was read of it, a
// late answer is dropped, and the open dialog does not seal it.
func TestDraftPageLostDraft(t *testing.T) {
	for _, size := range draftSizes {
		m := draftPageModel(t, size[0], size[1], nil)
		open := typeText(t, pressKeys(t, m, "S"), "gone")
		b := testBackend(m)
		b.Drafts, b.Apps = nil, b.Apps[:len(b.Apps)-1]
		b.DraftCalls = nil
		open = mustUpdate(t, open, tickMsg(goldenNow))
		if open = key(t, open, tea.KeyPressMsg{Code: tea.KeyEnter}); open.draftUI == nil || open.draftUI.err != "draft ledger is gone" || len(b.DraftCalls) != 0 {
			t.Errorf("%v: enter: %+v, calls %q", size, open.draftUI, b.DraftCalls)
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m = mustUpdate(t, m, draftDiffMsg{name: "ledger", pv: model.SealPreview{Token: "t"}})
		if m.drafts["ledger"] != nil || m.draftShown() != "" || strings.Contains(frameText(m), "nginx:1.28") {
			t.Errorf("%v: the draft is still there:\n%s", size, frameText(m))
		}
		for _, k := range []string{"e", "S", "R", "B", "A", "D", "s"} {
			if n := pressKeys(t, m, k); n.draftUI != nil || len(n.ops) != 0 {
				t.Errorf("%v: %s opened %+v, ran %+v", size, k, n.draftUI, n.ops)
			}
		}
	}
}

// TestSealDialog: what the dialog says and takes in each state, at every size.
func TestSealDialog(t *testing.T) {
	long := strings.TrimSuffix(strings.Repeat("+line\n", 200), "\n") + "\n+the end"
	for _, size := range draftSizes {
		open := func(edit func(*model.SealPreview, *model.DraftInfo)) Model {
			m := draftPageModel(t, size[0], size[1], func(b *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
				edit(&b.Preview, info)
			})
			return pressKeys(t, m, "S")
		}
		m := open(func(pv *model.SealPreview, info *model.DraftInfo) { pv.Diffs[1].Text, info.AutoSync = long, true })
		wantAll(t, fmt.Sprint(size), boxText(t, m), "Seal ledger on demo", "message", "enter seal", "esc cancel")
		if !m.draftUI.sealOpen() || !strings.Contains(m.sealNext(m.draftInfoOrZero("ledger"), 2), "Auto-sync is on, so it then deploys by itself.") {
			t.Errorf("%v: open %v, %q", size, m.draftUI.sealOpen(), m.sealNext(m.draftInfoOrZero("ledger"), 2))
		}
		// The diff scrolls while the message is typed; the end of a long one shows.
		m = typeText(t, m, "jk c "+strings.Repeat("word ", 40)+"qs")
		for range 60 {
			m = key(t, m, kPgDown)
		}
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
		wantAll(t, fmt.Sprintf("%v at the end", size), boxText(t, m), "+the end")
		m = key(t, m, runeKey('!'))
		wantAll(t, fmt.Sprintf("%v typed", size), boxText(t, m), "word qs!▏")
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		if want := "seal ledger jk c " + strings.Repeat("word ", 40) + "qs!"; !slices.Contains(testBackend(m).DraftCalls, want) {
			t.Errorf("%v: calls %q", size, testBackend(m).DraftCalls)
		}

		// A clash that does not block is listed by a key that is no letter.
		m = open(func(pv *model.SealPreview, _ *model.DraftInfo) { pv.Clashes = goldenCreateClashes()[2:] })
		m = typeText(t, m, "c")
		if m.draftUI.kind != dkSealPreview || m.draftUI.text != "c" {
			t.Fatalf("%v: c: %+v", size, m.draftUI)
		}
		if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}); m.draftUI.kind != dkClashes {
			t.Fatalf("%v: tab: %+v", size, m.draftUI)
		}
		if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}); m.draftUI == nil || m.draftUI.text != "c" || !m.draftUI.sealOpen() {
			t.Errorf("%v: back from the clashes: %+v", size, m.draftUI)
		}

		for _, why := range []string{"6 clash(es) block the seal: see CLASHES", "compose.yaml: no image"} {
			m = open(func(pv *model.SealPreview, _ *model.DraftInfo) { pv.Token, pv.Error = "", why })
			box := boxText(t, m)
			wantAll(t, fmt.Sprintf("%v blocked", size), box, "cannot seal: "+why[:12])
			wantNone(t, fmt.Sprintf("%v blocked", size), box, "message", "enter seal", "Sealing keeps")
			m = key(t, typeText(t, m, "x"), tea.KeyPressMsg{Code: tea.KeyEnter})
			if m.draftUI == nil || m.draftUI.text != "" || strings.HasPrefix(lastDraftCall(t, m), "seal ") {
				t.Errorf("%v: a blocked draft took %+v, last call %q", size, m.draftUI, lastDraftCall(t, m))
			}
		}
	}
}

// TestSealDialogWhileChecking: what is typed before the check ends is kept, enter waits
// for it, and a check that fails takes the field away.
func TestSealDialogWhileChecking(t *testing.T) {
	m := draftModel(t)
	upd, _ := m.Update(runeKey('S'))
	m = typeText(t, upd.(Model), "quick")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err != "the draft is still being checked" {
		t.Fatalf("enter before the check ended: %+v", m.draftUI)
	}
	ok := mustUpdate(t, m, draftPreviewMsg{name: "ledger", pv: testBackend(m).Preview})
	if ok.draftUI.text != "quick" || ok.draftUI.err != "" || !ok.draftUI.sealOpen() {
		t.Errorf("after the check: %+v", ok.draftUI)
	}
	m = draftModel(t)
	upd, _ = m.Update(runeKey('S'))
	m = mustUpdate(t, upd.(Model), draftPreviewMsg{name: "ledger", err: errors.New("no route")})
	box := boxText(t, m)
	wantAll(t, "a failed check", box, "no route", "esc cancel")
	wantNone(t, "a failed check", box, "message", "enter seal", "cannot be sealed now")
}

// TestDiffRowColours: added lines are OK, removed ones Danger, context and headers Dim.
func TestDiffRowColours(t *testing.T) {
	rl := r("macchiato")
	sty := newOvStyles(rl)
	for style, want := range map[byte]string{'+': sty.ok.Render("x"), '-': sty.danger.Render("x"), ' ': sty.dim.Render("x"), '@': sty.dim.Render("x"),
		'a': sty.ok.Bold(true).Render("x"), 'r': sty.danger.Bold(true).Render("x"), 'c': sty.warn.Bold(true).Render("x")} {
		if got := diffRow(rl, previewRow{"x", style}); got != want {
			t.Errorf("%c: %q, want %q", style, got, want)
		}
	}
	// A line of the text itself cannot pass for a file's header.
	if rows := diffRows(model.SealPreview{Changes: []model.DraftChange{{Path: "f"}}, Diffs: []model.DraftDiff{{Path: "f", Text: "added x"}}}, diffLook{w: 40}); rows[1].style != ' ' {
		t.Errorf("a line of text has the style %q", rows[1].style)
	}
}

// TestDraftPageErrorHidesValues: the page says why a draft cannot be sealed without the
// values that the error quotes; S shows the whole text.
func TestDraftPageErrorHidesValues(t *testing.T) {
	for in, want := range map[string]string{
		"compose: invalid variable expression ${DB_PASSWORD:-hunter2": "compose: invalid variable expression ${DB_PASSWORD:***",
		"compose: invalid variable expression ${hunter2 x, line 3":    "compose: invalid variable expression ${***",
		"yaml: line 4: cannot unmarshal !!str `hunter2` into int":     "yaml: line 4: cannot unmarshal !!str `***` into int",
		".env: .env files cannot be sealed":                           ".env: .env files cannot be sealed",
		// What a daemon of this version says quotes nothing, and stays.
		`compose: invalid variable expression: DB_PW has no closing "}" on its line`:               "",
		"compose: invalid variable expression: db.password is not a variable name":                 "",
		`compose: invalid variable expression: want a name, then "}" or an operator such as ":-"`:  "",
		"compose: required variable PW is not set: set it, or ...":                                 "",
		"parse compose: yaml: unmarshal errors:\n  line 2: cannot unmarshal !!str into int":        "",
		"parse compose: yaml: unknown anchor referenced (a value that starts with * needs quotes)": "",
	} {
		if want == "" {
			want = in
		}
		if got := maskError(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
