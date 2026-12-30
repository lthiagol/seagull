package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// shopWithTwoContainers is the golden model with shop running a second
// container, so the CONTAINERS rows have something to select between.
func shopWithTwoContainers(t *testing.T, m Model) Model {
	t.Helper()
	b := testBackend(m)
	for i := range b.Apps {
		if b.Apps[i].App == "shop" {
			b.Apps[i].Live = append(b.Apps[i].Live,
				model.Container{ID: "def456", Name: "shop-db-1", Image: "postgres:16", State: "exited"})
		}
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// onContainerTab is shop's Container tab on shop-web-1, opened with enter.
func onContainerTab(t *testing.T, w, h int) Model {
	t.Helper()
	m := pressKeys(t, goldenModel(t, w, h), "down", "down", "enter", "enter")
	if m.tab != tabContainer || m.ctrName != "shop-web-1" {
		t.Fatalf("tab %v, container %q; want the Container tab on shop-web-1", m.tab, m.ctrName)
	}
	return m
}

// TestContainerRowsSelectAndOpen: j/k move the CONTAINERS selection on the
// Detail tab (not the app list); a click selects a row and a second click on
// it opens the container.
func TestContainerRowsSelectAndOpen(t *testing.T) {
	m := shopWithTwoContainers(t, pressKeys(t, goldenModel(t, 120, 32), "down", "down", "enter"))
	if m.containerCursor() != 0 || m.selectedApp() != "shop" {
		t.Fatalf("cursor %d, app %q; want row 0 on shop", m.containerCursor(), m.selectedApp())
	}

	m = pressKeys(t, m, "j")
	if m.containerCursor() != 1 || m.selectedApp() != "shop" {
		t.Fatalf("after j: cursor %d, app %q; want row 1 on shop", m.containerCursor(), m.selectedApp())
	}
	m = pressKeys(t, m, "k", "k") // the cursor stops at the first row
	if m.containerCursor() != 0 || m.selectedApp() != "shop" {
		t.Fatalf("after k k: cursor %d, app %q; want row 0 on shop", m.containerCursor(), m.selectedApp())
	}

	m = mustClickHit(t, m, "ctr:shop-db-1")
	if m.containerCursor() != 1 || m.tab != tabDetail {
		t.Fatalf("first click: cursor %d, tab %v; want row 1 on Detail", m.containerCursor(), m.tab)
	}
	m = mustClickHit(t, m, "ctr:shop-db-1")
	if m.tab != tabContainer || m.ctrName != "shop-db-1" {
		t.Fatalf("second click: tab %v, container %q; want shop-db-1 open", m.tab, m.ctrName)
	}
}

// TestContainerSelectedRowMarked: the selected CONTAINERS row is drawn on the
// selection's background while main has focus, and not once focus leaves.
func TestContainerSelectedRowMarked(t *testing.T) {
	m := shopWithTwoContainers(t, pressKeys(t, goldenModel(t, 120, 32), "down", "down", "enter"))
	marked := func(m Model) string {
		return hitSegment(t, m, "ctr:shop-db-1")
	}
	picked := paramsOf(lipgloss.NewStyle().Background(r(m.opts.Theme).Panel))
	m = pressKeys(t, m, "j")
	if !strings.Contains(marked(m), picked) {
		t.Errorf("selected row has no marker: %q", marked(m))
	}
	m = pressKeys(t, m, "tab")
	if strings.Contains(marked(m), picked) {
		t.Errorf("row still marked after focus left main: %q", marked(m))
	}
}

// TestContainerOpenBackAndFollow: enter opens the container with its log, esc
// goes back to the Detail tab, and L turns the follow off and on, reading the
// log again when it goes back on.
func TestContainerOpenBackAndFollow(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	if !m.ctrLoaded || len(m.ctrLogs) != 5 || !m.logFollow {
		t.Fatalf("after open: loaded %v, %d lines, follow %v; want loaded, 5 lines, following",
			m.ctrLoaded, len(m.ctrLogs), m.logFollow)
	}

	m = pressKeys(t, m, "L")
	if m.logFollow {
		t.Fatal("L did not turn the follow off")
	}
	m = pressKeys(t, m, "L")
	if !m.logFollow || !m.ctrLoaded {
		t.Fatal("L did not turn the follow back on with a fresh read")
	}

	m = pressKeys(t, m, "esc")
	if m.tab != tabDetail || m.selectedApp() != "shop" {
		t.Fatalf("esc: tab %v, app %q; want detail on shop", m.tab, m.selectedApp())
	}
}

// TestContainerNarrowEscGoesBackFirst: on a narrow screen esc leaves the
// container view before it moves focus to the APPS list.
func TestContainerNarrowEscGoesBackFirst(t *testing.T) {
	m := onContainerTab(t, 70, 24)
	m = pressKeys(t, m, "esc")
	if m.tab != tabDetail || m.focus != focusMain {
		t.Fatalf("esc: tab %v, focus %v; want detail with main still focused", m.tab, m.focus)
	}
}

// TestContainerTickRefreshesOnlyWhileFollowed: each tick re-reads the log
// while it is followed; once the follow is off, the tick leaves it alone.
func TestContainerTickRefreshesOnlyWhileFollowed(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	b := testBackend(m)
	b.LogLines["shop-web-1"] = append(b.LogLines["shop-web-1"], model.LogLine{Stream: "stdout", Text: "GET /health 200"})

	m = mustUpdate(t, m, tickMsg(goldenNow))
	if len(m.ctrLogs) != 6 {
		t.Fatalf("followed tick: %d lines, want 6", len(m.ctrLogs))
	}

	m = pressKeys(t, m, "L")
	b.LogLines["shop-web-1"] = append(b.LogLines["shop-web-1"], model.LogLine{Stream: "stdout", Text: "GET / 200"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if len(m.ctrLogs) != 6 {
		t.Fatalf("unfollowed tick: %d lines, want the 6 it had", len(m.ctrLogs))
	}
}

// TestContainerStaleReplyDropped: a reply from a read that was overtaken does
// not replace the log.
func TestContainerStaleReplyDropped(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	m = pressKeys(t, m, "L", "L") // two more reads: the open's reply is now stale
	stale := ctrLogsMsg{seq: m.ctrSeq - 1, app: "shop", container: "shop-web-1",
		lines: []model.LogLine{{Stream: "stdout", Text: "stale line"}}}
	m = mustUpdate(t, m, stale)
	for _, ln := range m.ctrLogs {
		if ln.Text == "stale line" {
			t.Fatal("a stale reply replaced the log")
		}
	}
}

// logsFailBackend fails every log read.
type logsFailBackend struct{ client.Backend }

func (logsFailBackend) Logs(context.Context, string, string, int) ([]model.LogLine, error) {
	return nil, errors.New("no such container")
}

// TestContainerLogErrorShown: a failed read shows why, in place of the lines.
func TestContainerLogErrorShown(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.backend = logsFailBackend{Backend: m.backend}
	m = pressKeys(t, m, "down", "down", "enter", "enter")
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "logs unavailable: no such container") {
		t.Errorf("log error not shown:\n%s", view)
	}
}

// TestContainerLogTextIsPlain: escape sequences and control characters in a
// log line never reach the screen: the text shows, the codes do not.
func TestContainerLogTextIsPlain(t *testing.T) {
	if got := logText("a\x1b[2Jb\tc\x01d\x1b]0;title\x07e\x1b[31mred\x1b[0m"); got != "ab cdered" {
		t.Errorf("logText = %q, want %q", got, "ab cdered")
	}
	// Format characters: bidi overrides, isolates, marks, zero-width joiners
	// and soft hyphens are dropped, so the text drawn is the text logged.
	if got := logText("a\u202eb\u2066c\u200fd\u200de\u00adf\ufeffg\u200b\u202c\u2069h\rj\bk\u009b"); got != "abcdefghjk" {
		t.Errorf("logText = %q, want %q", got, "abcdefghjk")
	}

	m := onContainerTab(t, 120, 32)
	b := testBackend(m)
	b.LogLines["shop-web-1"] = append(b.LogLines["shop-web-1"],
		model.LogLine{Stream: "stdout", Text: "\x1b[2J\x1b[Hcleared \x1b]0;hijack\x07done"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	raw := m.View().Content
	for _, seq := range []string{"\x1b[2J", "\x1b[H", "\x1b]0;"} {
		if strings.Contains(raw, seq) {
			t.Errorf("log text reached the screen as %q", seq)
		}
	}
	if !strings.Contains(stripANSI(raw), "cleared done") {
		t.Error("the text of the escaped log line is not drawn")
	}
}

// TestContainerFollowPinsNewest: while followed the view shows the newest
// line; scrolling up leaves the follow, and L pins the view to the end again.
func TestContainerFollowPinsNewest(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	b := testBackend(m)
	var many []model.LogLine
	for i := 0; i < 60; i++ {
		many = append(many, model.LogLine{Stream: "stdout", Text: fmt.Sprintf("line %02d", i)})
	}
	b.LogLines["shop-web-1"] = many
	m = mustUpdate(t, m, tickMsg(goldenNow))

	_, bodyH := m.logsRoom()
	n := m.logsBody().len()
	if got := m.logsOffset(n, bodyH); got != n-bodyH {
		t.Fatalf("followed: offset %d, want the end %d", got, n-bodyH)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.logFollow {
		t.Fatal("scrolling up did not leave the follow")
	}
	if got := m.logsOffset(n, bodyH); got != n-bodyH-bodyH/2 {
		t.Fatalf("after pgup: offset %d, want half a page above the end %d", got, n-bodyH)
	}

	m = pressKeys(t, m, "L")
	if got := m.logsOffset(n, bodyH); got != n-bodyH {
		t.Fatalf("L back on: offset %d, want the end %d", got, n-bodyH)
	}
}

// TestContainerSidebarMoveLeavesIt: a container belongs to its app, so moving
// the APPS list to another app returns to that app's Detail tab.
func TestContainerSidebarMoveLeavesIt(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	m.focus = focusSidebar
	m = pressKeys(t, m, "down") // from shop onto the seashore host row
	if m.tab != tabDetail {
		t.Fatalf("after moving the APPS list: tab %v, want detail", m.tab)
	}
}

// TestContainerLeavingStopsReads: once the overview is shown, a tick issues no
// log read and the view is left: the tab goes back to Detail.
func TestContainerLeavingStopsReads(t *testing.T) {
	m := pressKeys(t, onContainerTab(t, 120, 32), "0")
	if m.tab != tabDetail {
		t.Fatalf("overview: tab %v, want detail", m.tab)
	}
	seq := m.ctrSeq
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m.ctrSeq != seq {
		t.Fatalf("tick on the overview issued a log read (seq %d → %d)", seq, m.ctrSeq)
	}
}

// TestContainerLeavingDropsReply: a reply for the container once it is no
// longer shown does not replace the log.
func TestContainerLeavingDropsReply(t *testing.T) {
	m := pressKeys(t, onContainerTab(t, 120, 32), "0")
	if m.tab == tabContainer {
		t.Fatal("0 did not leave the container view")
	}
	late := ctrLogsMsg{seq: m.ctrSeq, app: "shop", container: "shop-web-1",
		lines: []model.LogLine{{Stream: "stdout", Text: "late line"}}}
	m = mustUpdate(t, m, late)
	for _, ln := range m.ctrLogs {
		if ln.Text == "late line" {
			t.Fatal("a reply for a container no longer shown replaced the log")
		}
	}
}

// TestContainerLogReadsOneInFlight: repeated L presses while a read is in
// flight issue no more reads; the reply starts one, since the view follows.
func TestContainerLogReadsOneInFlight(t *testing.T) {
	m := onContainerTab(t, 120, 32)
	seq := m.ctrSeq
	var reads []tea.Cmd
	for i := 0; i < 4; i++ {
		upd, cmd := m.Update(runeKey('L'))
		m = upd.(Model)
		if cmd != nil {
			reads = append(reads, cmd)
		}
	}
	if len(reads) != 1 || m.ctrSeq != seq+1 || !m.ctrBusy || !m.ctrDirty {
		t.Fatalf("four L presses: %d reads, seq %d → %d, busy %v, dirty %v; want one read in flight and dirty",
			len(reads), seq, m.ctrSeq, m.ctrBusy, m.ctrDirty)
	}

	m = drainCmd(t, m, reads[0])
	if m.ctrSeq != seq+2 || m.ctrBusy || m.ctrDirty || !m.logFollow {
		t.Fatalf("after the reply: seq %d, busy %v, dirty %v, follow %v; want one more read, then idle",
			m.ctrSeq, m.ctrBusy, m.ctrDirty, m.logFollow)
	}
}

// TestContainerKeysInKeymap: the Keys dialog has the container's keys.
func TestContainerKeysInKeymap(t *testing.T) {
	m := pressKeys(t, onContainerTab(t, 120, 32), "?")
	view := wholeKeys(m)
	for _, want := range []string{"follow the log", "back", "filter apps, search a file"} {
		if !strings.Contains(view, want) {
			t.Errorf("keymap lacks %q:\n%s", want, view)
		}
	}
}

// TestContainerQueuedReadSurvivesFollowOff: open A (read in flight), esc, j,
// enter on B (queued, dirty), then up to its facts, which stops following. A's reply is dropped
// for B, and the queued read of B still starts.
func TestContainerQueuedReadSurvivesFollowOff(t *testing.T) {
	m := shopWithTwoContainers(t, goldenModel(t, 60, 24))
	m = pressKeys(t, m, "down", "down", "enter")
	upd, readA := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if m.ctrName != "shop-web-1" || readA == nil {
		t.Fatalf("open: container %q, read %v; want shop-web-1 read", m.ctrName, readA != nil)
	}
	for _, k := range []tea.Msg{tea.KeyPressMsg{Code: tea.KeyEscape}, runeKey('j'), tea.KeyPressMsg{Code: tea.KeyEnter},
		tea.WindowSizeMsg{Width: 40, Height: 16}, tea.KeyPressMsg{Code: tea.KeyPgUp}} {
		var cmd tea.Cmd
		upd, cmd = m.Update(k)
		m = upd.(Model)
		if cmd != nil {
			if _, ok := cmd().(ctrLogsMsg); ok {
				t.Fatalf("%v started a read while one is in flight", k)
			}
		}
	}
	if m.ctrName != "shop-db-1" || m.logFollow || !m.ctrDirty {
		t.Fatalf("container %q, follow %v, dirty %v; want shop-db-1, not following, dirty", m.ctrName, m.logFollow, m.ctrDirty)
	}

	upd, readB := m.Update(logsReadOf(t, readA))
	m = upd.(Model)
	if readB == nil {
		t.Fatal("the queued read of shop-db-1 was lost")
	}
	msg, ok := readB().(ctrLogsMsg)
	if !ok || msg.container != "shop-db-1" {
		t.Fatalf("follow-up read = %#v; want a read of shop-db-1", msg)
	}
	m = mustUpdate(t, m, msg)
	if !m.ctrLoaded || m.ctrBusy {
		t.Errorf("after B's reply: loaded %v, busy %v; want loaded, idle", m.ctrLoaded, m.ctrBusy)
	}
}

// logsReadOf runs cmd, a single read or a batch, and returns its log reply
// (an open batches the log read with the image read).
func logsReadOf(t *testing.T, cmd tea.Cmd) ctrLogsMsg {
	t.Helper()
	switch msg := cmd().(type) {
	case ctrLogsMsg:
		return msg
	case tea.BatchMsg:
		for _, c := range msg {
			if c == nil {
				continue
			}
			if lm, ok := c().(ctrLogsMsg); ok {
				return lm
			}
		}
	}
	t.Fatal("the command started no log read")
	return ctrLogsMsg{}
}

// partialLogsBackend returns lines read before a timeout, with the error.
type partialLogsBackend struct{ client.Backend }

func (partialLogsBackend) Logs(context.Context, string, string, int) ([]model.LogLine, error) {
	return []model.LogLine{{Stream: "stdout", Text: "got this far"}}, errors.New("log read timed out")
}

// TestContainerLogErrorKeepsLinesRead: a read that failed after some lines
// shows the error inline, above the lines it got.
func TestContainerLogErrorKeepsLinesRead(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.backend = partialLogsBackend{Backend: m.backend}
	m = pressKeys(t, m, "down", "down", "enter", "enter")
	view := stripANSI(m.View().Content)
	e, l := strings.Index(view, "logs unavailable: log read timed out"), strings.Index(view, "got this far")
	if e < 0 || l < e {
		t.Errorf("want the error above the lines read:\n%s", view)
	}
}

// imageText is what IMAGE holds, in 60 cells, plain.
func imageText(m Model) string { return stripANSI(strings.Join(factText(m.imageFacts(60)), "\n")) }

// factsText is what CONTAINER holds, in 60 cells, plain.
func factsText(m Model) string { return stripANSI(strings.Join(factText(m.containerFacts(60)), "\n")) }

func factText(lines []string, _ []int) []string { return lines }

// containerPage is the page of a container whose log is longer than any screen,
// opened from the app's page.
func containerPage(t *testing.T, w, h int) Model {
	t.Helper()
	m := pressKeys(t, logsModel(t, w, h), "enter")
	if !m.containerShown() || m.ctrName != "shop-web-1" || !m.logFollow {
		t.Fatalf("%dx%d: tab %v, container %q, follow %v", w, h, m.tab, m.ctrName, m.logFollow)
	}
	return m
}

// trimmed are the lines of s without their trailing blanks.
func trimmed(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}

// TestContainerFacts pins CONTAINER's lines: a running container, one that has
// stopped with nothing set, and a value longer than the box, which wraps.
func TestContainerFacts(t *testing.T) {
	m := onContainerTab(t, 154, 87)
	want := strings.Join([]string{
		"state       running  since " + goldenNow.Add(-3*time.Hour-12*time.Minute).Local().Format("15:04:05") + ", 3h",
		"health      healthy",
		"restart     unless-stopped",
		"ports       127.0.0.1:8080->80/tcp",
		"            9090/tcp  not published",
		"volumes     ./site:/usr/share/nginx/html:ro",
		"            shop-cache:/var/cache/nginx",
		"networks    shop_default, ingress",
		"command     /docker-entrypoint.sh nginx -g daemon off;",
		"",
		"cpu         0.4%",
		"memory      38.1 MiB  no limit",
		"net         ↓ 1.2 MiB  ↑ 9.8 MiB",
		"block       r 0 B  w 12.0 KiB",
	}, "\n")
	if got := trimmed(factsText(m)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	b := testBackend(m)
	b.Apps[1].Live[0] = model.Container{Name: "shop-web-1", State: "exited", StartedAt: goldenNow.Add(-72 * time.Hour)}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	want = strings.Join([]string{
		"state       exited  started " + goldenNow.Add(-72*time.Hour).Local().Format("Jan 02 15:04"),
		"health      no healthcheck",
		"restart     no",
		"ports       none",
		"volumes     none",
		"networks    none",
		"command     /docker-entrypoint.sh nginx -g daemon off;",
	}, "\n")
	if got := trimmed(factsText(m)); got != want {
		t.Errorf("stopped: got\n%s\nwant\n%s", got, want)
	}

	b.Apps[1].Live[0].Finished, b.Apps[1].Live[0].Health = true, "unhealthy"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	facts := strings.Join(factText(m.containerFacts(60)), "\n")
	if want := newOvStyles(r(m.opts.Theme)).dim.Render("unhealthy"); !strings.Contains(facts, want) {
		t.Errorf("the last health of a finished container is not dim:\n%q", facts)
	}
	if got := trimmed(factsText(m)); !strings.HasPrefix(got, "state       exited  finished  started ") {
		t.Errorf("finished: got\n%s", got)
	}

	long := strings.Repeat("0123456789", 12)
	b.Apps[1].Live[0].Volumes = []string{long}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := strings.Join(strings.Fields(factsText(m)), ""); !strings.Contains(got, long) {
		t.Errorf("a long volume is cut:\n%s", factsText(m))
	}
	// Each line has its own colour: one left open would run into the border.
	for _, ln := range factText(m.containerFacts(60)) {
		if strings.Contains(ln, "0123456789") && (!strings.Contains(ln, "\x1b[38") || !strings.HasSuffix(ln, "\x1b[m")) {
			t.Errorf("a wrapped line without its own colour: %q", ln)
		}
	}
}

// TestContainerImage pins IMAGE's lines and their order; every label is there, the
// OCI ones first; the image is read once per open, not on the follow tick.
func TestContainerImage(t *testing.T) {
	m := goldenModel(t, 154, 87)
	b := testBackend(m)
	labels := map[string]string{"zz": "last", "org.opencontainers.image.title": "web"}
	want := []string{
		"image       nginx:1.27-alpine",
		"digest      sha256:0123",
		"created     " + goldenNow.Add(-72*time.Hour).Local().Format("2006-01-02 15:04") + ", 3d ago",
		"size        2.0 KiB",
		"entrypoint  /run me",
		"exposes     80/tcp, 90/udp",
		"env names   PATH TZ",
		"",
		"labels      org.opencontainers.image.title=web",
	}
	for i := range 9 {
		labels[fmt.Sprintf("l%d", i)] = "v"
		want = append(want, fmt.Sprintf("            l%d=v", i))
	}
	want = append(want, "            zz=last")
	b.Images["shop-web-1"] = model.ImageInfo{Digest: "sha256:0123", Created: goldenNow.Add(-72 * time.Hour), Size: 2048,
		Entrypoint: []string{"/run", "me"}, ExposedPorts: []string{"80/tcp", "90/udp"}, EnvNames: []string{"PATH", "TZ"}, Labels: labels}
	m = pressKeys(t, m, "down", "down", "enter", "enter")
	if got := trimmed(imageText(m)); got != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}

	reads := b.ImageReads
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if b.ImageReads != reads {
		t.Errorf("the follow tick re-read the image (%d -> %d reads)", reads, b.ImageReads)
	}
}

// TestContainerImageStates: a runtime without image inspection shows the
// note, a failed read shows its error whole, metadata with nothing in it shows
// dashes, and a stale reply is dropped. The container's image is always named.
func TestContainerImageStates(t *testing.T) {
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	b.Images = nil
	m = pressKeys(t, m, "down", "down", "enter", "enter")
	const name = "image       nginx:1.27-alpine\n"
	if got := trimmed(imageText(m)); got != name+"image info not available for this runtime" {
		t.Errorf("unsupported:\n%s", got)
	}

	land := func(seq int, info model.ImageInfo, err error) string {
		m = mustUpdate(t, m, ctrImageMsg{seq: seq, app: "shop", container: "shop-web-1", info: info, err: err})
		return trimmed(imageText(m))
	}
	if got := land(m.ctrImageSeq, model.ImageInfo{}, errors.New("daemon \x1b[31mgone")); got != name+"image info unavailable: daemon gone" {
		t.Errorf("failed read:\n%s", got)
	}
	long := strings.TrimSpace(strings.Repeat("no answer ", 20))
	if got := land(m.ctrImageSeq, model.ImageInfo{}, errors.New(long)); !strings.Contains(strings.Join(strings.Fields(got), " "), long) {
		t.Errorf("a long error is cut:\n%s", got)
	}
	m.ctrImageErr = ""
	want := name + "digest      —\ncreated     —\nsize        0 B\nentrypoint  —\nexposes     —\nenv names   —\n\nlabels      —"
	if got := land(m.ctrImageSeq, model.ImageInfo{}, nil); got != want {
		t.Errorf("no metadata: got\n%s\nwant\n%s", got, want)
	}
	if got := land(m.ctrImageSeq-1, model.ImageInfo{Digest: "sha256:stale"}, nil); strings.Contains(got, "stale") {
		t.Error("a stale image reply landed")
	}
}

// TestContainerLayouts: where the panels of a container's page are on each layout,
// where tab goes, and that the log has all of main where the facts are beside it.
func TestContainerLayouts(t *testing.T) {
	for _, c := range []struct {
		size  [2]int
		panes string
		focus []focus // after each tab, back to main
	}{
		{pageSizes[0], "main 28,1 168x85 container 196,1 114x17 image 196,18 114x21 activity 196,39 114x47",
			[]focus{focusActivity, focusSidebar, focusMain}},
		{pageSizes[1], "main 28,1 126x64 container 0,65 77x21 image 77,65 77x21", []focus{focusSidebar, focusMain}},
		{pageSizes[2], "main 28,1 92x36 container 0,37 60x12 image 60,37 60x12", []focus{focusFacts, focusImage, focusSidebar, focusMain}},
		{pageSizes[3], "main 28,1 92x24 events 0,25 120x6", []focus{focusEvents, focusSidebar, focusMain}},
		{pageSizes[4], "main 28,1 52x18 events 0,19 80x4", []focus{focusEvents, focusSidebar, focusMain}},
		{pageSizes[5], "main 0,1 60x22", []focus{focusEvents, focusSidebar, focusMain}},
	} {
		m := containerPage(t, c.size[0], c.size[1])
		var panes []string
		for _, h := range m.draw().hits {
			if name, ok := strings.CutPrefix(h.id, "pane:"); ok {
				panes = append(panes, fmt.Sprintf("%s %d,%d %dx%d", name, h.x, h.y, h.w, h.h))
			}
		}
		if got := strings.Join(panes, " "); got != c.panes {
			t.Errorf("%v: %q, want %q", c.size, got, c.panes)
		}
		text := stripANSI(m.View().Content)
		if !strings.Contains(strings.Split(text, "\n")[1], "─ LOGS  demo / shop / shop-web-1 ─") {
			t.Errorf("%v: title %q", c.size, strings.Split(text, "\n")[1])
		}
		_, h := m.logsRoom()
		if rows := strings.Count(logsText(m), "web "); m.onePage() && rows != m.middleHeight()-3 || rows > h {
			t.Errorf("%v: %d log lines in a panel of %d", c.size, rows, m.middleHeight())
		}
		for i, want := range c.focus {
			if m = pressKeys(t, m, "tab"); m.focus != want {
				t.Errorf("%v: tab %d: focus %v, want %v", c.size, i+1, m.focus, want)
			}
		}
		// The facts come with the log on the layouts with tabs.
		if !m.onePage() {
			m = pressKeys(t, m, "L")
			m.scrollLogs(-1000)
			top := strings.Split(logsText(m), "\n")[0]
			if two := strings.Contains(top, "IMAGE"); !strings.HasPrefix(top, "CONTAINER") || two != (c.size[0] == 120) {
				t.Errorf("%v: the first line is %q", c.size, top)
			}
		}
	}
}

// TestContainerBoxScrolls: a box with more than it shows says so, takes the focus
// and scrolls with j, pgdown and the wheel to its last line; esc goes back to the log.
func TestContainerBoxScrolls(t *testing.T) {
	for _, size := range pageSizes[:3] {
		m := goldenModel(t, size[0], size[1])
		b := testBackend(m)
		labels := map[string]string{}
		for i := range 40 {
			labels[fmt.Sprintf("label%02d", i)] = "v"
			b.Apps[1].Live[0].Volumes = append(b.Apps[1].Live[0].Volumes, fmt.Sprintf("vol%02d:/data", i))
		}
		b.Images["shop-web-1"] = model.ImageInfo{Labels: labels}
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "down", "enter", "enter")
		for _, box := range []struct {
			focus focus
			pane  string
			last  string
		}{{focusFacts, "pane:container", "networks "}, {focusImage, "pane:image", "label39=v"}} {
			if m = pressKeys(t, m, "tab"); m.focus != box.focus {
				t.Fatalf("%v: focus %v, want %v", size, m.focus, box.focus)
			}
			lines, h, _ := m.ctrBox(box.focus)
			if text := stripANSI(m.View().Content); !strings.Contains(text, fmt.Sprintf(" 1-%d of %d ", h, len(lines))) || strings.Contains(text, box.last) {
				t.Errorf("%v: %s does not say what it shows:\n%s", size, box.pane, text)
			}
			off := func(m Model) int { _, _, off := m.ctrBox(box.focus); return off }
			if got := off(pressKeys(t, m, "j", "j", "k")); got != 1 {
				t.Errorf("%v: %s: j j k scrolls to %d", size, box.pane, got)
			}
			if got := off(mustUpdate(t, m, wheelDownOn(t, m, box.pane))); got != 3 {
				t.Errorf("%v: %s: the wheel scrolls to %d", size, box.pane, got)
			}
			end := m
			for range 60 {
				end = key(t, end, tea.KeyPressMsg{Code: tea.KeyPgDown})
			}
			if off(end) != len(lines)-h || !strings.Contains(stripANSI(end.View().Content), box.last) {
				t.Errorf("%v: %s: pgdown ends at %d of %d", size, box.pane, off(end), len(lines)-h)
			}
			if back := pressKeys(t, end, "esc"); back.focus != focusMain || !back.containerShown() || !back.logFollow {
				t.Errorf("%v: esc from %s: focus %v, tab %v", size, box.pane, back.focus, back.tab)
			}
		}
	}
}

// wheelDownOn is one wheel notch down in the middle of a hit.
func wheelDownOn(t *testing.T, m Model, id string) tea.Msg {
	t.Helper()
	click := clickAt(t, m, id).(tea.MouseClickMsg)
	return tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: click.X, Y: click.Y})
}

// TestContainerKeepsThePlace: a log paused in LOGS is paused at the same line on the
// container's page, reads nothing there, and is so again after esc, also when the
// facts above it take rows. A place found on the page is kept in LOGS too.
func TestContainerKeepsThePlace(t *testing.T) {
	for _, size := range pageSizes {
		m := logsFocusedModel(t, size[0], size[1])
		for range 100 {
			m = pressKeys(t, m, "k")
		}
		first := func(m Model) string { return strings.TrimSpace(strings.Split(logsText(m), "\n")[0]) }
		was, reads := first(m), len(testBackend(m).LogReads)
		back := "1"
		if m.onePage() {
			back = "esc"
		}
		page := pressKeys(t, m, back, "enter")
		if !page.containerShown() || page.logFollow || first(page) != was || len(testBackend(m).LogReads) != reads {
			t.Errorf("%v: opened at %q, follow %v, %d reads; want %q", size, first(page), page.logFollow, len(testBackend(m).LogReads)-reads, was)
		}
		if back := pressKeys(t, page, "esc", "5"); !back.logsFocused() || back.logFollow || first(back) != was {
			t.Errorf("%v: closed at %q, follow %v; want %q", size, first(back), back.logFollow, was)
		}
		page = pressKeys(t, page, "k", "k")
		was = first(page)
		if back := pressKeys(t, page, "esc", "5"); back.logFollow || first(back) != was {
			t.Errorf("%v: moved on the page, closed at %q; want %q", size, first(back), was)
		}
		if on := pressKeys(t, page, "G"); !on.logFollow || !strings.Contains(logsText(on), "web 150") {
			t.Errorf("%v: G: follow %v:\n%s", size, on.logFollow, logsText(on))
		}
	}
}

// TestContainerSearch: / searches the loaded lines from the first on show, whatever
// their case; it brings the match on show and pauses there, n and N step and wrap,
// new lines do not move it, and esc clears the search before it goes back.
func TestContainerSearch(t *testing.T) {
	for _, size := range pageSizes {
		m := goldenModel(t, size[0], size[1])
		lines := logLines("web", 150)
		for _, i := range []int{10, 70, 140} {
			lines[i].Text = fmt.Sprintf("Needle \x1b[31m%03d", i)
		}
		b := testBackend(m)
		b.LogLines["shop-web-1"] = lines
		m = pressKeys(t, m, "down", "down", "enter", "enter")
		m = pressKeys(t, m, "k") // pauses one line above the end
		m = pressKeys(t, m, "/", "n", "E", "e")
		on := func(m Model, want int) {
			t.Helper()
			if m.ctrMatch != want || m.logFollow || !strings.Contains(logsText(m), fmt.Sprintf("Needle %03d", want)) {
				t.Errorf("%v: on line %d, follow %v, want %d:\n%s", size, m.ctrMatch, m.logFollow, want, logsText(m))
			}
		}
		first := 140
		if size == pageSizes[0] {
			first = 70 // its window has 82 rows: from line 67
		}
		on(m, first)
		if !m.ctrSearching || !strings.Contains(viewText(m), "/nEe▏ 3 matches") {
			t.Errorf("%v: the title has no search: %q", size, strings.Split(viewText(m), "\n")[1])
		}
		m = pressKeys(t, m, "enter")
		if first == 70 {
			m = pressKeys(t, m, "n")
		}
		on(m, 140)
		m = pressKeys(t, m, "n")
		on(m, 10)
		m = pressKeys(t, m, "n")
		on(m, 70)
		m = pressKeys(t, m, "N", "N")
		on(m, 140)
		m = pressKeys(t, m, "n")
		was := logsText(m)
		b.LogLines["shop-web-1"] = logLines("late", 150)
		if m = mustUpdate(t, m, tickMsg(goldenNow)); logsText(m) != was {
			t.Errorf("%v: a tick moved the match", size)
		}
		if m = pressKeys(t, m, "esc"); !m.containerShown() || m.ctrQuery != "" || logsText(m) != was {
			t.Errorf("%v: the first esc: tab %v, query %q", size, m.tab, m.ctrQuery)
		}
		if m = pressKeys(t, m, "esc"); m.tab != tabDetail || m.selectedApp() != "shop" {
			t.Errorf("%v: the second esc: tab %v", size, m.tab)
		}
	}
}

func viewText(m Model) string { return stripANSI(m.View().Content) }

// TestContainerSearchStart: n and N of a followed log start at its end, those of one
// scrolled away from its match at what is on show; a search without a match leaves
// the follow, and one still open ends with the page.
func TestContainerSearchStart(t *testing.T) {
	m := pressKeys(t, containerPage(t, 154, 87), "/", "z", "z", "enter")
	if !m.logFollow || m.escDoes() != "clear search" {
		t.Errorf("no match: follow %v, esc %q", m.logFollow, m.escDoes())
	}
	m = pressKeys(t, m, "esc", "/", "w", "e", "b", "enter", "L")
	if got := pressKeys(t, m, "N").ctrMatch; got != 149 {
		t.Errorf("N of a followed log goes to %d, want the last line", got)
	}
	if got := pressKeys(t, m, "n").ctrMatch; got != 0 {
		t.Errorf("n of a followed log goes to %d, want the first line", got)
	}
	m = pressKeys(t, m, "n") // line 0
	m.scrollLogs(40)
	if got := pressKeys(t, m, "n").ctrMatch; got != 40 {
		t.Errorf("n goes to %d, want the first line on show, 40", got)
	}
	m = pressKeys(t, m, "/", "w")
	testBackend(m).Apps = testBackend(m).Apps[:1] // the app goes
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.ctrSearching || m.ctrQuery != "" || inContainer(m) {
		t.Errorf("the page closed: typing %v, query %q, tab %v", m.ctrSearching, m.ctrQuery, m.tab)
	}
}

// TestContainerSearchPaste: pasted text goes to the search being typed.
func TestContainerSearchPaste(t *testing.T) {
	m := mustUpdate(t, pressKeys(t, containerPage(t, 120, 32), "/"), tea.PasteMsg{Content: "WEB 07"})
	if m.ctrQuery != "WEB 07" || m.ctrMatch != 69 || m.cmpQuery != "" {
		t.Errorf("query %q, line %d, compose %q", m.ctrQuery, m.ctrMatch, m.cmpQuery)
	}
}

// TestMarkMatches: every match is on Warn, the rest is plain, and the text is whole.
func TestMarkMatches(t *testing.T) {
	rl := r("macchiato")
	plain, found := lipgloss.NewStyle().Foreground(rl.Text), lipgloss.NewStyle().Background(rl.Warn).Foreground(rl.Bg)
	if got, want := markMatches(rl, "an Anvil", "an"), found.Render("an")+plain.Render(" ")+found.Render("An")+plain.Render("vil"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	line := model.LogLine{Time: goldenNow, Text: "an"}
	if on, off := logLine(rl, line, "an", true, 80), logLine(rl, line, "an", false, 80); on == off || stripANSI(on) != stripANSI(off) {
		t.Errorf("the match that the search is on is not marked: %q", on)
	}
}

// TestContainerGone: a container that leaves its app says so in place of its log and
// is read no more; the page stays, and it has the log again once it is back.
func TestContainerGone(t *testing.T) {
	for _, size := range pageSizes {
		m := containerPage(t, size[0], size[1])
		b := testBackend(m)
		live := b.Apps[1].Live
		b.Apps[1].Live = live[1:]
		m = mustUpdate(t, m, tickMsg(goldenNow))
		reads := len(b.LogReads)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if got := strings.TrimSpace(logsText(m)); !strings.HasPrefix(got, "shop-web-1 is not in this app any more") || len(b.LogReads) != reads || !m.containerShown() {
			t.Errorf("%v: %q, %d reads, tab %v", size, got, len(b.LogReads)-reads, m.tab)
		}
		if bar := barText(m); strings.Contains(bar, "search") || strings.Contains(bar, "scroll") || strings.Contains(bar, "pause") {
			t.Errorf("%v: the bar has keys that do nothing: %s", size, bar)
		}
		// A paused log keeps its place meanwhile: the keys have nothing to act on.
		paused := m
		paused.logFollow, paused.logOff = false, 40
		if paused = pressKeys(t, paused, "k", "L", "G"); paused.logFollow || paused.logOff != 40 || paused.logsTag() != "" {
			t.Errorf("%v: a key moved the log that is gone: follow %v, line %d", size, paused.logFollow, paused.logOff)
		}
		b.Apps[1].Live = live
		if m = mustUpdate(t, m, tickMsg(goldenNow)); !strings.Contains(logsText(m), "web 150") || len(b.LogReads) == reads {
			t.Errorf("%v: back again, %d reads:\n%s", size, len(b.LogReads)-reads, logsText(m))
		}
	}
}

// TestContainerNumberKeys: 5 is the page itself; the others do what they do on the
// app's page, which closes this one.
func TestContainerNumberKeys(t *testing.T) {
	for _, size := range pageSizes {
		m := containerPage(t, size[0], size[1])
		if got := pressKeys(t, m, "5"); got.View().Content != m.View().Content || !got.containerShown() {
			t.Errorf("%v: 5 changed the screen", size)
		}
		for _, k := range []string{"1", "2", "3", "4", "6"} {
			got, want := pressKeys(t, m, k), pressKeys(t, logsModel(t, size[0], size[1]), k)
			if got.tab != want.tab || got.focus != want.focus || got.selectedApp() != "shop" {
				t.Errorf("%v: %s: tab %v, focus %v; want %v, %v", size, k, got.tab, got.focus, want.tab, want.focus)
			}
		}
	}
}

// TestContainerAcrossResize: the page stays as the layout changes, at its place in the
// log, and a focus on a panel that goes away goes to the log.
func TestContainerAcrossResize(t *testing.T) {
	m := pressKeys(t, containerPage(t, 310, 87), "tab")
	if m.focus != focusActivity {
		t.Fatalf("focus %v, want ACTIVITY", m.focus)
	}
	m.scrollLogs(-60)
	was := m.logOff
	for _, size := range [][2]int{{120, 32}, {60, 24}, {154, 87}, {310, 87}} {
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		if !m.containerShown() || m.focus != focusMain || m.logOff != was || m.logFollow {
			t.Errorf("%v: tab %v, focus %v, line %d; want line %d", size, m.tab, m.focus, m.logOff, was)
		}
	}
}

// TestContainerActivity: a row of the ACTIVITY beside the log opens with a click, and
// closing it is back on the container's page.
func TestContainerActivity(t *testing.T) {
	m := containerPage(t, 310, 87)
	m = mustClickHit(t, m, actHit(m, 0))
	if m.eventModal == nil || m.focus != focusActivity {
		t.Fatalf("dialog %v, focus %v", m.eventModal != nil, m.focus)
	}
	if m = pressKeys(t, m, "esc"); !m.containerShown() || m.eventModal != nil {
		t.Errorf("closed: tab %v", m.tab)
	}
}

// TestSearchEndsWhenLeft: a search takes the keys only while what it searches is on
// show. The Docker view, a dialog and another page end the typing; the query stays, as
// after enter, while its page does.
func TestSearchEndsWhenLeft(t *testing.T) {
	searches := map[string]func(w, h int) Model{
		"log":     func(w, h int) Model { return pressKeys(t, containerPage(t, w, h), "/", "w") },
		"compose": func(w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "down", "enter", "6", "/", "w") },
	}
	typed := func(m Model) bool { return m.cmpSearching || m.ctrSearching || m.typingSearch() }
	for name, search := range searches {
		for _, size := range [][2]int{{310, 87}, {120, 32}} {
			m := search(size[0], size[1])
			if !m.typingSearch() {
				t.Fatalf("%s at %v: not typing", name, size)
			}
			query := m.ctrQuery + m.cmpQuery
			docker := mustClickHit(t, m, "view:docker")
			was := docker.dockCursor()
			moved := pressKeys(t, docker, "j")
			if typed(docker) || moved.dockCursor() == was || moved.ctrQuery+moved.cmpQuery != query {
				t.Errorf("%s at %v: in the Docker view: typing %v, query %q, cursor %d", name, size, typed(docker), moved.ctrQuery+moved.cmpQuery, moved.dockCursor())
			}
			if back := pressKeys(t, moved, "d"); typed(back) || back.ctrQuery+back.cmpQuery != query || back.escDoes() != "clear search" {
				t.Errorf("%s at %v: back again: typing %v, query %q", name, size, typed(back), back.ctrQuery+back.cmpQuery)
			}
			if dash := mustClickHit(t, search(size[0], size[1]), "chip:overview"); typed(dash) || !dash.dashboardShown() {
				t.Errorf("%s at %v: typing on the Overview", name, size)
			}
			if other := mustClickHit(t, search(size[0], size[1]), "app:gitea"); typed(other) || other.selectedApp() != "gitea" || other.ctrQuery != "" {
				t.Errorf("%s at %v: on %q: typing %v, query %q", name, size, other.selectedApp(), typed(other), other.ctrQuery+other.cmpQuery)
			}
		}
		m := search(310, 87)
		query := m.ctrQuery + m.cmpQuery
		m = mustClickHit(t, m, actHit(m, 0))
		if m.eventModal == nil || typed(m) {
			t.Errorf("%s: a dialog: open %v, typing %v", name, m.eventModal != nil, typed(m))
		}
		if m = pressKeys(t, m, "esc"); typed(m) || m.ctrQuery+m.cmpQuery != query {
			t.Errorf("%s: closed: typing %v, query %q", name, typed(m), m.ctrQuery+m.cmpQuery)
		}
	}
	// A host with no app has no file to search.
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	b.Hosts = append(b.Hosts, model.HostPill{Name: "bare", Transport: "mem"})
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "enter", "6", "/", "w")
	if m = mustClickHit(t, m, "host:bare"); typed(m) || m.selectedApp() != "" {
		t.Errorf("a bare host: typing %v, app %q", typed(m), m.selectedApp())
	}
}

// TestContainerSearchHoldsDialogs: a draft dialog that gets ready while the log's
// search is typed waits until that ends.
func TestContainerSearchHoldsDialogs(t *testing.T) {
	m := pressKeys(t, containerPage(t, 120, 32), "/", "w")
	m.openDraftUI(&draftUI{kind: dkClashes})
	if m = pressKeys(t, m, "e"); m.draftUI != nil || m.ctrQuery != "we" {
		t.Fatalf("the dialog took the keys: open %v, query %q", m.draftUI != nil, m.ctrQuery)
	}
	if m = pressKeys(t, m, "enter"); m.draftUI == nil {
		t.Error("the dialog did not open after enter")
	}
}

// TestContainerSearchBackspace: backspace takes a letter of the log's search, and not
// of the compose file's.
func TestContainerSearchBackspace(t *testing.T) {
	m := pressKeys(t, containerPage(t, 120, 32), "/", "w", "é")
	m.cmpQuery = "image"
	if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace}); m.ctrQuery != "w" || m.cmpQuery != "image" {
		t.Errorf("query %q, compose %q", m.ctrQuery, m.cmpQuery)
	}
}

// longFacts is the container's page with more volumes and labels than any box has rows
// for, and a log longer than any screen.
func longFacts(t *testing.T, w, h int) Model {
	t.Helper()
	m := logsModel(t, w, h)
	b := testBackend(m)
	labels := map[string]string{}
	for i := range 40 {
		labels[fmt.Sprintf("label%02d", i)] = "v"
		b.Apps[1].Live[0].Volumes = append(b.Apps[1].Live[0].Volumes, fmt.Sprintf("vol%02d:/data", i))
	}
	b.Images["shop-web-1"] = model.ImageInfo{Digest: "sha256:0123", Labels: labels}
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "enter")
	if !m.containerShown() || !m.ctrImageLoaded {
		t.Fatalf("tab %v, image read %v", m.tab, m.ctrImageLoaded)
	}
	return m
}

// TestContainerLogKeysEverywhere: / n N L G act on the page's log from its boxes and
// from EVENTS, and only / takes the focus; j stays the box's, enter does nothing in a
// box and 5 goes to the log. In APPS, and where the log is not on show, they do what
// they do elsewhere.
func TestContainerLogKeysEverywhere(t *testing.T) {
	for _, c := range []struct {
		size  [2]int
		focus focus
	}{
		{[2]int{310, 87}, focusFacts}, {[2]int{310, 87}, focusImage}, {[2]int{310, 87}, focusActivity},
		{[2]int{154, 87}, focusFacts}, {[2]int{154, 87}, focusImage}, {[2]int{120, 32}, focusEvents},
	} {
		m := longFacts(t, c.size[0], c.size[1])
		m.focus = c.focus
		check := func(what string, m Model, follow bool, f focus) {
			t.Helper()
			if m.logFollow != follow || m.focus != f || !m.containerShown() || m.screen != "" || m.filter.Focused() {
				t.Errorf("%v, focus %v: %s: follow %v, focus %v, tab %v, screen %q, filter %v", c.size, c.focus, what, m.logFollow, m.focus, m.tab, m.screen, m.filter.Focused())
			}
		}
		check("j", pressKeys(t, m, "j"), true, c.focus)
		paused := pressKeys(t, m, "L")
		check("L", paused, false, c.focus)
		check("L L", pressKeys(t, paused, "L"), true, c.focus)
		if c.focus == focusEvents { // its own G
			ev := pressKeys(t, paused, "k", "k")
			if !ev.evPaused {
				t.Fatal("k does not pause EVENTS")
			}
			ev = pressKeys(t, ev, "G")
			check("G", ev, false, c.focus)
			if ev.evPaused {
				t.Error("G in EVENTS does not go to the newest event")
			}
		} else {
			check("G", pressKeys(t, paused, "G"), true, c.focus)
		}
		found := pressKeys(t, m, "/", "w", "e", "b", " ", "0", "1")
		check("/", found, false, focusMain)
		if found.ctrQuery != "web 01" || found.ctrMatch != 9 {
			t.Errorf("%v, focus %v: / finds %q on line %d", c.size, c.focus, found.ctrQuery, found.ctrMatch)
		}
		found = pressKeys(t, found, "enter")
		found.focus = c.focus
		next := pressKeys(t, found, "n")
		check("n", next, false, c.focus)
		if back := pressKeys(t, next, "N"); next.ctrMatch != 10 || back.ctrMatch != 9 {
			t.Errorf("%v, focus %v: n goes to line %d, N to %d", c.size, c.focus, next.ctrMatch, back.ctrMatch)
		}
		check("5", pressKeys(t, m, "5"), true, focusMain)
		if m.boxFocused() {
			check("enter", pressKeys(t, m, "enter"), true, c.focus)
		}
	}

	apps := longFacts(t, 310, 87)
	apps.focus = focusSidebar
	if m := pressKeys(t, apps, "/"); !m.filter.Focused() || m.ctrSearching {
		t.Error("/ in APPS is not its filter")
	}
	if m := pressKeys(t, apps, "L"); m.screen != "" || !m.logFollow {
		t.Errorf("L in APPS: screen %q, follow %v", m.screen, m.logFollow)
	}
	// EVENTS over the whole narrow screen, and beside the Docker view.
	for name, m := range map[string]Model{"narrow": containerPage(t, 60, 24), "docker": pressKeys(t, containerPage(t, 120, 32), "L", "d")} {
		m.focus = focusEvents
		m = pressKeys(t, m, "k", "k")
		follow := m.logFollow
		if m = pressKeys(t, m, "G"); m.evPaused || m.logFollow != follow {
			t.Errorf("%s: G in EVENTS: paused %v, log follows %v", name, m.evPaused, m.logFollow)
		}
	}
}

// firstRow is the first row of the log's view, as it is drawn.
func firstRow(m Model) string { return strings.TrimRight(strings.Split(logsText(m), "\n")[0], " ") }

// TestContainerFactsStay: above the log the first line on show stays as the facts
// before it, or its own, change length; a place in the log stays too, and a followed
// log is at its end.
func TestContainerFactsStay(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}, {60, 24}} {
		open := func() Model {
			m := containerPage(t, size[0], size[1])
			m.ctrImage, m.ctrImageLoaded = model.ImageInfo{}, false // it is still being read
			return m
		}
		labels := map[string]string{}
		for i := range 40 {
			labels[fmt.Sprintf("label%02d", i)] = "v"
		}
		land := func(m Model) Model {
			return mustUpdate(t, m, ctrImageMsg{seq: m.ctrImageSeq, app: "shop", container: "shop-web-1", info: model.ImageInfo{Labels: labels}})
		}
		m := open()
		m.scrollLogs(-1000)
		if got := firstRow(land(m)); !strings.HasPrefix(got, "CONTAINER") {
			t.Errorf("%v: the image landed: from CONTAINER to %q", size, got)
		}
		m = open()
		if m = land(m); !m.logFollow || !strings.Contains(logsText(m), "web 150") {
			t.Errorf("%v: the image landed: follow %v:\n%s", size, m.logFollow, logsText(m))
		}
		m = open()
		m.scrollLogs(-60)
		if was := firstRow(m); !strings.Contains(was, "web ") || firstRow(land(m)) != was {
			t.Errorf("%v: the image landed: the log went from %q to %q", size, was, firstRow(land(m)))
		}

		// Ports come above the place, in CONTAINER itself and in IMAGE.
		for _, at := range []string{"networks ", "label20=v", "LOGS 150"} {
			m := land(open())
			m.scrollLogs(-1000)
			for range 100 {
				if strings.Contains(firstRow(m), at) {
					break
				}
				m.scrollLogs(1)
			}
			was := firstRow(m)
			b := testBackend(m)
			for i := range 3 {
				b.Apps[1].Live[0].Ports = append(b.Apps[1].Live[0].Ports, model.Port{Ctl: 7000 + i})
			}
			now := firstRow(mustUpdate(t, m, tickMsg(goldenNow)))
			if at == "networks " && size[0] == 120 { // IMAGE beside it has moved on
				was, now = was[:20], now[:20]
			}
			if !strings.Contains(was, at) || now != was {
				t.Errorf("%v: three more ports: from %q to %q, want %q", size, was, now, at)
			}
		}
	}
}

// TestContainerPauseBeforeRead: L before the first read does nothing, so that the log
// lands on its newest line.
func TestContainerPauseBeforeRead(t *testing.T) {
	for _, size := range pageSizes {
		m := logsModel(t, size[0], size[1])
		m.ctrName, m.ctrLogs, m.ctrLoaded = "", nil, false
		upd, read := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = pressKeys(t, upd.(Model), "L")
		if !m.logFollow || strings.Contains(barText(m), "L pause") {
			t.Errorf("%v: L before the read: follow %v, bar %s", size, m.logFollow, barText(m))
		}
		if m = mustUpdate(t, m, logsReadOf(t, read)); !strings.Contains(logsText(m), "web 150") {
			t.Errorf("%v: landed:\n%s", size, logsText(m))
		}
	}
}

// TestContainerMatchIsAMatch: the line marked as the search's own holds the query. It
// moves with its line as others come, goes to the nearest match when that is gone, and
// with no match none is marked. n goes on from what is on show.
func TestContainerMatchIsAMatch(t *testing.T) {
	mark := lipgloss.NewStyle().Foreground(r("macchiato").Accent).Bold(true)
	marked := func(m Model) (out []string) {
		body := m.logBody()
		for i := range body.n {
			if ln := body.item(i); strings.HasPrefix(ln, strings.SplitAfter(mark.Render("X"), "X")[0][:len(mark.Render("X"))-len("X\x1b[m")]) {
				out = append(out, strings.Fields(stripANSI(ln))[2])
			}
		}
		return out
	}
	search := func() Model {
		m := pressKeys(t, containerPage(t, 310, 87), "/", "w", "e", "b", " ", "1", "0", "0", "enter")
		if got := marked(m); len(got) != 1 || got[0] != "100" || m.ctrMatch != 99 {
			t.Fatalf("marked %q, line %d", got, m.ctrMatch)
		}
		return m
	}
	for _, c := range []struct {
		name  string
		lines []model.LogLine
		match int
		want  int // how many lines are marked
	}{
		{"it moved up", append(logLines("web", 150)[20:], logLines("zed", 20)...), 79, 1},
		{"others hold it", func() []model.LogLine {
			out := logLines("zed", 150)
			out[3].Text, out[140].Text = "web 100", "web 100"
			return out
		}(), 3, 1},
		{"none holds it", logLines("zed", 150), 0, 0},
	} {
		m := pressKeys(t, search(), "L")
		testBackend(m).LogLines["shop-web-1"] = c.lines
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "L")
		if got := marked(m); len(got) != c.want || c.want > 0 && (got[0] != "100" || m.ctrMatch != c.match) {
			t.Errorf("%s: marked %q, line %d; want line %d", c.name, got, m.ctrMatch, c.match)
		}
	}
	// Lines that say the same at the same time are told apart by where they are.
	same := make([]model.LogLine, 9)
	if got := movedTo(same, same, 5); got != 5 {
		t.Errorf("an unchanged log moved line 5 to %d", got)
	}
}

// TestContainerImageReadAgain: the image is read again when the container was recreated
// or has another image, once, with the old facts on show until then; a read that fails
// says so and is not tried again. One read runs at a time, and none while the page is
// not on show.
func TestContainerImageReadAgain(t *testing.T) {
	m := containerPage(t, 154, 87)
	b := testBackend(m)
	b.Images["shop-web-1"] = model.ImageInfo{Digest: "sha256:new"}
	old, reads := imageText(m), b.ImageReads
	c := &b.Apps[1].Live[0]
	read := func() model.Container { return *c }
	was := read()

	// tick is a snapshot read; the image read that it starts is returned, not run.
	tick := func(m Model) (Model, tea.Cmd) {
		snap, err := b.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		upd, _ := m.update(refreshMsg{snap: snap, events: m.evRaw})
		cmd := upd.imageSync()
		return upd, cmd
	}
	if _, cmd := tick(m); cmd != nil {
		t.Error("nothing changed: read again")
	}
	c.StartedAt = c.StartedAt.Add(time.Minute)
	m, first := tick(m)
	if first == nil || imageText(m) != old {
		t.Fatalf("recreated: read %v:\n%s", first != nil, imageText(m))
	}
	c.Image = "nginx:1.28"
	m, second := tick(m)
	if second != nil {
		t.Error("two image reads at a time")
	}
	m = mustUpdate(t, m, first()) // starts the one for the new image, and runs it
	if !strings.Contains(imageText(m), "sha256:new") || !strings.Contains(imageText(m), "nginx:1.28") || b.ImageReads != reads+2 {
		t.Errorf("%d reads:\n%s", b.ImageReads-reads, imageText(m))
	}

	b.ImageErr = errors.New("no such image")
	c.Image = was.Image
	reads = b.ImageReads
	m = mustUpdate(t, mustUpdate(t, m, tickMsg(goldenNow)), tickMsg(goldenNow))
	if !strings.Contains(imageText(m), "image info unavailable: no such image") || b.ImageReads != reads+1 {
		t.Errorf("failed: %d reads:\n%s", b.ImageReads-reads, imageText(m))
	}

	b.ImageErr = nil
	m = pressKeys(t, m, "d")
	c.StartedAt = c.StartedAt.Add(time.Minute)
	if m = mustUpdate(t, m, tickMsg(goldenNow)); b.ImageReads != reads+1 {
		t.Error("read under the Docker view")
	}
	if m = pressKeys(t, m, "d"); b.ImageReads != reads+2 || !strings.Contains(imageText(m), "sha256:new") {
		t.Errorf("on show again: %d reads:\n%s", b.ImageReads-reads, imageText(m))
	}
	m = pressKeys(t, m, "esc")
	c.StartedAt = c.StartedAt.Add(time.Minute)
	if m = mustUpdate(t, m, tickMsg(goldenNow)); b.ImageReads != reads+2 {
		t.Error("read with the page closed")
	}
}

// TestContainerActivityRoom: ACTIVITY beside the log knows its rows: its cursor stays in
// the window to the last one.
func TestContainerActivityRoom(t *testing.T) {
	m := containerPage(t, 310, 87)
	for i := range 90 {
		testBackend(m).AddEvent(model.Event{App: "shop", Time: at(float64(i)), Action: "sync", Result: "ok", Summary: fmt.Sprintf("pass %d.", i)})
	}
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "tab")
	if m.focus != focusActivity {
		t.Fatalf("focus %v", m.focus)
	}
	for i := 89; i > 0; i-- {
		if !strings.Contains(viewText(m), fmt.Sprintf(" pass %d. ", i)) {
			t.Fatalf("the cursor is on pass %d, which is not on show", i)
		}
		m = pressKeys(t, m, "j")
	}
}

// TestContainerOpensAtTheTop: another container's boxes start at their first line.
func TestContainerOpensAtTheTop(t *testing.T) {
	m := longFacts(t, 154, 87)
	m.scrollBox(focusFacts, 5)
	m.scrollBox(focusImage, 5)
	if m.factsOff != 5 || m.imageOff != 5 {
		t.Fatalf("scrolled to %d and %d", m.factsOff, m.imageOff)
	}
	if m = pressKeys(t, m, "esc", "j", "enter"); m.ctrName != "shop-db-1" || m.factsOff != 0 || m.imageOff != 0 {
		t.Errorf("%s opens at %d and %d", m.ctrName, m.factsOff, m.imageOff)
	}
}

// TestContainerSmallTexts: the heading above the log says that it is paused, a long
// app's name is cut in the key bar, and the toasts end at main's border.
func TestContainerSmallTexts(t *testing.T) {
	m := pressKeys(t, containerPage(t, 80, 24), "k")
	m.logOff = -1
	m.logAt = pagePos{sec: secCtrLog}
	if got := firstRow(m); got != "LOGS 150  last 200 · paused · L follows" {
		t.Errorf("heading %q", got)
	}
	if got := m.toastFloor(20); got != 20 {
		t.Errorf("toast floor %d, want 20", got)
	}
	m.ctrApp = strings.Repeat("long", 10)
	if got, want := m.escDoes(), "back to "+strings.Repeat("long", 7)+"l…"; got != want {
		t.Errorf("esc %q, want %q", got, want)
	}
}

// TestSearchClosedByItself: what is typed on when a prompt closes without the user runs
// nothing, until a pause, enter or esc. A smaller screen does not close it.
func TestSearchClosedByItself(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {60, 24}} {
		m := pressKeys(t, pageModel(t, 310, 87, nil), "/", "z", "z")
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = pressKeys(t, m, "s")
		if m.cmpQuery != "zzs" || !m.typingSearch() || len(m.ops) != 0 {
			t.Errorf("%v: query %q, typing %v, %d operations", size, m.cmpQuery, m.typingSearch(), len(m.ops))
		}
	}
	for name, m := range map[string]Model{
		"compose": pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "6", "/", "w"),
		"log":     pressKeys(t, containerPage(t, 120, 32), "/", "w"),
	} {
		now := goldenNow
		m.now = func() time.Time { return now }
		b := testBackend(m)
		b.Apps = slices.DeleteFunc(b.Apps, func(st model.AppStatus) bool { return st.App == m.selectedApp() })
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.typingSearch() {
			t.Fatalf("%s: still typing", name)
		}
		opens := func(m Model) bool {
			t.Helper()
			next, _ := m.Update(runeKey('?'))
			return next.(Model).activeOverlay() == ovKeymap
		}
		now = now.Add(time.Second)
		if m = mustUpdate(t, m, runeKey('?')); m.activeOverlay() != ovNone {
			t.Errorf("%s: a key typed on ran", name)
		}
		now = now.Add(time.Second)
		if opens(m) {
			t.Errorf("%s: the next one ran", name)
		}
		for _, end := range []tea.KeyPressMsg{kEnter, {Code: tea.KeyEscape}} {
			if !opens(mustUpdate(t, m, end)) {
				t.Errorf("%s: no key runs after %s", name, end)
			}
		}
		if now = now.Add(strayPause); !opens(m) {
			t.Errorf("%s: no key runs after a pause", name)
		}
	}
	// A press of the mouse ends the wait: the user has seen what is on show.
	for _, button := range []tea.MouseButton{tea.MouseLeft, tea.MouseRight} {
		m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "6", "/", "w")
		b := testBackend(m)
		b.Apps = b.Apps[1:]
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if !m.now().Before(m.strayUntil) {
			t.Fatal("no wait to end")
		}
		h := hitOf(t, m, "app:shop")
		m = mustUpdate(t, m, tea.MouseClickMsg(tea.Mouse{Button: button, X: h.x + 1, Y: h.y}))
		if m = pressKeys(t, m, "?"); m.activeOverlay() != ovKeymap {
			t.Errorf("button %v: the key after it does nothing", button)
		}
	}
	// The user's own way out leaves no wait.
	m := mustClickHit(t, pressKeys(t, containerPage(t, 120, 32), "/", "w"), "view:docker")
	if m = pressKeys(t, m, "?"); m.activeOverlay() != ovKeymap {
		t.Error("? after a click on Docker does nothing")
	}
}

// TestLogCleanedWhenItLands: the lines a read brings are cleaned once, in a copy: the
// backend's own stay as they are. Both logs draw the clean ones.
func TestLogCleanedWhenItLands(t *testing.T) {
	raw := func() []model.LogLine {
		return []model.LogLine{{Text: "\x1b[31mre\x07d\x1b[0m"}, {Text: "a\nb\tc"}, {Text: "plain é"}}
	}
	want := []model.LogLine{{Text: "red"}, {Text: "ab c"}, {Text: "plain é"}}
	m, lines := containerPage(t, 120, 32), raw()
	m = mustUpdate(t, m, ctrLogsMsg{seq: m.ctrSeq, app: m.ctrApp, container: m.ctrName, lines: lines})
	if !slices.Equal(m.ctrLogs, want) || !slices.Equal(lines, raw()) {
		t.Errorf("the page's log: %q, the backend's %q", m.ctrLogs, lines)
	}
	d := dockGoto(t, pressKeys(t, goldenModel(t, 310, 87), "d"), "shop-web-1")
	d = mustUpdate(t, d, dockLogsMsg{key: d.dock.ctr.key, lines: lines})
	if !slices.Equal(d.dock.ctr.logs, want) || !slices.Equal(lines, raw()) {
		t.Errorf("the Docker view's log: %q, the backend's %q", d.dock.ctr.logs, lines)
	}
}

// TestLogSearchedOncePerRead: frames and keys share the matches of a query; another
// query, or another read of as many lines, has its own.
func TestLogSearchedOncePerRead(t *testing.T) {
	m := pressKeys(t, containerPage(t, 120, 32), "/", "1", "4", "enter")
	hits := m.logMatches()
	if len(hits) == 0 {
		t.Fatal("no match")
	}
	_ = m.View()
	if again := m.logMatches(); &again[0] != &hits[0] {
		t.Error("the same lines were searched again")
	}
	other := m
	if other.ctrQuery = "web 007"; len(other.logMatches()) == len(hits) {
		t.Errorf("another query has the same %d matches", len(hits))
	}
	m = pressKeys(t, m, "L")
	lines := make([]model.LogLine, len(m.ctrLogs))
	lines[2].Text = "The 14th"
	m = mustUpdate(t, m, ctrLogsMsg{seq: m.ctrSeq, app: m.ctrApp, container: m.ctrName, lines: lines})
	if got := m.logMatches(); !slices.Equal(got, []int{2}) {
		t.Errorf("matches of the next read: %v, want line 2", got)
	}
}

// TestLogLineCut: a long line is cut before it is drawn, and its panel shows what it
// would of the whole one: also with wide and combined characters, and with a match
// that runs out of view.
func TestLogLineCut(t *testing.T) {
	for in, want := range map[string]string{"abcdef": "abc", "abc": "abc", "": "", "日本ab語cde": "日本ab語c", "e\u0301e\u0301xyz": "e\u0301e\u0301x"} {
		if got := cutLine(in, 3); got != want {
			t.Errorf("cutLine(%q, 3) = %q, want %q", in, got, want)
		}
	}
	rl := r("macchiato")
	for name, part := range map[string]string{"plain": `{"Level":"info"},`, "wide": "日本 level ", "combined": "e\u0301 level "} {
		ln := model.LogLine{Time: goldenNow, Text: strings.Repeat(part, 300)}
		if got := len(logLine(rl, ln, "", false, 80)); got > 1000 {
			t.Errorf("%s: %d bytes drawn for 80 cells", name, got)
		}
		for _, q := range []string{"", "level", strings.ToLower(strings.Repeat(part, 20))} {
			for w := 20; w <= 80; w++ {
				got, want := fit(logLine(rl, ln, q, false, w), w), fit(logLine(rl, ln, q, false, len(ln.Text)), w)
				// After the … only colours with no text in them follow.
				seen, _, _ := strings.Cut(got, "…")
				if whole, _, ok := strings.Cut(want, "…"); !ok || seen != whole || stripANSI(got) != stripANSI(want) {
					t.Fatalf("%s, %d cells, search %.10q: %q, want %q", name, w, q, got, want)
				}
			}
		}
	}
}
