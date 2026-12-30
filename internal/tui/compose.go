package tui

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The app's compose file, on its page or the Compose tab: rendered (interpolated, secrets
// masked by the backend) or raw (v), with a line gutter, ▌ beside what
// the sync changes and a plain substring search; the tab has a cursor line too. The file is read through the
// backend from tea commands (composeSync), never from a view.

// composeMsg is a compose read's reply; only the newest read (seq) lands.
type composeMsg struct {
	seq  int
	app  string
	key  string
	view model.ComposeView
	err  error
}

// composeRestMsg: the selection has rested on an app for a tick (restCompose).
type composeRestMsg struct{ seq int }

// inCompose reports whether the compose file is on screen: the Compose tab, or an
// app's page that has it.
func inCompose(m Model) bool { return composeTab(m) || m.composeOnPage() }

// composeTab reports whether the Compose tab is on screen.
func composeTab(m Model) bool {
	return m.tab == tabCompose && !m.dashboardShown()
}

// composeKeyOf names the app state a compose read belongs to: a new pass
// (LastSync) or a changed diff asks for a new read.
func composeKeyOf(st *model.AppStatus) string {
	n := 0
	if st.Diff != nil {
		n = len(st.Diff.Items)
	}
	return fmt.Sprintf("%s|%d|%s|%d", st.App, st.LastSync.UnixNano(), st.Sync, n)
}

// composeSync runs after every update: with the file shown, a new app or app
// state starts a read. One read runs at a time; one asked for meanwhile runs when
// it lands. While APPS has the focus a page's file is read once the selection has
// rested on the app, so that going down the list does not read every app's.
func (m *Model) composeSync() tea.Cmd {
	if !inCompose(*m) || m.docker {
		m.cmpRest = ""
		return nil
	}
	st := m.currentApp()
	if st == nil {
		m.cmpRest = ""
		return nil
	}
	if st.App != m.cmpApp {
		m.cmpQuery, m.cmpSearching = "", false // it was the other app's
		if _, tab := m.pagePlace(); m.composeOnPage() && m.focus != focusMain && tab != tabCompose {
			if m.cmpRest != st.App {
				return m.restCompose(st.App)
			}
			if !m.cmpRested {
				return nil
			}
		}
	}
	m.cmpRest = ""
	key := composeKeyOf(st)
	if key == m.cmpKey {
		return nil
	}
	if st.App != m.cmpApp {
		m.cmpApp, m.cmpLoaded, m.cmpView, m.cmpErr = st.App, false, model.ComposeView{}, ""
		m.cmpCur, m.cmpQuery, m.cmpSearching = 0, "", false
	}
	m.cmpKey = key
	if m.cmpBusy {
		m.cmpDirty = true
		return nil
	}
	return m.requestCompose()
}

// restCompose starts the wait for the selection to rest on app.
func (m *Model) restCompose(app string) tea.Cmd {
	m.cmpRestSeq++
	m.cmpRest, m.cmpRested = app, false
	seq := m.cmpRestSeq
	return tea.Tick(tickEvery, func(time.Time) tea.Msg { return composeRestMsg{seq} })
}

func (m *Model) requestCompose() tea.Cmd {
	m.cmpSeq++
	m.cmpBusy, m.cmpDirty = true, false
	backend, ctx := m.backend, m.ctx
	app, key, seq := m.cmpApp, m.cmpKey, m.cmpSeq
	return func() tea.Msg {
		v, err := backend.Compose(ctx, app)
		return composeMsg{seq: seq, app: app, key: key, view: v, err: err}
	}
}

// composeLanded applies the newest read's reply for the shown app; a read
// asked for meanwhile starts now, or when the file is on show again.
func (m *Model) composeLanded(msg composeMsg) tea.Cmd {
	if msg.seq != m.cmpSeq {
		return nil
	}
	m.cmpBusy = false
	if msg.app == m.cmpApp {
		m.cmpLoaded = true
		if msg.err != nil {
			m.cmpErr = wireErr(msg.err)
		} else {
			m.cmpErr, m.cmpView = "", scrubCompose(msg.view)
		}
	}
	if m.cmpDirty || msg.key != m.cmpKey {
		m.cmpDirty = false
		if inCompose(*m) && !m.docker {
			return m.requestCompose()
		}
		m.cmpKey = "" // not read: composeSync asks again
	}
	return nil
}

// scrubCompose strips control and format characters from the served text,
// so a compose file cannot style the screen.
func scrubCompose(v model.ComposeView) model.ComposeView {
	clean := func(s string) string {
		lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
		for i, l := range lines {
			lines[i] = logText(l)
		}
		return strings.Join(lines, "\n")
	}
	v.Path, v.Raw, v.Rendered, v.Err = logText(v.Path), clean(v.Raw), clean(v.Rendered), logText(v.Err)
	return v
}

// composeText is the shown file's lines ("" text = none).
func (m Model) composeText() []string {
	if st := m.currentApp(); st == nil || st.App != m.cmpApp {
		return nil // the file of the app shown before
	}
	s := m.cmpView.Rendered
	if m.cmpRaw {
		s = m.cmpView.Raw
	}
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// composeMarks maps the rendered lines (1-based) to their marks; the raw
// view has none.
func (m Model) composeMarks() map[int][]model.ComposeMark {
	if m.cmpRaw {
		return nil
	}
	out := map[int][]model.ComposeMark{}
	for _, mk := range m.cmpView.Marks {
		out[mk.Line] = append(out[mk.Line], mk)
	}
	return out
}

// composeCursor is the cursor line (0-based), clamped to the file.
func (m Model) composeCursor() int {
	return clamp(m.cmpCur, 0, max(0, len(m.composeText())-1))
}

// composeHead is the lines of the Compose tab above the file.
func (m Model) composeHead() int {
	return len(m.composeBody(m.currentApp(), m.bodyWidth()).head)
}

// moveCompose moves the cursor to line i (clamped) and scrolls it into view.
func (m *Model) moveCompose(i int) {
	n := len(m.composeText())
	m.cmpCur = clamp(i, 0, max(0, n-1))
	if m.composeOnPage() {
		p, off, bodyH := m.pageWindow()
		off = scrollFit(rowInWindow(off, len(p.body.head)+m.cmpCur, bodyH), p.body.len(), bodyH)
		m.pinPage(p, off, bodyH)
		m.setPage(p, off, -1)
		m.pageTab = tabCompose
		return
	}
	bodyH := m.bodyRows(m.middleHeight())
	total := m.mainBodyLen(m.currentApp(), m.bodyWidth())
	off := rowInWindow(m.bodyOffset(bodyH), m.composeHead()+m.cmpCur, bodyH)
	m.mainOff, m.mainScope = scrollFit(off, total, bodyH), m.mainScopeKey()
}

// showCompose scrolls the page to COMPOSE when that is below the window.
func (m *Model) showCompose() {
	if !m.composeOnPage() {
		return
	}
	if p, off, bodyH := m.pageWindow(); p.lineOf(pagePos{sec: secCompose}) >= off+bodyH {
		m.goSection(tabCompose)
	}
}

// toggleComposeRaw switches rendered/raw; the cursor stays on its line
// number and the search re-runs on the new text.
func (m *Model) toggleComposeRaw() {
	m.cmpRaw = !m.cmpRaw
	if m.composeOnPage() {
		m.cmpCur = m.composeCursor()
		m.showCompose()
		return
	}
	m.moveCompose(m.cmpCur)
}

// composeMatches are the lines (0-based) holding the query, case-insensitive.
func (m Model) composeMatches() []int {
	if m.cmpQuery == "" {
		return nil
	}
	q := strings.ToLower(m.cmpQuery)
	var out []int
	for i, l := range m.composeText() {
		if strings.Contains(strings.ToLower(l), q) {
			out = append(out, i)
		}
	}
	return out
}

// searchCompose moves to the next (d=1) or previous (d=-1) match from the
// cursor, wrapping; from includes the cursor line itself.
func (m *Model) searchCompose(d int, from bool) {
	hits := m.composeMatches()
	if len(hits) == 0 {
		return
	}
	m.moveCompose(nextMatch(hits, m.composeCursor(), d, from))
}

// nextMatch is the match after cur (d = 1) or before it (d = -1), wrapping; from
// lets it be cur itself. hits, in order, are not empty.
func nextMatch(hits []int, cur, d int, from bool) int {
	if d > 0 {
		for _, h := range hits {
			if h > cur || from && h == cur {
				return h
			}
		}
		return hits[0]
	}
	for i := len(hits) - 1; i >= 0; i-- {
		if hits[i] < cur {
			return hits[i]
		}
	}
	return hits[len(hits)-1]
}

// startComposeSearch opens the search prompt with an empty query. On a page it
// starts at the file's first line on show.
func (m *Model) startComposeSearch() {
	if m.composeOnPage() {
		m.showCompose()
		p, off, _ := m.pageWindow()
		m.cmpCur = clamp(off-len(p.body.head), 0, max(0, len(m.composeText())-1))
	}
	m.cmpSearching, m.cmpQuery = true, ""
}

// handleSearchKey edits the search prompt on show, the compose file's, the log's or the
// Docker view's:
// text narrows live, enter keeps the query (n/N step), esc drops it.
func (m Model) handleSearchKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	query, typing := &m.cmpQuery, &m.cmpSearching
	if m.docker {
		query, typing = &m.dock.query, &m.dock.typing
	} else if inContainer(m) {
		query, typing = &m.ctrQuery, &m.ctrSearching
	}
	switch key := msg.String(); key {
	case "esc":
		*typing, *query = false, ""
	case "enter":
		*typing = false
	case "backspace":
		if q := *query; q != "" {
			_, size := utf8.DecodeLastRuneInString(q)
			*query = q[:len(q)-size]
		}
	default:
		m.typeSearch(logText(msg.Text))
	}
	return m, nil
}

// typeSearch adds text to the search being typed and goes to the first match.
func (m *Model) typeSearch(text string) {
	switch {
	case text == "":
	case m.docker:
		m.dock.query += text
	case inContainer(*m):
		m.ctrQuery += text
		m.searchLogs(1, true)
	default:
		m.cmpQuery += text
		m.searchCompose(1, true)
	}
}

// composeEnter opens the Diff tab, from the Compose tab, at the service of a marked cursor line.
func (m *Model) composeEnter() {
	marks := m.composeMarks()[m.composeCursor()+1]
	if len(marks) == 0 {
		return
	}
	m.showTab(tabDiff)
	m.diffScrollTo(marks[0].Service)
}

// diffScrollTo scrolls the Diff tab to the first row of the service's change.
func (m *Model) diffScrollTo(service string) {
	st := m.currentApp()
	if st == nil || st.Diff == nil {
		return
	}
	target := ""
	for _, it := range st.Diff.Items {
		if it.Service == service {
			target = changeTarget(it)
			break
		}
	}
	if target == "" {
		return
	}
	w := m.bodyWidth()
	lines := m.diffLines(st, w)
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(ansi.Strip(l)), target) {
			bodyH := m.bodyRows(m.middleHeight())
			m.mainOff, m.mainScope = scrollFit(i, len(lines), bodyH), m.mainScopeKey()
			return
		}
	}
}

// composeTitle is the line above the file: COMPOSE, the search, the path, and the
// keys of the file.
func (m Model) composeTitle(path string) string {
	rl := r(m.opts.Theme)
	which, other := "rendered", "raw"
	if m.cmpRaw {
		which, other = other, which
	}
	if path == "" {
		path = "compose file"
	}
	out := lipgloss.NewStyle().Bold(true).Foreground(rl.Soft).Render("COMPOSE") + "  "
	if q := m.searchText(); q != "" {
		out += q + "  "
	}
	out += m.hint(path + " · " + which + " · ")
	if len(m.composeText()) > 0 && len(m.composeMarks()) > 0 {
		out += lipgloss.NewStyle().Foreground(rl.Warn).Render("▌") + m.hint(" marks what the sync changes · ")
	}
	return out + m.hint("v "+other+" · / search")
}

// searchText is the search of the compose file being typed or kept and how many lines
// match, "" with none.
func (m Model) searchText() string {
	return m.searchLabel(m.cmpQuery, m.cmpSearching, len(m.composeMatches()))
}

// logSearchText is searchText for the log of the container's page.
func (m Model) logSearchText() string {
	return m.searchLabel(m.ctrQuery, m.ctrSearching, len(m.logMatches()))
}

func (m Model) searchLabel(query string, typing bool, n int) string {
	if !typing && query == "" {
		return ""
	}
	q := "/" + query
	if typing {
		q += "▏"
	}
	count := fmt.Sprintf(" %d match", n)
	if n != 1 {
		count += "es"
	}
	return lipgloss.NewStyle().Foreground(r(m.opts.Theme).Accent).Render(q) + m.hint(count)
}

// composeBody is the compose file as a lazyBody: the title and a blank line, then
// one highlighted item per file line.
func (m Model) composeBody(st *model.AppStatus, w int) lazyBody {
	if st == nil {
		return lazyBody{head: []string{m.hint(m.noAppText())}}
	}
	rl := r(m.opts.Theme)
	if info, ok := m.draftInfo(st.App); ok && info.Seals == 0 && !info.HandedOver {
		// The daemon reads a draft's file from its last seal, and answers with a file error.
		return lazyBody{head: []string{m.composeTitle(""), "", m.hint("not sealed yet: S seals the draft, then its file shows here")}}
	}
	if st.App != m.cmpApp || !m.cmpLoaded {
		return lazyBody{head: []string{m.composeTitle(""), "", m.hint("loading compose file…")}}
	}
	lines := []string{m.composeTitle(m.cmpView.Path), ""}
	bad := func(text string) {
		for _, ln := range wrapWords(text, max(1, w)) {
			lines = append(lines, lipgloss.NewStyle().Foreground(rl.Danger).Render(ln))
		}
	}
	if m.cmpErr != "" {
		bad("compose unavailable: " + m.cmpErr)
	}
	if !m.cmpRaw && m.cmpView.Err != "" {
		bad("render failed: " + m.cmpView.Err)
		lines = append(lines, m.hint("v shows the raw file"))
	}
	text := m.composeText()
	if len(text) == 0 {
		if m.cmpErr == "" && (m.cmpRaw || m.cmpView.Err == "") {
			lines = append(lines, m.hint("empty file"))
		}
		return lazyBody{head: lines}
	}
	marks := m.composeMarks()
	numW := max(3, len(strconv.Itoa(len(text))))
	cur := m.composeCursor()
	q := strings.ToLower(m.cmpQuery)
	focused := m.focus == focusMain && (m.tab == tabCompose || m.cmpQuery != "") // a page has no cursor line of its own
	return lazyBody{head: lines, n: len(text), item: func(i int) string {
		num := lipgloss.NewStyle().Foreground(rl.Dim)
		if i == cur && focused {
			num = lipgloss.NewStyle().Foreground(rl.Accent).Bold(true)
		}
		mark := " "
		if len(marks[i+1]) > 0 {
			mark = lipgloss.NewStyle().Foreground(rl.Warn).Render("▌")
		}
		return num.Render(fmt.Sprintf("%*d", numW, i+1)) + " " + mark + " " + m.yamlLine(text[i], q)
	}}
}

// yaml highlight roles.
const (
	yText = iota
	yKey
	yKey2
	yDim
	yScalar
	ySecret
	ySoft
)

// yamlLine highlights one YAML line with theme roles: top-level keys Accent,
// nested keys Info, strings Text, numbers and booleans Warn, comments Dim,
// "***" Danger; search matches (lower-case q) are drawn on Warn.
func (m Model) yamlLine(line, q string) string {
	rl := r(m.opts.Theme)
	rs := []rune(line)
	roles := make([]int, len(rs))
	// Comment: a '#' at the start or after a blank, outside quotes.
	end := len(rs)
	var quote rune
scan:
	for i, c := range rs {
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || rs[i-1] == ' '):
			end = i
			break scan
		}
	}
	for i := end; i < len(rs); i++ {
		roles[i] = yDim
	}
	body := rs[:end]
	i := 0
	for i < len(body) && body[i] == ' ' {
		i++
	}
	indent := i
	for i+1 < len(body) && body[i] == '-' && body[i+1] == ' ' {
		roles[i] = ySoft
		i += 2
	}
	// key: a plain run up to ": " or a final ':'.
	val := i
	if body := string(body[i:]); !strings.HasPrefix(body, "\"") && !strings.HasPrefix(body, "'") {
		if k := strings.Index(body+" ", ": "); k > 0 && !strings.ContainsAny(body[:k], "{[") {
			kr := utf8.RuneCountInString(body[:k])
			role := yKey2
			if indent == 0 {
				role = yKey
			}
			for j := i; j < i+kr; j++ {
				roles[j] = role
			}
			roles[i+kr] = yDim
			val = i + kr + 1
		}
	}
	v := strings.TrimSpace(string(rs[val:end]))
	if isYAMLScalar(v) {
		for j := val; j < end; j++ {
			roles[j] = yScalar
		}
	}
	for j := val; j+3 <= end; j++ {
		if string(rs[j:j+3]) == "***" {
			roles[j], roles[j+1], roles[j+2] = ySecret, ySecret, ySecret
		}
	}
	match := make([]bool, len(rs))
	if q != "" {
		lower := []rune(strings.ToLower(line))
		qr := []rune(q)
		if len(lower) == len(rs) {
			for j := 0; j+len(qr) <= len(lower); j++ {
				if string(lower[j:j+len(qr)]) == q {
					for k := j; k < j+len(qr); k++ {
						match[k] = true
					}
				}
			}
		}
	}
	colors := map[int]color.Color{yText: rl.Text, yKey: rl.Accent, yKey2: rl.Info, yDim: rl.Dim,
		yScalar: rl.Warn, ySecret: rl.Danger, ySoft: rl.Soft}
	var b strings.Builder
	for s := 0; s < len(rs); {
		e := s
		for e < len(rs) && roles[e] == roles[s] && match[e] == match[s] {
			e++
		}
		st := lipgloss.NewStyle().Foreground(colors[roles[s]])
		if roles[s] == ySecret {
			st = st.Bold(true)
		}
		if match[s] {
			st = lipgloss.NewStyle().Background(rl.Warn).Foreground(rl.Bg)
		}
		b.WriteString(st.Render(string(rs[s:e])))
		s = e
	}
	return b.String()
}

// isYAMLScalar reports a plain number, boolean or null.
func isYAMLScalar(v string) bool {
	switch strings.ToLower(v) {
	case "true", "false", "yes", "no", "on", "off", "null", "~":
		return true
	case "":
		return false
	}
	_, err := strconv.ParseFloat(v, 64)
	return err == nil
}
