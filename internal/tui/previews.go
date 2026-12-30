package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// Branch previews (previews.go, draftmodal.go): another branch of a config
// app's repo, run beside the app. The sidebar lists each under its app as
// "preview of APP @ BRANCH" with the time left. Its page is an app's
// (apppage.go) with its own status line, facts and clashes. W makes one from the
// selected app, E changes its expiry and D discards it. Syncing is the app's sync key: a blocking clash
// refuses it, and the clash list says why.

// The create form's fields, in tab order.
const (
	pvBranch = iota
	pvName
	pvHost
	pvExpiry
	pvSecret
	pvFields
)

// previewExpiries are the expiries the form cycles through ("" is none).
var previewExpiries = []string{"", "24h", "7d"}

// previewCreatedMsg is a preview create that ended: the preview, or its refusal.
type previewCreatedMsg struct {
	op   int
	info model.PreviewInfo
	err  error
}

// previewInfo is the snapshot's entry of preview name.
func (m Model) previewInfo(name string) (model.PreviewInfo, bool) {
	for _, p := range m.snap.Previews {
		if p.Name == name {
			return p, true
		}
	}
	return model.PreviewInfo{}, false
}

// isPreview reports whether app is a branch preview (its status is an app's).
func (m Model) isPreview(app string) bool {
	_, ok := m.previewInfo(app)
	return ok
}

// selectedPreview is the preview the sidebar cursor is on ("" for none).
func (m Model) selectedPreview() string {
	if r := m.rowAt(m.clampedCursor()); r != nil && r.kind == rowPreview {
		return r.app
	}
	return ""
}

// inPreview is the enabled test of the preview keys: a preview is selected.
func inPreview(m Model) bool { return m.selectedPreview() != "" && !m.sidebarHidden() }

// sourceShown reports whether the row of app is in the sidebar, under some
// host in scope.
func (m Model) sourceShown(app string) bool {
	for _, pill := range m.snap.Hosts {
		if !m.inScope(pill.Name) {
			continue
		}
		for _, st := range m.hostApps(pill.Name) {
			if st.App == app {
				return true
			}
		}
	}
	return false
}

// previewRowsOf are the preview rows listed under the app row of app.
func (m Model) previewRowsOf(host, app string) []sideRow {
	var rows []sideRow
	for _, p := range m.snap.Previews {
		if p.App == app {
			rows = append(rows, sideRow{kind: rowPreview, host: host, app: p.Name})
		}
	}
	return rows
}

// orphanPreviewRows are the preview rows of host whose app row is shown
// nowhere: the app left the config or is filtered out.
func (m Model) orphanPreviewRows(host string) []sideRow {
	var rows []sideRow
	for _, p := range m.snap.Previews {
		if p.Host == host && !m.sourceShown(p.App) {
			rows = append(rows, sideRow{kind: rowPreview, host: host, app: p.Name})
		}
	}
	return rows
}

// previewLeft is a preview's expiry as the sidebar and detail show it: "no
// expiry", "2d left", "5h left", "40m left" or "expired".
func previewLeft(p model.PreviewInfo, now time.Time) string {
	if p.ExpiresAt.IsZero() {
		return "no expiry"
	}
	d := p.ExpiresAt.Sub(now)
	switch {
	case d <= 0:
		return "expired"
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd left", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh left", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dm left", max(1, int(d/time.Minute)))
	}
}

// expiryWords are previewExpiries in words.
var expiryWords = []string{"never", "in 24h", "in 7 days"}

// previewSlug is the branch part of a default preview name: lower case, runs
// of other characters as one dash (the controller's rule, for the form).
func previewSlug(branch string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(branch) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteRune('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

// previewClashNote says of when the clashes are: a check does not look for them, a sync
// does.
func (m Model) previewClashNote(st *model.AppStatus) string {
	note := "found when it was made or last synced"
	if !st.Paused && !m.hostKeyDown(st.Host) {
		note += ", s checks again"
	}
	return note
}

// previewBlocked is how many clashes of the last check block the preview's sync.
func previewBlocked(p model.PreviewInfo) int {
	return countWhere(p.Clashes, func(c model.DraftClash) bool { return c.Blocking })
}

// previewStatusItems are the items of a preview's first line: the clashes that block its
// sync, those of an app (items) with whether it is deployed, and when it goes away.
func (m Model) previewStatusItems(st *model.AppStatus, p model.PreviewInfo, items []string, sty ovStyles) []string {
	var out []string
	busy := m.appBusy(st.App) && !m.hostKeyDown(st.Host)
	state, rest := items[0], items[1:]
	switch n := previewBlocked(p); {
	case n == 1:
		out = append(out, sty.danger.Bold(true).Render(m.icons.Err+" 1 clash blocks the sync"))
	case n > 1:
		out = append(out, sty.danger.Bold(true).Render(fmt.Sprintf("%s %d clashes block the sync", m.icons.Err, n)))
	}
	// Behind a clash, that something waits for a sync says nothing more.
	if len(out) == 0 || busy || m.hostKeyDown(st.Host) || st.Paused || st.Sync == model.SyncError {
		out = append(out, state)
	}
	switch {
	case busy || p.Synced != "":
	case len(st.Live) > 0:
		rest = append(slices.Clone(rest), sty.dim.Render("no sync has finished yet"))
	case st.Sync == model.SyncError:
		// A sync that failed may have got as far as the containers, and one that was
		// refused does not say what an earlier one left.
		rest = append([]string{sty.dim.Render("no sync has finished yet")}, rest[1:]...)
	default:
		rest = append([]string{sty.dim.Render("not deployed yet")}, rest[1:]...)
	}
	out = append(out, rest...)
	left, style := previewLeft(p, m.now()), sty.soft
	switch {
	case previewEnding(p, m.now()):
		style = sty.warn
	case p.ExpiresAt.IsZero():
		style = sty.dim
	}
	if t, ok := strings.CutSuffix(left, " left"); ok {
		left = "goes away in " + t
	}
	return append(out, style.Render(left))
}

// previewEnding reports whether a preview is in its last hour, or past it.
func previewEnding(p model.PreviewInfo, now time.Time) bool {
	return !p.ExpiresAt.IsZero() && p.ExpiresAt.Sub(now) < time.Hour
}

// previewFacts are the facts of a preview, in two columns where they fit.
func (m Model) previewFacts(st *model.AppStatus, p model.PreviewInfo, sty ovStyles, w int) []string {
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	app := visible(m.label(p.App))
	of := text.Render(app + " @ " + visible(p.Branch))
	if p.SourceGone {
		of += sty.warn.Render("  app " + app + " left the config")
	}
	left := []fact{{"preview of", of}, {"commit", m.previewCommit(st, p, sty, text)}}
	if p.Project != "" {
		left = append(left, fact{"runs as", text.Render(visible(p.Project))})
	}

	expires := previewLeft(p, m.now())
	if !p.ExpiresAt.IsZero() {
		expires = p.ExpiresAt.Local().Format("Jan 02 15:04") + ", " + expires
	}
	style := text
	if previewEnding(p, m.now()) {
		style = sty.warn
	}
	auto := text.Render("off")
	if previewBlocked(p) == 0 { // else s does not apply what waits
		auto = autoSyncText(st, sty, text)
	}
	secret := text.Render("not used")
	if p.AppSecret {
		secret = text.Render("read from app "+app) + sty.dim.Render("  not copied")
	}
	right := []fact{{"expires", style.Render(expires) + sty.dim.Render("  E changes it")}, {"auto-sync", auto}, {"app secret", secret}}
	return factSides(left, right, sty, w)
}

// previewCommit is the branch's commit of the last check, and how the last sync that
// worked stands to it. After a failed check the status names the commit of the last pass
// that was in sync, not the branch's.
func (m Model) previewCommit(st *model.AppStatus, p model.PreviewInfo, sty ovStyles, text lipgloss.Style) string {
	at, synced := visible(shortHash(st.Revision)), visible(shortHash(p.Synced))
	switch {
	case p.Synced != "" && (st.Revision == "" || st.Revision == p.Synced || st.Sync == model.SyncError):
		return text.Render(synced) + sty.dim.Render("  from the last good sync")
	case p.Synced != "":
		return text.Render(at) + sty.dim.Render("  the last good sync was "+synced)
	case st.Revision != "":
		return text.Render(at)
	case st.Sync == model.SyncError:
		return sty.dim.Render("not known: the last " + m.failWord(st))
	case unchecked(st):
		return sty.dim.Render("not known: not checked yet")
	}
	return sty.dim.Render("not known")
}

// previewTitle is "host / app / branch" in w cells: the host is cut first, then the app.
func (m Model) previewTitle(p model.PreviewInfo, name, dim lipgloss.Style, w int) string {
	branch := ansi.Truncate(visible(p.Branch), max(1, w), "…")
	out, room := name.Render(branch), w-ansi.StringWidth(branch)
	for _, part := range []struct {
		text  string
		style lipgloss.Style
	}{{m.label(p.App), name}, {m.hostName(p.Host), dim}} {
		if room -= 3; room < 2 { // " / "
			break
		}
		s := ansi.Truncate(visible(part.text), room, "…")
		out = part.style.Render(s) + dim.Render(" / ") + out
		room -= ansi.StringWidth(s)
	}
	return out
}

// openPreviewNew opens the create form on the selected app's host.
func (m *Model) openPreviewNew() {
	app := m.selectedApp()
	if app == "" || m.isDraft(app) || m.isPreview(app) {
		return
	}
	ui := &draftUI{kind: dkPreviewNew, from: app, host: m.firstHost()}
	if st, ok := m.statusOf(app); ok && m.hostIndex(st.Host) >= 0 {
		ui.host = st.Host
	}
	m.draftUI = ui
}

// openPreviewExpiry opens the expiry form for the selected preview.
func (m *Model) openPreviewExpiry() {
	if name := m.selectedPreview(); name != "" {
		m.draftUI = &draftUI{kind: dkPreviewExpiry, draft: name}
	}
}

// openPreviewDiscard opens the discard confirm for the selected preview.
func (m *Model) openPreviewDiscard() {
	if name := m.selectedPreview(); name != "" {
		m.draftUI = &draftUI{kind: dkPreviewDiscard, draft: name}
	}
}

// previewCreateCmd makes the preview as spec says; its result lands as a
// previewCreatedMsg.
func (m *Model) previewCreateCmd(spec model.PreviewSpec) tea.Cmd {
	op := m.startOp("preview", spec.App)
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		info, err := backend.CreatePreview(ctx, spec)
		return previewCreatedMsg{op: op, info: info, err: err}
	}
}

// previewRefusedMsg is a preview sync a blocking clash refused: the error, and
// the snapshot that has the clashes.
type previewRefusedMsg struct {
	op   int
	app  string
	err  error
	snap client.Snapshot
}

// refusedText starts the error of a sync that a clash refused.
const refusedText = "sync refused:"

// syncRefused reports whether st's error is that a clash refused its sync.
func syncRefused(st *model.AppStatus) bool { return strings.HasPrefix(st.Error, refusedText) }

// refusedPreview reports whether app is a preview whose sync a clash refused.
func refusedPreview(snap client.Snapshot, app string) bool {
	for _, p := range snap.Previews {
		if p.Name != app {
			continue
		}
		for _, st := range snap.Apps {
			if st.App == app && syncRefused(&st) {
				return true
			}
		}
	}
	return false
}

// previewRefused ends a refused sync: the clash list opens from the fresh
// snapshot, so it shows the clashes the refusal was made on.
func (m Model) previewRefused(msg previewRefusedMsg) (Model, tea.Cmd) {
	delete(m.busy, msg.app)
	m.setSnap(scrubSnapshot(msg.snap))
	m.evStale = true
	pv, _ := m.previewInfo(msg.app)
	m.openDraftUI(&draftUI{kind: dkClashes, draft: msg.app, clashes: pv.Clashes, stops: "sync"})
	cmd := tea.Batch(m.finishOp(msg.op, "", msg.err), m.requestRead())
	return m, cmd
}

// previewCreated ends a create: the preview is listed, with its clashes when
// there are any (a blocking one stops the sync).
func (m Model) previewCreated(msg previewCreatedMsg) (Model, tea.Cmd) {
	msg.info = scrubbed(msg.info)
	if msg.err != nil {
		cmd := tea.Batch(m.finishOp(msg.op, "", msg.err), m.requestRead())
		return m, cmd
	}
	text := "preview " + msg.info.Name + " of " + msg.info.App + " at " + msg.info.Branch + ": not synced, nothing deploys until you sync it"
	if n := len(msg.info.Clashes); n > 0 {
		text = fmt.Sprintf("preview %s: %d clash(es), a blocking one stops the sync", msg.info.Name, n)
		m.openDraftUI(&draftUI{kind: dkClashes, draft: msg.info.Name, clashes: msg.info.Clashes, stops: "sync"})
	}
	cmd := tea.Batch(m.finishOp(msg.op, text, nil), m.requestRead())
	return m, cmd
}

// previewNewKey runs a key in the create form: tab and arrows move between the
// fields, left/right choose the host, expiry or secret reference, typing fills
// the branch or name, and enter creates the preview.
func (m Model) previewNewKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if msg.String() != "enter" {
		ui.formKey(msg, pvFields, func(step int) {
			switch ui.field {
			case pvHost:
				ui.host = m.stepHost(ui.host, step)
			case pvExpiry:
				ui.start = (ui.start + step + len(previewExpiries)) % len(previewExpiries)
			case pvSecret:
				ui.secret = !ui.secret
			}
		})
		return m, nil
	}
	branch := strings.TrimSpace(ui.pv[pvBranch])
	if branch == "" {
		ui.err = "type the branch to preview"
		return m, nil
	}
	host, ok := m.liveHost(ui)
	if !ok {
		return m, nil
	}
	spec := model.PreviewSpec{App: ui.from, Branch: branch, Name: strings.TrimSpace(ui.pv[pvName]),
		Host: host, Expire: previewExpiries[ui.start], AppSecret: ui.secret}
	m.draftUI = nil
	cmd := m.previewCreateCmd(spec)
	return m, cmd
}

// previewExpiryKey runs a key in the expiry form: left/right choose, enter sets.
func (m Model) previewExpiryKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	switch key := msg.String(); key {
	case "left", "right":
		step := 1
		if key == "left" {
			step = -1
		}
		ui.start = (ui.start + step + len(previewExpiries)) % len(previewExpiries)
	case "enter":
		name, expire := ui.draft, previewExpiries[ui.start]
		m.draftUI = nil
		backend := m.backend
		cmd := m.draftOp("expiry", name, func(ctx context.Context) error {
			return backend.SetPreviewExpiry(ctx, name, expire)
		})
		return m, cmd
	}
	return m, nil
}

// previewDiscardKey runs a key in the discard confirm: the typed name must
// match, then enter discards.
func (m Model) previewDiscardKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if !ui.typedName(msg, m.label(ui.draft), "confirm") {
		return m, nil
	}
	name := ui.draft
	m.draftUI = nil
	backend := m.backend
	cmd := m.draftOp("discard", name, func(ctx context.Context) error {
		return backend.DiscardPreview(ctx, name, name)
	})
	return m, cmd
}

// previewBox is the body of the preview modals (the create form, the expiry
// form and the discard confirm).
func (m Model) previewBox(mb *modalBody, rl roles, ui *draftUI) {
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	switch ui.kind {
	case dkPreviewNew:
		name := "<app>-<branch>" // what an empty name becomes
		if ui.pv[pvBranch] != "" {
			name = m.label(ui.from) + "-" + previewSlug(ui.pv[pvBranch])
		}
		mb.input(rl, "branch", ui.pv[pvBranch], "", ui.field == pvBranch)
		mb.input(rl, "name", ui.pv[pvName], name, ui.field == pvName)
		m.hostChoice(mb, rl, ui, ui.field == pvHost)
		mb.choice(rl, "expires", expiryWords[ui.start], others(expiryWords, ui.start), ui.field == pvExpiry)
		secretChoice(mb, rl, ui.secret, ui.field == pvSecret)
		mb.gap()
		mb.text("Runs another branch of the app's repo beside it. Nothing deploys until you sync it, and a blocking clash refuses the sync.", soft)
	case dkPreviewExpiry:
		row := ""
		for _, i := range []int{1, 2, 0} { // the soonest first
			st := soft
			if i == ui.start {
				st = lipgloss.NewStyle().Bold(true).Foreground(rl.Bar).Background(rl.Accent)
			}
			row += st.Render(" "+expiryWords[i]+" ") + " "
		}
		mb.prompt(row)
		mb.gap()
		if p, ok := m.previewInfo(ui.draft); ok {
			now := previewLeft(p, m.now())
			if !p.ExpiresAt.IsZero() {
				now = p.ExpiresAt.Local().Format("Jan 02 15:04") + ", " + now
			}
			mb.text("now: "+now, dim)
		}
		if previewExpiries[ui.start] == "" {
			mb.text("It stays until you discard it.", soft)
		} else {
			mb.text("Then its containers are removed. Volumes are kept.", soft)
		}
	case dkPreviewDiscard:
		app := "the app"
		if p, ok := m.previewInfo(ui.draft); ok {
			app = visible(m.titled(p.App))
		}
		mb.text("Removes its containers (compose down), its checkout and its entry. Volumes are kept, and "+app+" itself is not touched.", soft)
		mb.gap()
		mb.typeName(rl, m.label(ui.draft), ui.text)
	}
}
