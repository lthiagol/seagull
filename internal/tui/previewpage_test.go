package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

const previewName = "blog-feature-x"

// previewPageModel is the golden model with the preview of blog as edit leaves it, beside
// the draft ledger and another preview, its page open and focused.
func previewPageModel(t *testing.T, w, h int, edit func(b *fake.Backend, p *model.PreviewInfo, st *model.AppStatus)) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	goldenDraftFixture(b, false)
	goldenPreviewFixture(b)
	b.Previews = append(b.Previews, model.PreviewInfo{Name: "blog-next", App: "blog", Branch: "next", Host: "demo", Project: "blog-next"})
	b.Apps = append(b.Apps, model.AppStatus{App: "blog-next", Host: "demo", Sync: model.SyncUnknown})
	if edit != nil {
		edit(b, &b.Previews[0], &b.Apps[len(b.Apps)-2])
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openApp(previewName, tabDetail)
	m = mustUpdate(t, onMain(m), spinMsg{})
	if !m.pageShown() || m.currentApp().App != previewName {
		t.Fatalf("%dx%d: the page of the preview is not on show", w, h)
	}
	return m
}

// TestPreviewPageStates: what the page says in each state of a preview, at every size.
func TestPreviewPageStates(t *testing.T) {
	type edit = func(*fake.Backend, *model.PreviewInfo, *model.AppStatus)
	run := []model.Container{{Name: "blog-feature-x-web-1", Service: "web", State: "running", Health: "healthy"}}
	noClash := func(p *model.PreviewInfo) { p.Clashes = nil }
	at := func(d time.Duration) string { return goldenNow.Add(d).Local().Format("Jan 02 15:04") }
	for _, c := range []struct {
		name      string
		edit      edit
		first     string // the page starts with it
		want, not []string
	}{
		{"blocked", func(_ *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) {
			st.Diff, st.Revision = richDiff(), "e07b2f9aaaa"
		}, "1 clash blocks the sync not deployed yet goes away in 23h", []string{"preview of blog @ feature/x", "commit e07b2f9", "runs as blog-feature-x",
			"expires " + at(23*time.Hour) + ", 23h left E changes it", "auto-sync off", "app secret not used",
			"CLASHES 1 found when it was made or last sync", "port 8080/tcp", "publish another host port", "PENDING CHANGES 3", "CONTAINERS 0"},
			[]string{"wait for you", "s applies", "missing", "e07b2f9a", "good sync", "ERROR"}},
		{"blocking first", func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) {
			p.Clashes = []model.DraftClash{{Message: "network proxy"}, {Blocking: true, Message: "port one"}, {Blocking: true, Message: "port two"}}
		}, "2 clashes block the sync", []string{"CLASHES 3 found when it was made", "blocks the sync port one blocks the sync port two listed network proxy"}, nil},
		{"only listed", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			p.Clashes, st.Diff = []model.DraftClash{{Message: "network proxy"}}, richDiff()
		}, "3 changes wait for you not deployed yet goes away in 23h", []string{"listed network proxy", "auto-sync off s applies the changes"}, []string{"the sync"}},
		{"no clash", func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) { noClash(p) },
			"out of sync not deployed yet goes away in 23h", nil, []string{"CLASHES"}},
		{"deployed", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			p.Synced, p.ExpiresAt, p.AppSecret = "e07b2f9aaaa", time.Time{}, true
			st.Sync, st.Health, st.Live, st.Revision = model.SyncSynced, model.HealthHealthy, run, "e07b2f9aaaa"
		}, "synced", []string{"healthy", "1/1 running", "no expiry", "expires no expiry E changes it", "commit e07b2f9 from the last good sync",
			"app secret read from app blog not copied", "CONTAINERS 1"}, []string{"deployed yet", "finished yet", "goes away", "not used"}},
		{"a new commit", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			p.Synced, st.Revision, st.Live = "0a1b2c3dddd", "e07b2f9aaaa", run
		}, "out of sync", []string{"commit e07b2f9 the last good sync was 0a1b2c3"}, []string{"deployed yet"}},
		{"refused", func(_ *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) {
			st.Sync, st.Revision, st.Error = model.SyncError, "", "sync refused: 1 clash(es) block the sync: port 8080/tcp"
		}, "1 clash blocks the sync", []string{"sync failed at 18:41 no sync has finished yet", "ERROR ┃ sync refused: 1 clash(es) block the sync", "s syncs again",
			"commit not known: the last sync failed", "CONTAINERS not known"}, []string{"deployed yet", "full output"}},
		{"failed", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			st.Sync, st.Error = model.SyncError, "compose up: bad value ${PW:-hunter2"
		}, "sync failed at 18:41 no sync has finished yet", []string{"compose up: bad value ${PW:*** ┃ s syncs again"}, []string{"deployed yet", "hunter2", "full output"}},
		{"failed after a good sync", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			p.Synced, st.Revision, st.Live = "0a1b2c3dddd", "0a1b2c3dddd", run
			st.Sync, st.Error = model.SyncError, "exit status 1"
		}, "sync failed at 18:41", []string{"commit 0a1b2c3 from the last good sync", "1/1 running"}, []string{"finished yet", "deployed yet"}},
		{"failed, with the commit of another pass", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			p.Synced, st.Revision, st.Sync, st.Error = "0a1b2c3dddd", "e07b2f9aaaa", model.SyncError, "exit status 1"
		}, "sync failed at 18:41", []string{"commit 0a1b2c3 from the last good sync"}, []string{"e07b2f9"}},
		{"deployed, with no commit", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			p.Synced, st.Revision = "0a1b2c3dddd", ""
		}, "out of sync", []string{"commit 0a1b2c3 from the last good sync"}, []string{"the last good sync was"}},
		{"containers of a sync that did not finish", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			st.Live = run
		}, "out of sync", []string{"1/1 running", "no sync has finished yet"}, []string{"deployed yet"}},
		{"not checked", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			noClash(p)
			st.Sync, st.Revision, st.LastSync = model.SyncUnknown, "", time.Time{}
		}, "not checked yet", []string{"commit not known: not checked yet", "CONTAINERS not known"}, nil},
		{"paused", func(_ *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) { st.Paused = true },
			"1 clash blocks the sync", []string{"paused · P resumes not deployed yet"}, []string{"checks again"}},
		{"host down", func(b *fake.Backend, _ *model.PreviewInfo, _ *model.AppStatus) { b.Hosts[0].Unreachable = true },
			"1 clash blocks the sync last known state · demo unreachable not deployed yet", nil, []string{"checks again"}},
		{"host down while it works", func(b *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) {
			b.Hosts[0].Unreachable, st.InFlight = true, true
		}, "1 clash blocks the sync last known state · demo unreachable not deployed yet", nil, []string{"are off until"}},
		{"working", func(_ *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) { st.InFlight = true },
			"1 clash blocks the sync", []string{"working", "s, r and a are off until it ends"}, []string{"deployed yet"}},
		{"last hour", func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) {
			p.ExpiresAt = goldenNow.Add(40 * time.Minute)
		},
			"1 clash", []string{"goes away in 40m", at(40*time.Minute) + ", 40m left"}, nil},
		{"expired", func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) {
			p.ExpiresAt = goldenNow.Add(-time.Minute)
		},
			"1 clash blocks the sync not deployed yet expired", []string{at(-time.Minute) + ", expired"}, []string{"goes away"}},
		{"source gone", func(b *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) {
			b.Apps = slices.DeleteFunc(b.Apps, func(a model.AppStatus) bool { return a.App == "blog" })
			p.SourceGone = true
		}, "1 clash", []string{"preview of blog @ feature/x app blog left the config"}, nil},
		{"on another host than its app", func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			p.Host, st.Host = "seashore", "seashore"
		}, "1 clash", nil, []string{"seashore"}},
	} {
		for _, size := range draftSizes {
			what := fmt.Sprintf("%s at %v", c.name, size)
			m := previewPageModel(t, size[0], size[1], c.edit)
			text := pageText(m)
			first := words(strings.NewReplacer(m.icons.Err, "", m.statusIcon(m.currentApp().Sync, model.HealthHealthy), "", m.icons.Sync, "").Replace(text))
			if !strings.HasPrefix(first, c.first) {
				t.Errorf("%s: starts with %.90q, want %q", what, first, c.first)
			}
			wantAll(t, what, text, c.want...)
			wantNone(t, what, text, append(c.not, "PREVIEW OF")...)
			checkFrame(t, what, m)
			host := m.currentApp().Host
			if got := frameText(m); !strings.Contains(got, "─ "+host+" / blog / feature/x  preview ") {
				t.Errorf("%s: the title is not the preview's:\n%s", what, got)
			}
			p := m.currentPage()
			if ids := m.pageRowIDs(m.currentApp(), m.bodyWidth()); !slices.Equal(p.ids(), ids) {
				t.Errorf("%s: rows %q, ids %q", what, p.ids(), ids)
			}
			for i := 1; i < len(p.secs); i++ {
				if p.secs[i].sec <= p.secs[i-1].sec {
					t.Errorf("%s: section %v after %v", what, p.secs[i].sec, p.secs[i-1].sec)
				}
			}
			if i, j := strings.Index(text, "CLASHES"), strings.Index(text, "ERROR"); i >= 0 && (j >= 0 && j < i || strings.Index(text, "PENDING") < i) {
				t.Errorf("%s: CLASHES is not the first section:\n%s", what, text)
			}
		}
	}
}

// TestPreviewExpiryColour: the time left is a warning from under one hour on.
func TestPreviewExpiryColour(t *testing.T) {
	sty := newOvStyles(r("macchiato"))
	for left, want := range map[time.Duration]string{
		time.Hour:        sty.soft.Render("goes away in 1h"),
		59 * time.Minute: sty.warn.Render("goes away in 59m"),
		-time.Second:     sty.warn.Render("expired"),
	} {
		m := previewPageModel(t, 154, 87, func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) { p.ExpiresAt = goldenNow.Add(left) })
		m.opts.Theme = "macchiato"
		if got := pageLines(m)[0]; !strings.Contains(got, want) {
			t.Errorf("%v: %q, want %q in it", left, got, want)
		}
	}
}

// TestPreviewPageLongNames: a long branch is cut in the title, after the host and the app
// gave their place, and is whole on the page.
func TestPreviewPageLongNames(t *testing.T) {
	long := "feature/" + strings.Repeat("very-long-", 30) + "end"
	for _, size := range draftSizes {
		m := previewPageModel(t, size[0], size[1], func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) { p.Branch = long })
		checkFrame(t, fmt.Sprint(size), m)
		if got := frameText(m); !strings.Contains(got, "─ feature/very-long-") || !strings.Contains(got, "…  preview ─") {
			t.Errorf("%v: the title:\n%s", size, got)
		}
		if got := strings.Join(strings.Fields(pageText(m)), ""); !strings.Contains(got, "blog@"+long) {
			t.Errorf("%v: the branch is not whole on the page:\n%s", size, pageText(m))
		}
	}
	m := previewPageModel(t, 154, 87, nil)
	p, _ := m.previewInfo(previewName)
	none := newOvStyles(r(m.opts.Theme)).bold
	for w, want := range map[int]string{23: "demo / blog / feature/x", 21: "d… / blog / feature/x", 19: "blog / feature/x", 14: "b… / feature/x", 13: "feature/x", 5: "feat…"} {
		if got := ansi.Strip(m.previewTitle(p, none, none, w)); got != want {
			t.Errorf("%d cells: %q, want %q", w, got, want)
		}
	}
}

// TestPreviewPageUntrusted: the names and the clashes of a preview cannot style or reorder
// the screen, and a value that a clash quotes is hidden.
func TestPreviewPageUntrusted(t *testing.T) {
	const evil = "x\x1b[31m\u202e\ny"
	m := previewPageModel(t, 154, 87, func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
		p.Branch, p.Project, p.Synced, st.Revision = evil, evil, "\x1b[31m", "\x1b[31m"
		p.Clashes = []model.DraftClash{{Blocking: true, Message: evil}, {Message: "name ${PW:-hunter2"}}
	})
	raw := strings.Join(pageLines(m), "\n") + m.View().Content
	if strings.Contains(raw, "\x1b[31m") || strings.Contains(raw, "\u202e") {
		t.Error("a control or format character reached the screen")
	}
	wantAll(t, "the page", pageText(m), "name ${PW:***")
	wantNone(t, "the page", pageText(m), "hunter2")
	checkFrame(t, "untrusted", m)
}

// TestPreviewPageKeys: from every panel s, r, a, P, E and D act on the preview of the page
// or on nothing, with its app, another preview and a draft beside it.
func TestPreviewPageKeys(t *testing.T) {
	for _, size := range draftSizes {
		m := previewPageModel(t, size[0], size[1], func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) { p.Clashes = nil })
		for _, f := range []focus{focusSidebar, focusMain, focusActivity, focusLogs, focusEvents} {
			if !m.focusShown(f) {
				continue
			}
			for _, k := range appKeys {
				n := m
				n.focus = f
				n = pressKeys(t, n, k)
				for _, op := range n.ops {
					if op.app != previewName {
						t.Errorf("%v, focus %v, %s: an operation on %q", size, f, k, op.app)
					}
				}
				if n.draftUI != nil && n.draftUI.draft != "" && n.draftUI.draft != previewName || n.actionsOpen && n.actionsFor != previewName {
					t.Errorf("%v, focus %v, %s: a dialog on %+v or %q", size, f, k, n.draftUI, n.actionsFor)
				}
				if f != focusMain && f != focusSidebar {
					continue
				}
				ok := true
				switch k {
				case "s", "r", "P":
					ok = len(n.ops) == 1
				case "a":
					ok = n.actionsOpen
				case "E":
					ok = n.draftUI != nil && n.draftUI.kind == dkPreviewExpiry
				case "D":
					ok = n.draftUI != nil && n.draftUI.kind == dkPreviewDiscard
				}
				if !ok {
					t.Errorf("%v, focus %v: %s did nothing: ops %+v, dialog %+v", size, f, k, n.ops, n.draftUI)
				}
			}
		}
		for _, row := range []sideRow{{kind: rowHost, host: "demo"}, {kind: rowDraftHead, host: "demo"}} {
			head := onSidebar(m)
			head.clickHeader(row)
			head = onSidebar(head)
			for _, k := range []string{"s", "r", "a", "P", "E", "D"} {
				if n := pressKeys(t, head, k); len(n.ops) != 0 || n.draftUI != nil || n.actionsOpen {
					t.Errorf("%v, on %+v, %s: ran %+v, dialog %+v", size, row, k, n.ops, n.draftUI)
				}
			}
		}
	}
}

// TestPreviewPageRefusal: s asks the server also behind a clash, and the page then has the
// refusal under the clash.
func TestPreviewPageRefusal(t *testing.T) {
	for _, size := range draftSizes {
		m := previewPageModel(t, size[0], size[1], nil)
		m = pressKeys(t, m, "s")
		if n := testBackend(m).Syncs; n != 1 {
			t.Fatalf("%v: %d syncs asked, want 1", size, n)
		}
		m = pressKeys(t, m, "esc")
		if m.draftUI != nil || m.currentApp().App != previewName {
			t.Fatalf("%v: after esc: %+v, on %q", size, m.draftUI, m.currentApp().App)
		}
		wantAll(t, fmt.Sprint(size), pageText(m), "1 clash blocks the sync", "CLASHES 1", "ERROR ┃ sync refused: 1 clash(es) block the sync")
	}
}

// TestPreviewPageStaysAtTop: a clash that lands above the first row does not scroll the
// page away from the line that tells of it.
func TestPreviewPageStaysAtTop(t *testing.T) {
	for _, size := range draftSizes {
		var clash []model.DraftClash
		m := previewPageModel(t, size[0], size[1], func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
			clash, p.Clashes = p.Clashes, nil
			st.Live = []model.Container{{Name: "blog-feature-x-web-1", State: "running"}}
		})
		testBackend(m).Previews[0].Clashes = slices.Repeat(clash, 12)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.mainOffset() != 0 || !strings.Contains(frameText(m), "12 clashes block the sync") {
			t.Errorf("%v: at line %d:\n%s", size, m.mainOffset(), frameText(m))
		}
	}
}

// TestPreviewPageLost: a preview that leaves while its page is open takes the page with it,
// and no key then acts on it or on another row.
func TestPreviewPageLost(t *testing.T) {
	for _, size := range draftSizes {
		m := previewPageModel(t, size[0], size[1], nil)
		b := testBackend(m)
		b.Previews = b.Previews[1:]
		b.Apps = slices.DeleteFunc(b.Apps, func(a model.AppStatus) bool { return a.App == previewName })
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.currentApp() != nil || strings.Contains(frameText(m), "blocks the sync") {
			t.Errorf("%v: the preview is still there:\n%s", size, frameText(m))
		}
		if !strings.Contains(m.noAppText(), " is gone: select an app") || !strings.Contains(frameText(m), " is gone:") {
			t.Errorf("%v: the page does not say that the preview is gone:\n%s", size, frameText(m))
		}
		checkFrame(t, fmt.Sprint(size), m)
		noAppKey(t, fmt.Sprint(size), m)
	}
}

// TestPreviewRowOpens: a preview in APPS opens as an app does, by moving onto it from the
// Overview and by enter, also where APPS and the page are not on show together.
func TestPreviewRowOpens(t *testing.T) {
	for _, size := range [][2]int{{60, 24}, {80, 24}, {120, 32}, {154, 87}, {310, 87}} {
		m := goldenModel(t, size[0], size[1])
		goldenPreviewFixture(testBackend(m))
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.dash, m.focus, m.cursor = true, focusSidebar, 0
		m.anchorCursor()
		for i := 0; i < 10 && m.rowApp() != previewName; i++ {
			m.dash = true
			m = pressKeys(t, m, "j")
		}
		if m.rowApp() != previewName || m.dash {
			t.Fatalf("%v: j is on %q, the Overview is on show: %v", size, m.rowApp(), m.dash)
		}
		if does := m.enterDoes(); does != "open" {
			t.Errorf("%v: enter does %q", size, does)
		}
		m = pressKeys(t, m, "enter")
		if m.focus != focusMain || !m.pageShown() || m.currentApp().App != previewName {
			t.Errorf("%v: enter did not open the page of the preview", size)
		}
		if m.setScreen("demo"); m.rowApp() != previewName {
			t.Errorf("%v: the screen of its host selects %q", size, m.rowApp())
		}
	}
}

// TestDraftErrorHidesValues: the ERROR section of a draft quotes no value of its files.
func TestDraftErrorHidesValues(t *testing.T) {
	m := goldenModel(t, 154, 87)
	st := model.AppStatus{App: "ledger", Error: "invalid variable expression ${PW:-hunter2"}
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := m.pageError(&st); strings.Contains(got, "hunter2") || !strings.Contains(got, "${PW:") {
		t.Errorf("shows %q", got)
	}
}

// TestPageErrorHidesValues: neither the page of a draft nor that of a preview, nor what is
// drawn beside it, quotes a value from the error in the snapshot. A config app's shows it whole.
func TestPageErrorHidesValues(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {154, 87}, {100, 30}} {
		m := goldenModel(t, size[0], size[1])
		b := testBackend(m)
		goldenDraftFixture(b, false)
		goldenPreviewFixture(b)
		for i := range b.Apps {
			b.Apps[i].Sync, b.Apps[i].Error = model.SyncError, "invalid variable expression ${PW:-hunter2"
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		for app, shown := range map[string]string{"ledger": "${PW:***", previewName: "${PW:***", "blog": "${PW:-hunter2"} {
			m.openApp(app, tabDetail)
			lines, _ := m.errorLines(m.currentApp(), newOvStyles(r(m.opts.Theme)), 80, false)
			if text := stripANSI(strings.Join(lines, "\n")); !strings.Contains(text, shown) {
				t.Errorf("%v: the error of %s is %q, want %s in it", size, app, text, shown)
			}
			if app != "blog" {
				wantNone(t, fmt.Sprint(size, app), frameText(m), "hunter2")
			}
		}
	}
}

// TestPreviewClashNote: CLASHES says of when it is, and that s checks again only where s
// can; the note is cut before the title.
func TestPreviewClashNote(t *testing.T) {
	const whole = "CLASHES 1  found when it was made or last synced"
	line := func(m Model, w int) string {
		st := m.currentApp()
		p, _ := m.previewInfo(st.App)
		sec := m.clashSection(secBlocked, p.Clashes, "sync", m.previewClashNote(st), newOvStyles(r(m.opts.Theme)), w)
		return strings.TrimRight(ansi.Strip(sec.lines[0]), " ")
	}
	m := previewPageModel(t, 154, 87, nil)
	for w, want := range map[int]string{100: whole + ", s checks again", 64: whole + ", s checks again", 63: whole + ", s checks aga…", 20: "CLASHES 1  found wh…", 11: "CLASHES 1", 9: "CLASHES 1"} {
		if got := line(m, w); got != want {
			t.Errorf("%d cells: %q, want %q", w, got, want)
		}
	}
	for name, edit := range map[string]func(*fake.Backend, *model.PreviewInfo, *model.AppStatus){
		"paused": func(_ *fake.Backend, _ *model.PreviewInfo, st *model.AppStatus) { st.Paused = true },
		"down":   func(b *fake.Backend, _ *model.PreviewInfo, _ *model.AppStatus) { b.Hosts[0].Unreachable = true },
	} {
		if got := line(previewPageModel(t, 154, 87, edit), 100); got != whole {
			t.Errorf("%s: %q, want %q", name, got, whole)
		}
	}
}

// TestPreviewMaskedErrorOpens: an error that the page shows whole but for a value is no row,
// also one that only the value makes long; the dialog of a cut one has no value either.
func TestPreviewMaskedErrorOpens(t *testing.T) {
	for _, size := range draftSizes {
		open := func(text string) Model {
			return previewPageModel(t, size[0], size[1], func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
				p.Clashes, st.Sync, st.Error = nil, model.SyncError, text
			})
		}
		for _, value := range []string{"hunter2", strings.Repeat("hunter2 ", 100)} {
			m := open("bad value ${PW:-" + value + "end")
			what := fmt.Sprintf("%v, %d bytes", size, len(value))
			wantAll(t, what, pageText(m), "ERROR ┃ bad value ${PW:*** ┃ s syncs again")
			if ids := m.pageRowIDs(m.currentApp(), m.bodyWidth()); len(ids) != 0 || len(m.currentPage().ids()) != 0 {
				t.Fatalf("%s: rows %q, ids %q", what, m.currentPage().ids(), ids)
			}
		}
		m := open("bad value ${PW:-hunter2end\n" + strings.Repeat("a line\n", 20) + "the end")
		for range 20 { // it may be below the window
			if m.enterDoes() == "" {
				m = pressKeys(t, m, "j")
			}
		}
		m = pressKeys(t, m, "enter")
		if m.eventModal == nil {
			t.Fatalf("%v: enter did not open the cut error", size)
		}
		all, _ := scrollThrough(t, m, func(m Model) Model { return key(t, m, kPgDown) })
		if !strings.Contains(all, "┃ bad value ${PW:***") || !strings.Contains(all, "┃ the end") || strings.Contains(all, "hunter2") {
			t.Errorf("%v: the dialog has\n%s", size, all)
		}
	}
}

// awayModel is previewPageModel with the preview on seashore; its app is on demo.
func awayModel(t *testing.T, w, h int) Model {
	t.Helper()
	return previewPageModel(t, w, h, func(_ *fake.Backend, p *model.PreviewInfo, st *model.AppStatus) {
		p.Host, st.Host, p.Clashes = "seashore", "seashore", nil
		st.Live = []model.Container{{Name: "feature-web-1", Service: "web", State: "running"}}
	})
}

// TestPreviewOnAnotherHost: what is opened from a preview is of its own host, not of the
// one its app is on, whose rows it is listed in.
func TestPreviewOnAnotherHost(t *testing.T) {
	for _, size := range draftSizes {
		m := awayModel(t, size[0], size[1])
		if row := m.rowAt(m.clampedCursor()); row.host != "demo" {
			t.Fatalf("%v: the row is under %q, want its app's host", size, row.host)
		}
		for name, from := range map[string]Model{"main": m, "APPS": onSidebar(m)} {
			if got := pressKeys(t, from, "4"); !got.hostShown() || got.pageHost != "seashore" {
				t.Errorf("%v, %s: 4 opened the page of %q", size, name, got.pageHost)
			}
			if got := pressKeys(t, from, "I"); got.draftUI == nil || got.draftUI.host != "seashore" {
				t.Errorf("%v, %s: I opened %+v", size, name, got.draftUI)
			}
		}
		m.openContainer("feature-web-1")
		want := "LOGS  seashore / blog-feature-x / feature-web-1"
		switch size[0] { // where they have no room, the host is cut first, then the container
		case 80:
			want = "LOGS  blog-feature-x / feature-we…"
		case 60:
			want = "LOGS  seash… / blog-feature-x / feature-w…"
		}
		if got := frameText(m); !strings.Contains(got, want) || strings.Contains(got, "demo / blog-feature-x") || strings.Contains(got, "  preview ─") {
			t.Errorf("%v: the title of its container is not %q:\n%s", size, want, got)
		}
	}
}

// TestPreviewKeepsItsPageWithoutItsApp: when the app leaves the config, alone or with its
// host, the preview's row goes to its own host's, and its page, selection and place stay.
func TestPreviewKeepsItsPageWithoutItsApp(t *testing.T) {
	for _, size := range draftSizes {
		for _, hostToo := range []bool{false, true} {
			what := fmt.Sprintf("%v, its host too: %v", size, hostToo)
			m := awayModel(t, size[0], size[1])
			m.scrollPage(3)
			off := m.mainOffset()
			b := testBackend(m)
			apps, hosts := slices.Clone(b.Apps), slices.Clone(b.Hosts)
			b.Apps = slices.DeleteFunc(b.Apps, func(a model.AppStatus) bool { return a.App == "blog" || hostToo && a.Host == "demo" })
			if hostToo {
				b.Hosts = b.Hosts[1:]
			}
			check := func(when, host string) {
				t.Helper()
				if row := m.rowAt(m.clampedCursor()); row == nil || *row != (sideRow{kind: rowPreview, host: host, app: previewName}) {
					t.Fatalf("%s, %s: on row %+v", what, when, row)
				}
				if !m.pageShown() || m.currentApp().App != previewName || m.mainOffset() != off {
					t.Errorf("%s, %s: page %v at %d, was at %d", what, when, m.pageShown(), m.mainOffset(), off)
				}
				syncs(t, what+", "+when, m, previewName)
			}
			m = mustUpdate(t, m, tickMsg(goldenNow))
			check("gone", "seashore")
			b.Apps, b.Hosts = apps, hosts
			m = mustUpdate(t, m, tickMsg(goldenNow))
			check("back", "demo")
		}
	}
}

// TestPreviewUnderFoldedHost: opening a preview from elsewhere unfolds the host that its
// row is under.
func TestPreviewUnderFoldedHost(t *testing.T) {
	m := awayModel(t, 154, 87)
	m.selectNone("")
	m.collapsed["demo"], m.collapsed["seashore"] = true, true
	m.openApp(previewName, tabDetail)
	if m.rowApp() != previewName || !m.pageShown() {
		t.Errorf("on %q, message %q", m.rowApp(), m.msg)
	}
}

// TestPreviewPageTwoDaemons: with several daemons the page names the app without its
// daemon, which the host in the title has.
func TestPreviewPageTwoDaemons(t *testing.T) {
	for _, size := range draftSizes {
		m := multiModel(t, size[0], size[1], false)
		b := testBackend(m)
		for _, d := range []string{"lakeside", "seashore"} {
			b.Previews = append(b.Previews, model.PreviewInfo{Name: d + "/blog-x", App: d + "/blog", Branch: "x", Host: d + "/demo", SourceGone: true, AppSecret: true})
			b.Apps = append(b.Apps, model.AppStatus{App: d + "/blog-x", Host: d + "/demo", Sync: model.SyncOutOfSync})
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.openApp("seashore/blog-x", tabDetail)
		what := fmt.Sprint(size)
		wantAll(t, what, pageText(m), "preview of blog @ x app blog left the config", "read from app blog")
		wantNone(t, what, pageText(m), "seashore/", "lakeside")
		if got, want := frameText(onMain(m)), "─ "+m.hostName("seashore/demo")+" / blog / x  preview ─"; !strings.Contains(got, want) {
			t.Errorf("%s: no title %q:\n%s", what, want, got)
		}
		syncs(t, what, onMain(m), "seashore/blog-x")
	}
}
