package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// A draft's page is an app's page (apppage.go) with sections of its own: CLASHES, what
// changed since the last seal with its diff, FILES and SEALS. The changes, the files and
// the seals come with the draft's detail, which the tick reads; the diff and the clashes
// are a seal preview, read only when it may have changed (draftDiffSync).

// Rows of the page: file:<path> and seal:<hash>.
const (
	draftFileRow = "file:"
	draftSealRow = "seal:"
)

// draftDiffMsg is the seal preview read for a draft's page.
type draftDiffMsg struct {
	name string
	pv   model.SealPreview
	err  error
}

// draftSection is a section of a draft's page; its parts and rows count lines from its own
// first one.
type draftSection struct {
	sec   pageSec
	lines []string
	parts []bodyPart
	rows  []pageRow
}

// ---- reads ---------------------------------------------------------------

// draftShown is the draft whose page is on the screen, "" for none. A dialog may be over it.
func (m Model) draftShown() string {
	if m.docker || !m.pageShown() || m.narrow() && m.focus != focusMain {
		return ""
	}
	if app := m.currentApp().App; m.isDraft(app) {
		return app
	}
	return ""
}

// draftWrote notes that this TUI changed a draft's folder: its detail and its diff are due.
func (m *Model) draftWrote(name string) {
	if st := m.drafts[name]; st != nil {
		st.diffDue = true
	}
	m.invalidateDraft(name)
}

// draftDiffKey is what a diff was read for: the last seal, the changed files, and all
// files with their sizes. The server lists no change also when it cannot read the folder,
// so the files say that something is other.
func draftDiffKey(det model.DraftDetail) string {
	var b strings.Builder
	if len(det.Seals) > 0 {
		b.WriteString(det.Seals[0].Hash)
	}
	for _, c := range det.Pending {
		b.WriteString("\x00" + c.Kind + "\x00" + c.Path)
	}
	b.WriteString("\x00")
	for _, f := range det.Files {
		b.WriteString("\x00" + f.Path + "\x00" + strconv.FormatInt(f.Size, 10))
	}
	return b.String()
}

// draftDiffEvery is how old the diff on show may get, and how long a failed read waits for
// the next try: an edit that keeps the size of a changed file shows in nothing else.
const draftDiffEvery = 60 * time.Second

// draftDiffSync runs after every update: it reads the diff of the draft whose page came on
// show, and again when its files, its changes or its last seal are others, when this TUI
// wrote to it, and every draftDiffEvery. The server reads the folder and asks Docker for
// it, so not every tick does. It waits for a fresh
// detail, and one read is out at a time. An app owns a handed-over draft: nothing seals it.
func (m *Model) draftDiffSync() tea.Cmd {
	name := m.draftShown()
	came := name != m.draftSeen
	m.draftSeen = name
	if name == "" {
		return nil
	}
	st := m.draftState(name)
	st.diffDue = st.diffDue || came
	if info, _ := m.draftInfo(name); info.HandedOver {
		return nil
	}
	if m.draftDiffBusy || m.tooSmall() || m.activeOverlay() != ovNone || !st.loaded || m.now().Sub(st.at) >= draftStale {
		return nil
	}
	key := draftDiffKey(st.det)
	if !st.diffDue && key == st.diffKey && m.now().Sub(st.diffTried) < draftDiffEvery {
		return nil
	}
	st.diffDue, st.diffKey, m.draftDiffBusy = false, key, true
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		pv, err := backend.SealPreview(ctx, name)
		return draftDiffMsg{name: name, pv: pv, err: err}
	}
}

// draftDiffLanded keeps a diff that was read. One that failed leaves the last good one.
func (m *Model) draftDiffLanded(msg draftDiffMsg) {
	m.draftDiffBusy = false
	st := m.drafts[msg.name]
	if st == nil {
		return // the draft left meanwhile
	}
	if msg.err != nil {
		st.diffErr, st.diffTried = wireErr(msg.err), m.now()
		return
	}
	st.setDiff(msg.pv, m.now())
}

// changesKnown reports whether the list of changes says what changed. An empty one does so
// only with a good diff read for the state on show, and unread is then whether the
// server could not read the folder.
func (st *draftState) changesKnown() (known, unread bool) {
	if !st.loaded || len(st.det.Pending) > 0 {
		return st.loaded, false
	}
	if st.err != "" || st.diffErr != "" || !st.diffCurrent() {
		return false, false
	}
	if st.pv.Error != "" && st.pv.Changes == nil {
		return false, true
	}
	return len(st.pv.Changes) == 0, false
}

// diffCurrent reports whether pv was read for the state on show.
func (st *draftState) diffCurrent() bool {
	return st.diffRead && !st.diffDue && st.pvKey == draftDiffKey(st.det)
}

// ---- files and seals -----------------------------------------------------

// draftFile is a row of FILES.
type draftFile struct {
	path, kind string // kind is the change since the last seal, "" for none
	size       int64
}

// files are the files of the folder, then the ones removed since the last seal.
func (st *draftState) files() []draftFile {
	kinds := make(map[string]string, len(st.det.Pending))
	for _, c := range st.det.Pending {
		kinds[c.Path] = c.Kind
	}
	var out []draftFile
	for _, f := range st.det.Files {
		if f.Dir {
			continue
		}
		out = append(out, draftFile{f.Path, kinds[f.Path], f.Size})
		delete(kinds, f.Path)
	}
	for _, c := range st.det.Pending {
		if kinds[c.Path] == "removed" {
			out = append(out, draftFile{path: c.Path, kind: "removed"})
		}
	}
	return out
}

// draftRowIDs are the ids of the rows of a draft's page, top to bottom.
func (m Model) draftRowIDs(app string) []string {
	st := m.drafts[app]
	if st == nil || !st.loaded || !m.isDraft(app) {
		return nil
	}
	var ids []string
	for _, f := range st.files() {
		ids = append(ids, draftFileRow+f.path)
	}
	for _, s := range st.det.Seals {
		ids = append(ids, draftSealRow+s.Hash)
	}
	return ids
}

// draftRowPicked is the file or the seal (kind) under the cursor of draft name's page, ""
// when the cursor is on another row, or out of sight.
func (m Model) draftRowPicked(name, kind string) string {
	if m.draftShown() != name || m.focus != focusMain {
		return ""
	}
	id, ok := strings.CutPrefix(m.pageRowShown(), kind)
	if !ok {
		return ""
	}
	return id
}

// ---- drawing -------------------------------------------------------------

// draftStatusItems are the items of the page's first line: those of an app (items), with
// what sealing waits for.
func (m Model) draftStatusItems(st *model.AppStatus, info model.DraftInfo, items []string, sty ovStyles) []string {
	d := m.draftKnown(info.Name)
	warn := func(s string) string { return sty.warn.Bold(true).Render(m.icons.Warn + " " + s) }
	var seal string
	known, unread := d.changesKnown()
	switch n := len(d.det.Pending); {
	case info.HandedOver:
		seal = sty.dim.Render("read-only")
	case unread:
		seal = warn("cannot be sealed")
	case info.Seals == 0:
		seal = warn("not sealed yet")
	case !known && (d.err != "" || d.diffErr != ""):
		seal = sty.dim.Render("changes not known")
	case !d.loaded:
		seal = sty.dim.Render("reading the draft…")
	case !known:
		seal = sty.dim.Render("checking what changed…")
	case n > 0:
		seal = warn(plural(n, "file") + " changed since the last seal")
	default:
		seal = sty.ok.Bold(true).Render(m.icons.Check + " sealed, nothing changed")
	}
	down := m.hostKeyDown(st.Host)
	busy := m.appBusy(st.App) && !down
	if len(st.Live) > 0 && !info.HandedOver && !busy {
		if text := d.runsSeal(st, info); text != "" {
			items[2] += sty.dim.Render(", " + text)
		}
	}
	// A state that asks for nothing gives its place to the seal's.
	calm := st.Sync == model.SyncSynced && countPending(st) == 0 || unchecked(st) && info.Seals == 0
	if calm && !down && !busy && !st.Paused {
		items[0] = seal
		return items
	}
	return slices.Insert(items, 1, seal)
}

// runsSeal says how what runs stands to the last seal, "" when the data does not tell. The
// status names the seal that the last check loaded, or after a failed one the last seal
// that was in sync.
func (st *draftState) runsSeal(app *model.AppStatus, info model.DraftInfo) string {
	if len(st.det.Seals) == 0 || app.Revision == "" || !st.det.Info.LastSeal.Equal(info.LastSeal) {
		return ""
	}
	switch {
	case app.Sync == model.SyncError: // it may have got as far as the containers
	case app.Revision != st.det.Seals[0].Hash:
		return "the last seal is not deployed yet"
	case app.Sync == model.SyncSynced && countPending(app) == 0:
		return "from the last seal"
	}
	return ""
}

// draftKnown is what was read of a draft: a view makes no state.
func (m Model) draftKnown(name string) *draftState {
	if st := m.drafts[name]; st != nil {
		return st
	}
	return &draftState{}
}

// draftFacts are the facts of a draft, in two columns where they fit.
func (m Model) draftFacts(st *model.AppStatus, info model.DraftInfo, sty ovStyles, w int) []string {
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	left := []fact{{"folder", text.Render(visible(info.Folder))}}
	if f := info.From; f != nil {
		from := visible(m.label(f.App))
		if app, ok := m.statusOf(f.App); ok {
			from = m.hostName(app.Host) + " / " + from
		}
		if f.Revision != "" {
			from = text.Render(from) + sty.dim.Render("  at "+visible(shortHash(f.Revision)))
		}
		left = append(left, fact{"copied from", from})
	}
	published := text.Render("never")
	if p := info.Published; p != nil {
		published = text.Render(visible(p.URL)) + sty.dim.Render(" · "+visible(p.Branch)+" · "+visible(shortHash(p.Commit)))
	}
	left = append(left, fact{"published", published})
	if info.SecretEnv != "" {
		left = append(left, fact{"secret env", text.Render(visible(info.SecretEnv))})
	}
	last := text.Render("never")
	if info.Seals > 0 {
		last = text.Render(info.LastSeal.Local().Format("Jan 02 15:04") + `, "` + visible(info.LastMessage) + `"`)
	}
	auto := *st
	auto.AutoSync = info.AutoSync
	right := []fact{{"last seal", last}, {"auto-sync", autoSyncText(&auto, sty, text)}}
	switch owner := m.label(info.Name); {
	case info.Orphaned:
		right = append(right, fact{"owner", sty.warn.Render("app " + owner + " left the config · D discards the draft")})
	case info.HandedOver:
		right = append(right, fact{"owner", text.Render("now app " + owner + " · read-only")})
	}
	return factSides(left, right, sty, w)
}

// factSides is factColumns for facts whose right side may be long too: such a one takes
// the whole width, on as many lines as it needs.
func factSides(left, right []fact, sty ovStyles, w int) []string {
	for _, f := range right {
		if factW+lipgloss.Width(f.value) > w-w/2 {
			return factRows(slices.Concat(left, right), sty, w)
		}
	}
	return factColumns(left, right, sty, w)
}

// draftSections are CLASHES, CHANGED SINCE THE LAST SEAL, FILES and SEALS. sel is the
// selected row.
func (m Model) draftSections(info model.DraftInfo, sty ovStyles, sel string, w int) []draftSection {
	st := m.draftKnown(info.Name)
	var out []draftSection
	if len(st.pv.Clashes) > 0 && !info.HandedOver {
		out = append(out, m.clashSection(secClashes, st.pv.Clashes, "seal", "", sty, w))
	}
	out = append(out, m.draftChanged(st, info, sty, w))
	if st.loaded {
		out = append(out, m.draftFilesSection(st, info, sty, sel, w), m.draftSealsSection(st, info, sty, sel, w))
	}
	return out
}

// sectionNote is a section's title with its count, and a dim note after it.
func (m Model) sectionNote(title string, n int, note string) string {
	out := section(r(m.opts.Theme), title, n)
	if note != "" {
		out += m.hint("  " + note)
	}
	return out
}

// clashSection is CLASHES of a draft or a preview, the ones that block what it stops (the
// seal or the sync) first.
func (m Model) clashSection(sec pageSec, clashes []model.DraftClash, stops, note string, sty ovStyles, w int) draftSection {
	rl := r(m.opts.Theme)
	clashes = blockingFirst(clashes)
	title := section(rl, "CLASHES", len(clashes))
	note = ansi.Truncate(note, max(0, w-lipgloss.Width(title)-2), "…") // before the title is
	lines := []string{m.sectionNote("CLASHES", len(clashes), note)}
	if table := clashTable(rl, clashes, func(c model.DraftClash) (string, lipgloss.Style) {
		_, style := clashTone(rl, c, stops)
		if c.Blocking {
			return "blocks", style.Bold(true)
		}
		return "listed", style.Bold(true)
	}, w); table != nil && w >= clashTableW {
		head := []string{table[0], lipgloss.NewStyle().Foreground(rl.Border).Render(strings.Repeat("─", w))}
		return draftSection{sec: sec, lines: slices.Concat(lines, head, table[1:])}
	}
	lines = append(lines, make([]string, m.titleGap())...)
	for _, c := range clashes {
		label, style := clashTone(rl, c, stops)
		const labelW = 17 // "blocks the seal" or "blocks the sync", and a gap
		text := wrapWords(visible(maskError(c.Message)), max(1, w-labelW))
		for i, ln := range text {
			if i > 0 {
				label = ""
			}
			lines = append(lines, col(style.Bold(true).Render(label), labelW)+sty.soft.Render(ln))
		}
	}
	return draftSection{sec: sec, lines: lines}
}

// clashTableW is the least width at which the page has the clashes in columns.
const clashTableW = 84

// clashTable is the clashes in columns of w cells: the label, what clashes, who else uses
// it and how to fix it, under their heads. A long cell goes on in the next lines, and a
// clash that has only its message (an older daemon's) has it across the columns. nil when
// no clash has more, or there is no room.
func clashTable(rl roles, clashes []model.DraftClash, label func(model.DraftClash) (string, lipgloss.Style), w int) []string {
	const gap = 2
	cells := func(c model.DraftClash) []string {
		return []string{visible(maskError(c.Subject)), visible(maskError(c.UsedBy)), orDash(visible(maskError(c.Fix)))}
	}
	parted := func(c model.DraftClash) bool { return c.Subject != "" && c.UsedBy != "" }
	heads := []string{"what", "also used by", "how to fix it"}
	labelW, what, by := 0, len(heads[0]), len(heads[1])
	any := false
	for _, c := range clashes {
		l, _ := label(c)
		labelW = max(labelW, lipgloss.Width(l))
		if parted(c) {
			any = true
			what, by = max(what, lipgloss.Width(cells(c)[0])), max(by, lipgloss.Width(cells(c)[1]))
		}
	}
	if w >= roomyW { // the drawing's columns
		labelW, what, by = max(labelW, 9), max(what, 43), max(by, 23)
	}
	what, by = min(what, w*2/5), min(by, w/4)
	widths := []int{what, by, w - labelW - what - by - 3*gap}
	if !any || widths[2] < len(heads[2]) {
		return nil
	}
	text, soft, dim := lipgloss.NewStyle().Foreground(rl.Text), lipgloss.NewStyle().Foreground(rl.Soft), lipgloss.NewStyle().Foreground(rl.Dim)
	styles := []lipgloss.Style{text, soft, soft}
	pad := strings.Repeat(" ", gap)
	line := func(lead string, cells []string) string {
		out := col(lead, labelW)
		for i, s := range cells {
			out += pad + col(s, widths[i])
		}
		return out
	}
	bold := dim.Bold(true)
	out := []string{line("", []string{bold.Render(heads[0]), bold.Render(heads[1]), bold.Render(heads[2])})}
	for _, c := range clashes {
		l, style := label(c)
		lead := style.Render(l)
		if !parted(c) {
			for _, ln := range wrapWords(visible(maskError(c.Message)), w-labelW-gap) {
				out = append(out, col(lead, labelW)+pad+soft.Render(ln))
				lead = ""
			}
			continue
		}
		var parts [3][]string
		rows := 0
		for i, s := range cells(c) {
			parts[i] = wrapWords(s, widths[i])
			rows = max(rows, len(parts[i]))
		}
		for y := range rows {
			row := make([]string, len(parts))
			for i, p := range parts {
				if y < len(p) {
					row[i] = styles[i].Render(p[y])
				}
			}
			out = append(out, line(lead, row))
			lead = ""
		}
	}
	return out
}

// clashRows is clashTable for a dialog: nil also when a clash takes more than a row.
func clashRows(rl roles, clashes []model.DraftClash, label func(model.DraftClash) (string, lipgloss.Style), w int) []string {
	if rows := clashTable(rl, clashes, label, w); len(rows) == len(clashes)+1 {
		return rows
	}
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// draftChanged is CHANGED SINCE THE LAST SEAL: each file with its diff, which is drawn as
// it comes in view. With no diff the files' names stand alone.
func (m Model) draftChanged(st *draftState, info model.DraftInfo, sty ovStyles, w int) draftSection {
	const title = "CHANGED SINCE THE LAST SEAL"
	n := len(st.det.Pending)
	known, _ := st.changesKnown()
	note := ""
	if n > 0 && !info.HandedOver {
		note = "S seals them, then s deploys"
		if n == 1 {
			note = "S seals it, then s deploys"
		}
		if info.AutoSync {
			note = strings.Replace(note, "then s deploys", "and auto-sync deploys", 1)
		}
	}
	head := lipgloss.NewStyle().Bold(true).Foreground(r(m.opts.Theme).Soft).Render(title)
	if known {
		head = m.sectionNote(title, n, note)
	}
	out := draftSection{sec: secChanged, lines: append([]string{head}, make([]string, m.titleGap())...)}
	say := func(style lipgloss.Style, text string) {
		for _, ln := range wrapWords(text, w) {
			out.lines = append(out.lines, style.Render(ln))
		}
	}
	if st.err != "" {
		why := "could not be read: " + visible(st.err)
		if st.loaded {
			why = "as of " + m.timeOrDay(st.read) + " · " + why
		}
		say(sty.danger, why)
	}
	if !st.loaded {
		if st.err == "" {
			say(sty.dim, "reading the draft…")
		}
		return out
	}
	if st.pv.Error != "" && !info.HandedOver && st.pvKey == draftDiffKey(st.det) {
		say(sty.danger, "cannot seal: "+visible(maskError(st.pv.Error)))
	}
	switch {
	case known && n == 0:
		say(sty.dim, "none")
	case info.HandedOver && n == 0:
		say(sty.dim, "not known: a draft that an app took over is not checked")
	case info.HandedOver:
	case st.diffErr != "" && st.diffRead:
		say(sty.dim, "diff as of "+m.timeOrDay(st.diffAt)+" · could not be read: "+visible(st.diffErr))
	case st.diffErr != "":
		say(sty.dim, "the diff could not be read: "+visible(st.diffErr))
	case !st.diffRead:
		say(sty.dim, "reading the diff…")
	case n == 0 && !st.diffCurrent():
		say(sty.dim, "checking what changed…")
	}
	if n == 0 {
		return out
	}
	rl := r(m.opts.Theme)
	pv := model.SealPreview{Changes: st.det.Pending, Diffs: st.pv.Diffs, Truncated: st.pv.Truncated}
	rows := st.cache.rows(pv, diffLook{w: w, indent: 4, lead: m.titleGap(), gap: m.sectionGap(), hide: true, compose: info.Path, folder: info.Folder, secretEnv: info.SecretEnv})
	out.parts = []bodyPart{{line: len(out.lines), n: len(rows), draw: func(y0, y1 int) block {
		b := block{w: w, lines: make([]string, len(rows))}
		for y := y0; y < y1; y++ {
			b.lines[y] = diffRow(rl, rows[y])
		}
		return b
	}}}
	out.lines = append(out.lines, make([]string, len(rows))...)
	return out
}

// table adds a table with a row for each id. draw gets the rows to draw, from and to.
func (s *draftSection) table(ids []string, draw func(from, to int) block) {
	at := len(s.lines)
	for i, id := range ids {
		s.rows = append(s.rows, pageRow{id: id, line: at + tableHead + i})
	}
	n := tableHead + len(ids)
	s.parts = append(s.parts, bodyPart{line: at, n: n, draw: func(y0, y1 int) block { return draw(y0-tableHead, y1-tableHead) }})
	s.lines = append(s.lines, make([]string, n)...)
}

// changeMark is a kind of change with its mark, and its colour.
func changeMark(rl roles, kind string) (string, lipgloss.Style) {
	switch kind {
	case "added":
		return "+ added", lipgloss.NewStyle().Foreground(rl.OK)
	case "removed":
		return "- removed", lipgloss.NewStyle().Foreground(rl.Danger)
	}
	return "~ changed", lipgloss.NewStyle().Foreground(rl.Warn)
}

// draftFilesSection is FILES: every file with its state and its line count.
func (m Model) draftFilesSection(st *draftState, info model.DraftInfo, sty ovStyles, sel string, w int) draftSection {
	rl := r(m.opts.Theme)
	files := st.files()
	known, _ := st.changesKnown()
	note := "e edits the selected one"
	if info.HandedOver || len(files) == 0 {
		note = ""
	}
	out := draftSection{sec: secFiles, lines: []string{m.sectionNote("FILES", len(files), note)}}
	if len(files) == 0 {
		out.lines = append(append(out.lines, make([]string, m.titleGap())...), sty.dim.Render("none"))
		return out
	}
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = draftFileRow + f.path
	}
	out.table(ids, func(from, to int) block {
		cols := []column{{head: "file", min: 59, max: max(8, w-24)}, {head: "state", min: 18}, {head: "lines", drop: 1}}
		counted := len(st.det.Lines) > 0
		if !counted { // an older daemon
			cols[2].head = "size"
		}
		rows := make([]tableRow, len(files))
		for i, f := range files {
			state, size := sty.dim.Render("sealed"), sty.soft.Render(sizeText(f.size))
			if n, ok := st.det.Lines[f.path]; ok {
				size = sty.soft.Render(strconv.Itoa(n))
			} else if counted {
				size = sty.orDash("")
			}
			switch {
			case f.kind != "":
				mark, c := changeMark(rl, f.kind)
				state = c.Render(mark)
				if f.kind == "removed" {
					size = sty.orDash("")
				}
			case len(st.det.Seals) == 0:
				state = sty.dim.Render("not sealed")
			case !known:
				state = sty.dim.Render("unknown")
			}
			rows[i] = tableRow{cells: []string{sty.bold.Render(visible(f.path)), state, size}, hit: "hp:" + ids[i],
				selected: ids[i] == sel, off: i < from || i >= to}
		}
		return m.tableBlock(ovColumns(cols, w), rows, 2, w)
	})
	return out
}

// draftSealsSection is SEALS, newest first.
func (m Model) draftSealsSection(st *draftState, info model.DraftInfo, sty ovStyles, sel string, w int) draftSection {
	seals := st.det.Seals
	note := "R goes back to one"
	if info.HandedOver || len(seals) == 0 {
		note = ""
	}
	out := draftSection{sec: secSeals, lines: []string{m.sectionNote("SEALS", len(seals), note)}}
	if len(seals) == 0 {
		out.lines = append(append(out.lines, make([]string, m.titleGap())...), sty.dim.Render("none"))
		return out
	}
	ids := make([]string, len(seals))
	for i, s := range seals {
		ids[i] = draftSealRow + s.Hash
	}
	out.table(ids, func(from, to int) block {
		cols := []column{{head: "when", min: 21}, {head: "seal", min: 11, drop: 1}, {head: "message"}}
		rows := make([]tableRow, len(seals))
		for i, s := range seals {
			rows[i] = tableRow{cells: []string{sty.soft.Render(s.Time.Local().Format("Jan 02 15:04")), sty.dim.Render(shortHash(s.Hash)),
				sty.bold.Render(visible(s.Message))}, hit: "hp:" + ids[i], selected: ids[i] == sel, off: i < from || i >= to}
		}
		return m.tableBlock(ovColumns(cols, w), rows, 2, w)
	})
	return out
}

// draftEntrySection is the apps: entry of a published draft, the last of its sections.
func (m Model) draftEntrySection(info model.DraftInfo, sty ovStyles) []draftSection {
	entry := m.draftKnown(info.Name).det.Snippet
	if entry == "" {
		return nil
	}
	title := lipgloss.NewStyle().Bold(true).Foreground(r(m.opts.Theme).Soft).Render("APPS ENTRY")
	lines := append([]string{title + m.hint("  the app to paste into config.yaml")}, make([]string, m.titleGap())...)
	for _, ln := range strings.Split(strings.TrimRight(entry, "\n"), "\n") {
		lines = append(lines, sty.soft.Render(visible(ln)))
	}
	return []draftSection{{sec: secEntry, lines: lines}}
}

// sealNext says what sealing n files of a draft does, and what comes after it.
func (m Model) sealNext(info model.DraftInfo, n int) string {
	after := "Auto-sync is off, so s deploys it."
	if info.AutoSync {
		after = "Auto-sync is on, so it then deploys by itself."
	}
	what, it := strconv.Itoa(n)+" files change", "them"
	if n == 1 {
		what, it = "1 file changes", "it"
	}
	return what + " on " + m.hostName(info.Host) + ". Sealing keeps " + it + " as a version. " + after
}
