package tui

import (
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// clashPage is a preview's page with these clashes.
func clashPage(t *testing.T, w, h int, clashes ...model.DraftClash) Model {
	t.Helper()
	return previewPageModel(t, w, h, func(_ *fake.Backend, p *model.PreviewInfo, _ *model.AppStatus) { p.Clashes = clashes })
}

// clashLinesOf are the lines of CLASHES on the page, without the spaces after them.
func clashLinesOf(m Model) []string {
	var out []string
	for _, ln := range pageLines(m) {
		ln = strings.TrimRight(stripANSI(ln), " ")
		if strings.HasPrefix(ln, "PENDING") {
			break
		}
		if out != nil || strings.HasPrefix(ln, "CLASHES") {
			out = append(out, ln)
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// TestClashColumns: the clashes in the drawing's columns, the blocking one first and one
// that has only its message in its place across them; a narrow page has the messages.
func TestClashColumns(t *testing.T) {
	cl := goldenCreateClashes()
	old := model.DraftClash{Blocking: true, Message: "an older clash ${PW:-hunter2"}
	m := clashPage(t, 310, 87, cl[2], cl[0], old)
	got := clashLinesOf(m)
	want := []string{
		"           what                                         also used by             how to fix it",
		strings.Repeat("─", 164),
		"blocks     port 8080/tcp                                shop                     publish another host port",
		"blocks     an older clash ${PW:***",
		"listed     network proxy                                blog                     nothing to fix: shared on purpose",
	}
	if len(got) != 6 || !slices.Equal(got[1:], want) {
		t.Errorf("wide:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	rl := r("macchiato")
	styled := strings.Join(pageLines(m), "\n")
	for text, st := range map[string]lipgloss.Style{"blocks": lipgloss.NewStyle().Foreground(rl.Danger).Bold(true),
		"port 8080/tcp": lipgloss.NewStyle().Foreground(rl.Text)} {
		if !strings.Contains(styled, st.Render(text)) {
			t.Errorf("%q is not in its colour", text)
		}
	}

	narrow := clashLinesOf(clashPage(t, 80, 24, cl[0]))
	wantAll(t, "narrow", strings.Join(narrow, "\n"), "blocks the sync port 8080/tcp is also published by app shop: publish another host port")
	wantNone(t, "narrow", strings.Join(narrow, "\n"), "how to fix it")

	// From clashTableW cells on.
	for w, columns := range map[int]bool{clashTableW - 1: false, clashTableW: true} {
		sec := m.clashSection(secBlocked, cl[:1], "sync", "", newOvStyles(rl), w)
		if got := strings.Contains(stripANSI(strings.Join(sec.lines, "\n")), "how to fix it"); got != columns {
			t.Errorf("%d cells: columns %v, want %v", w, got, columns)
		}
	}

	// An older daemon's clashes, at every size: the messages under no heads.
	for _, size := range draftSizes {
		text := strings.Join(clashLinesOf(clashPage(t, size[0], size[1], old)), "\n")
		wantAll(t, "older daemon", text, "blocks the sync an older clash ${PW:***")
		wantNone(t, "older daemon", text, "how to fix it", "hunter2")
	}
}

// TestClashColumnsKeepAll: long cells go on in the next lines, none is cut and no row is
// wider than the page; a value or a control character in a field does not show.
func TestClashColumnsKeepAll(t *testing.T) {
	long := model.DraftClash{Blocking: true, Message: "whole",
		Subject: "/srv/" + strings.Repeat("deep/", 30) + "END1", UsedBy: "project " + strings.Repeat("p", 60) + "END2",
		Fix: strings.Repeat("do this ", 30) + "END3"}
	evil := model.DraftClash{Message: "m", Subject: "x\x1b[31m\u202e${PW:-hunter2", UsedBy: "\x1b[31mevil ${PW:-hunter3", Fix: "\x1b[31m${PW:-hunter4"}
	for _, size := range draftSizes[:3] {
		m := clashPage(t, size[0], size[1], long, evil)
		text := strings.Join(clashLinesOf(m), "\n")
		wantAll(t, "long", text, "END1", "END2", "END3", "how to fix it")
		wantNone(t, "long", text, "hunter", "whole")
		if raw := strings.Join(pageLines(m), "\n"); strings.Contains(raw, "\x1b[31m") || strings.Contains(raw, "\u202e") {
			t.Errorf("%v: a control character reached the page", size)
		}
		for _, ln := range pageLines(m) {
			if n := lipgloss.Width(ln); n > m.bodyWidth() {
				t.Errorf("%v: a line of %d cells in %d: %q", size, n, m.bodyWidth(), stripANSI(ln))
			}
		}
	}
}

// TestClashDialogColumns: the clash list has the columns where each clash fits on a row,
// and the messages where one does not.
func TestClashDialogColumns(t *testing.T) {
	cl := goldenCreateClashes()
	m := uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", clashes: []model.DraftClash{cl[2], cl[0]}})
	wantAll(t, "short", boxText(t, m), "what also used by how to fix it", "✗ port 8080/tcp shop publish another host port",
		"· network proxy blog nothing to fix: shared on purpose", "Rename what one marked ✗ names")
	m = uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", clashes: goldenManyClashes()})
	wantAll(t, "long", boxText(t, m), "✗ port 8080/tcp is also published by app shop")
	wantNone(t, "long", boxText(t, m), "how to fix it")
	m = uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", clashes: []model.DraftClash{cl[2]}})
	wantNone(t, "none blocks", boxText(t, m), "Rename")
}

// TestAddedKeys: "+" the keys the container does not have, "~" the changed ones, both on
// the page, on the Diff tab and in the event dialog's cells; without added all are "~".
func TestAddedKeys(t *testing.T) {
	for _, c := range []struct {
		name          string
		ch            model.FieldChange
		cell          string
		added, others string
	}{
		{"both", model.FieldChange{Field: "env", Keys: []string{"A", "B", "C"}, Added: []string{"A", "C"}}, "+ A, C · ~ B", "+ A, C", "~ B"},
		{"new only", model.FieldChange{Field: "labels", Keys: []string{"A"}, Added: []string{"A"}}, "+ A", "+ A", ""},
		{"older daemon", model.FieldChange{Field: "env", Keys: []string{"A", "B"}}, "~ A, B", "", "~ A, B"},
	} {
		if live, git, bare := changeValues(c.ch); live != "" || git != c.cell || bare {
			t.Errorf("%s: %q, %q, %v; want %q", c.name, live, git, bare, c.cell)
		}
		m := goldenModel(t, 120, 32)
		rl := r(m.opts.Theme)
		table := strings.Join(m.changeTable([]model.FieldChange{c.ch}, 100), "\n")
		for keys, st := range map[string]lipgloss.Style{c.added: lipgloss.NewStyle().Foreground(rl.OK), c.others: lipgloss.NewStyle().Foreground(rl.Warn)} {
			if keys != "" && !strings.Contains(table, st.Render(keys)) {
				t.Errorf("%s: the Diff tab lacks %q in its colour:\n%s", c.name, keys, stripANSI(table))
			}
		}
		if n := strings.Count(stripANSI(table), "\n"); n != btoi(c.added != "")+btoi(c.others != "") {
			t.Errorf("%s: %d rows on the Diff tab:\n%s", c.name, n, stripANSI(table))
		}
	}
}

// TestCreateImage: a create's row has the image that the daemon sends, and says "a new
// service" with an older one.
func TestCreateImage(t *testing.T) {
	for image, want := range map[string]string{"redis:7": "create cache service not running redis:7", "": "create cache service not running a new service"} {
		m := pageModel(t, 310, 87, func(st *model.AppStatus) {
			st.Desired = nil
			st.Diff = &model.Diff{Items: []model.DiffItem{{Service: "cache", Type: model.DiffCreate, Reason: "no containers yet", Image: image}}}
		})
		wantAll(t, "image "+image, pageText(m), want)
	}
}

// TestComposeMarkOfACreate: the key line of a service to be created has a mark with no
// field; enter on it opens the Diff tab.
func TestComposeMarkOfACreate(t *testing.T) {
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	v := b.ComposeViews["blog"]
	v.Rendered, v.Marks = "services:\n  cache:\n    image: redis:7\n", []model.ComposeMark{{Line: 2, Service: "cache"}}
	b.ComposeViews["blog"] = v
	m = pressKeys(t, m, "down", "enter", "6", "j")
	if text := frameText(m); !strings.Contains(text, "2 ▌   cache:") || strings.Count(text, "▌") != 2 { // the title has one
		t.Errorf("no mark on the service's line alone:\n%s", text)
	}
	if m = pressKeys(t, m, "enter"); m.tab != tabDiff {
		t.Errorf("enter: tab %v, want the Diff tab", m.tab)
	}
}

// TestDraftSecretEnv: the page names the draft's secret env file, and hides the diff of
// that file when it is in the draft's folder; an older daemon's draft names none.
func TestDraftSecretEnv(t *testing.T) {
	open := func(secret string) string {
		m := draftPageModel(t, 154, 87, func(b *fake.Backend, info *model.DraftInfo, det *model.DraftDetail, _ *model.AppStatus) {
			info.SecretEnv = secret
			det.Pending = []model.DraftChange{{Path: "conf/plain.txt", Kind: "added"}, {Path: "conf/other.txt", Kind: "added"}}
			b.Preview = model.SealPreview{Token: "t", Changes: det.Pending, Diffs: []model.DraftDiff{
				{Path: "conf/plain.txt", Text: "@@ -0,0 +1 @@\n+DATABASE=hunter2"}, {Path: "conf/other.txt", Text: "@@ -0,0 +1 @@\n+other text"}}}
		})
		return pageText(m)
	}
	for _, secret := range []string{"/srv/seagull/drafts/ledger/conf/plain.txt", "/srv/seagull/drafts/x/../ledger/conf/plain.txt", "~/drafts/ledger/conf/plain.txt", "conf/plain.txt"} {
		text := open(secret)
		wantAll(t, secret, text, "secret env "+secret, "+ added conf/plain.txt values hidden · S shows them", "+other text")
		wantNone(t, secret, text, "hunter2")
	}
	wantAll(t, "elsewhere", open("/etc/seagull/conf/plain.txt"), "secret env /etc/seagull/conf/plain.txt", "+DATABASE=hunter2")
	text := open("")
	wantAll(t, "none", text, "+DATABASE=hunter2")
	wantNone(t, "none", text, "secret env")
	m := draftPageModel(t, 154, 87, func(_ *fake.Backend, info *model.DraftInfo, _ *model.DraftDetail, _ *model.AppStatus) {
		info.SecretEnv = "/x\x1b[31m\u202e"
	})
	if raw := strings.Join(pageLines(m), "\n"); strings.Contains(raw, "\x1b[31m") || strings.Contains(raw, "\u202e") {
		t.Error("a control character reached the page")
	}
}
