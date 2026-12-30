package tui

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The draft modal (drafts.go): a box over the body for the draft keys. Its
// keys are read before the table's, and every step is keyboard-only.

// draftKind is the step the draft modal is on.
type draftKind int

const (
	dkNew             draftKind = iota // n: name, host and starter
	dkEditPick                         // e: the file to edit
	dkRollbackPick                     // R: the seal to roll back to
	dkRollbackConfirm                  // R: y/n on the chosen seal
	dkSealPreview                      // S: the changes, and the one-line message
	dkDiscard                          // D: type the draft's name
	dkAutoSyncOn                       // A: y/n on turning a draft's auto-sync on
	dkAppAutoSyncOn                    // A on a config app: y/enter/n on turning its auto-sync on
	dkPublish                          // P: the repo, branch, folder, history and message
	dkPublishConfirm                   // P: type the draft's name to push
	dkPublishResult                    // P: the apps: entry to paste
	dkFromApp                          // F: the name, host and secretEnv of a draft from an app
	dkClashes                          // the clashes a new draft has, as listed on create
	dkPreviewNew                       // W: a branch preview of the app (the create form)
	dkPreviewExpiry                    // E: the expiry of a preview
	dkPreviewDiscard                   // D on a preview: type its name
	dkAppForm                          // I: the add-app form, with what its check found (appmodal.go)
	dkAppRemove                        // X: type the app's name to remove it
	dkCreds                            // C: the git credentials list (credmodal.go)
	dkCredForm                         // a on the credentials list: host, username, token, test repo
	dkCredChecked                      // the check of a credential: what it found, enter saves
	dkCredRemove                       // x: type the host to remove its credential
	dkSetup                            // ,: the setup checklist (setupmodal.go)
	dkGitInterval                      // i: the git interval of all apps and of one (intervalmodal.go)
	dkMessage                          // the top bar's message, all of it (openMessage)
)

// The publish form's fields, in tab order.
const (
	pubURL = iota
	pubBranch
	pubPath
	pubHistory
	pubMessage
	pubFields
)

// previewClashRows is how many clashes the seal preview lists, one row each;
// the rest are counted, and a key lists them all (clashKey).
const previewClashRows = 3

// draftStarters are the starters a new draft can take, in cycle order.
var draftStarters = []string{"empty", "minimal"}

// draftUI is the open draft modal.
type draftUI struct {
	kind  draftKind
	draft string   // the draft the modal is about ("" for n)
	items []string // edit: file paths; rollback: seal hashes
	label []string // rollback: the seal rows shown
	cur   int      // the picked row
	seal  string   // rollback confirm: the chosen seal
	text  string   // typed text: the new name, the message, the discard name
	err   string   // the last refusal, shown in the box
	field int      // new draft: 0 name, 1 host, 2 starter; from app: 0 name, 1 host, 2 secretEnv
	host  string   // new draft, from app, preview: the chosen host's name (see formHost)
	start int      // new draft: index into draftStarters

	preview model.SealPreview // seal: what would be sealed
	loading bool              // seal: the preview is being read
	rows    *diffCache        // seal: the diff's rows (nil: made at each draw)

	form   [pubFields]string    // publish: the form's text fields
	squash bool                 // publish: history is squash
	result *model.PublishResult // publish: what landed

	from     string             // from app: the app the draft copies
	secret   bool               // from app: reference the app's secretEnv
	clashes  []model.DraftClash // clashes: what the draft collides with
	note     string             // clashes: why the check did not run (a create result)
	fromSeal bool               // clashes: opened with c from the seal preview, esc goes back to it
	sealAt   dialogScroll       // clashes: where the seal preview was scrolled to
	stops    string             // clashes: what a blocking clash stops, "" for the seal

	pv [pvFields]string // preview form: the branch and the name

	af   [afFields]string // add app: the text fields (afHost is unused)
	spec model.AppSpec    // add app: the spec the check ran on, saved as it is
	chk  *model.AppCheck  // add app: what the check found, nil once the form is edited
	op   int              // add app, credential, publish: the logged operation of the call in flight
	// settled is when enter works again after a check landed (strayEnter).
	settled time.Time

	cf    [cfFields]string   // credential form: the text fields (the token is masked), and the daemon
	creds []model.Credential // credentials: the list as the backend last read it
	cspec model.CredSpec     // credential: the spec the check ran on, saved as it is
	cchk  *model.CredCheck   // credential: what the check found, on the checked screen

	setup bool // opened from the setup checklist (setupmodal.go): esc goes back to it

	iv    [ivFields]string // git interval: the text fields
	ivWas [ivFields]string // git interval: what they opened with; only a change is saved
	where string           // git interval: the daemon or host the title names
}

// backToSeal leaves the clash list for the seal preview it came from, where it was.
func (m *Model) backToSeal() {
	ui := m.draftUI
	ui.kind, ui.clashes, ui.fromSeal = dkSealPreview, nil, false
	m.dlg = ui.sealAt
}

// fromAppFields are the from-app form's fields, in tab order.
const (
	faName = iota
	faHost
	faSecret
	faFields
)

// draftCreatedMsg is a draft made from an app that ended: the draft, or the
// refusal. op is the logged operation the toast closes.
type draftCreatedMsg struct {
	op   int
	from string
	info model.DraftInfo
	err  error
}

// draftPublishDoneMsg is a publish that ended: the result, or its refusal. op is the
// logged operation the toast closes.
type draftPublishDoneMsg struct {
	op   int
	name string
	res  model.PublishResult
	err  error
}

// draftPreviewMsg is the seal preview read for the open seal modal.
type draftPreviewMsg struct {
	name string
	pv   model.SealPreview
	err  error
}

// openMessage shows the whole of the top bar's last message, which has one line there.
func (m *Model) openMessage() {
	if m.msg != "" {
		m.draftUI = &draftUI{kind: dkMessage, text: ansi.Strip(m.msg)}
	}
}

// openDraftNew opens the new-draft form on the first host.
func (m *Model) openDraftNew() {
	m.draftUI = &draftUI{kind: dkNew, host: m.firstHost()}
}

// openDraftFromApp opens the draft-from-app form for the selected app, on the
// app's host, named <app>-draft, with the app's secretEnv not referenced.
func (m *Model) openDraftFromApp() {
	app := m.selectedApp()
	if app == "" || m.isDraft(app) {
		return
	}
	ui := &draftUI{kind: dkFromApp, from: app, text: m.label(app) + "-draft", host: m.firstHost()}
	if st, ok := m.statusOf(app); ok && m.hostIndex(st.Host) >= 0 {
		ui.host = st.Host
	}
	m.draftUI = ui
}

// draftSealStart opens the seal modal for the selected draft and reads its
// preview.
func (m *Model) draftSealStart() tea.Cmd {
	name := m.selectedDraft()
	if info, ok := m.draftInfo(name); ok && info.HandedOver {
		m.setMsg(handedOverText(name), false)
		return nil
	}
	m.draftUI = &draftUI{kind: dkSealPreview, draft: name, loading: true, rows: &diffCache{}}
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		pv, err := backend.SealPreview(ctx, name)
		return draftPreviewMsg{name: name, pv: pv, err: err}
	}
}

// handedOverText is the refusal of a change to a draft an app owns now.
func handedOverText(name string) string {
	return "draft " + name + " is now app " + name + ": read-only"
}

// draftPublishStart opens the publish form for the selected draft: the repo
// and branch of its last publish are filled in. A handed-over or unsealed
// draft has nothing to publish.
func (m *Model) draftPublishStart() {
	name := m.selectedDraft()
	info, ok := m.draftInfo(name)
	if !ok {
		return
	}
	if info.HandedOver {
		m.setMsg(handedOverText(name), false)
		return
	}
	if info.Seals == 0 {
		m.setMsg("draft "+name+" is not sealed: seal it before publishing", false)
		return
	}
	ui := &draftUI{kind: dkPublish, draft: name}
	ui.form[pubBranch] = "main"
	if p := info.Published; p != nil {
		ui.form[pubURL], ui.form[pubBranch], ui.form[pubPath] = p.URL, p.Branch, p.Path
	}
	m.draftUI = ui
}

// autoSyncStart is A on the selected row: a draft's autoSync, a config app's,
// or a message on a preview, which has no toggle.
func (m *Model) autoSyncStart() tea.Cmd {
	app := m.selectedApp()
	switch {
	case app == "":
		return nil
	case m.isDraft(app):
		return m.draftAutoSyncStart()
	case m.isPreview(app):
		m.setMsg("a preview has no auto-sync toggle", false)
		return nil
	}
	return m.appAutoSyncStart()
}

// appAutoSyncStart toggles the selected config app's autoSync as a draft's is:
// off at once, on after a y/n.
func (m *Model) appAutoSyncStart() tea.Cmd {
	app := m.selectedApp()
	st, ok := m.statusOf(app)
	if !ok {
		return nil
	}
	if st.AutoSync {
		return m.appAutoSyncSet(app, false)
	}
	m.draftUI = &draftUI{kind: dkAppAutoSyncOn, draft: app}
	return nil
}

// appAutoSyncSet writes a config app's autoSync as a logged operation. Its
// toast says the setting, since the app's status does not show it.
func (m *Model) appAutoSyncSet(app string, on bool) tea.Cmd {
	backend := m.backend
	text := "autoSync off"
	if on {
		text = "autoSync on"
	}
	m.markBusy(app)
	op := m.startOp("autosync", app)
	return m.actionCmdText(op, app, func(ctx context.Context) error {
		return backend.SetApp(ctx, app, model.AppSettings{AutoSync: &on})
	}, text)
}

// draftAutoSyncStart toggles the selected draft's autoSync: off at once, on
// after a y/n (every later seal then deploys with no person in the loop).
func (m *Model) draftAutoSyncStart() tea.Cmd {
	name := m.selectedDraft()
	info, ok := m.draftInfo(name)
	if !ok {
		return nil
	}
	if info.HandedOver {
		m.setMsg(handedOverText(name), false)
		return nil
	}
	if info.AutoSync {
		backend := m.backend
		return m.draftOp("autosync", name, func(ctx context.Context) error {
			return backend.SetDraftAutoSync(ctx, name, false)
		})
	}
	m.draftUI = &draftUI{kind: dkAutoSyncOn, draft: name}
	return nil
}

// previewRow is one row of a diff: its text, and the marker of the line it belongs
// to: 'c', 'a' or 'r' a file changed, added or removed, '@' a hunk header, '+', '-',
// ' ', or 0 for a blank row. A wrapped line's rows keep its marker.
type previewRow struct {
	text  string
	style byte
}

// diffLook is how a diff is laid out: rows of at most w cells, the lines of a file
// indent cells in, with lead blank rows above them and gap between two files. hide
// leaves out what may be a secret; compose is the path of the draft's compose file, and
// secretEnv that of its secret env file, which may be in the draft's folder.
type diffLook struct {
	w, indent, lead, gap int
	hide                 bool
	compose              string
	folder, secretEnv    string
}

// secretEnvFile reports whether the draft's file p is its secret env file. That path may
// start at the home (~) or the folder of the daemon, which are not known here: then its
// end decides.
func (l diffLook) secretEnvFile(p string) bool {
	if l.secretEnv == "" {
		return false
	}
	full := path.Join("/", l.folder, p)
	if path.IsAbs(l.secretEnv) {
		return path.Clean(l.secretEnv) == full
	}
	return strings.HasSuffix(full, path.Join("/", strings.TrimPrefix(l.secretEnv, "~")))
}

// diffRows is a seal preview as rows: each change as a header, then its diff.
// Every character is shown (see visible), and a long line wraps instead of being cut.
func diffRows(pv model.SealPreview, look diffLook) []previewRow {
	diffs := map[string]model.DraftDiff{}
	for _, d := range pv.Diffs {
		diffs[d.Path] = d
	}
	pad := strings.Repeat(" ", look.indent)
	var out []previewRow
	open := false // the file above has lines under its header
	for i, c := range pv.Changes {
		head := "~ changed  "
		style := byte('c')
		switch c.Kind {
		case "added":
			head, style = "+ added    ", 'a'
		case "removed":
			head, style = "- removed  ", 'r'
		}
		var body []previewRow
		add := func(text string, style byte) {
			for _, row := range appendWrapped(nil, text, style, max(1, look.w-look.indent)) {
				body = append(body, previewRow{pad + row.text, row.style})
			}
		}
		d, ok := diffs[c.Path]
		switch {
		case ok && look.hide && (look.secretEnvFile(c.Path) || c.Path != look.compose && secretFile(c.Path)):
			add("values hidden · S shows them", '@')
		case ok && d.Text != "":
			var mask interface{ line(string) string } = &diffMask{}
			if composeFile(c.Path, look.compose) {
				mask = &composeMask{}
			}
			for _, ln := range strings.Split(d.Text, "\n") {
				style := byte(' ')
				if ln != "" && strings.IndexByte("+-@", ln[0]) >= 0 {
					style = ln[0]
				}
				if look.hide {
					ln = mask.line(ln)
				}
				add(visible(ln), style)
			}
		case ok && c.Kind == "changed": // a diff is by lines, without the last one's end
			add("only the line break at the end of the file changed", '@')
		case !ok && pv.Truncated:
			add("no diff here: the changes are too long to show them all", '@')
		}
		if i > 0 && (open || len(body) > 0) {
			out = append(out, make([]previewRow, look.gap)...)
		}
		out = appendWrapped(out, head+visible(c.Path), style, look.w)
		if open = len(body) > 0; open {
			out = append(append(out, make([]previewRow, look.lead)...), body...)
		}
	}
	return out
}

// diffCache keeps the rows of the diff drawn last: every update and every frame ask
// for them. It is shared by the copies of a Model, so the diff itself is the key.
type diffCache struct {
	mu   sync.Mutex
	look diffLook
	pv   model.SealPreview // Changes, Diffs and Truncated
	out  []previewRow

	theme string   // the flavor the lines are drawn in
	lines []string // the rows as the seal dialog draws them, nil until it does
}

// drawn is the rows as the seal dialog draws them, in the theme's colours.
func (c *diffCache) drawn(pv model.SealPreview, look diffLook, theme string) []string {
	rows := c.rows(pv, look)
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.lines != nil && c.theme == theme {
			return c.lines
		}
	}
	rl := r(theme)
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, fit(diffRow(rl, row), look.w))
	}
	if c != nil {
		c.theme, c.lines = theme, lines
	}
	return lines
}

func (c *diffCache) rows(pv model.SealPreview, look diffLook) []previewRow {
	if c == nil {
		return diffRows(pv, look)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.look != look || c.pv.Truncated != pv.Truncated || !slices.Equal(c.pv.Changes, pv.Changes) || !slices.Equal(c.pv.Diffs, pv.Diffs) {
		c.look = look
		c.pv = model.SealPreview{Changes: slices.Clone(pv.Changes), Diffs: slices.Clone(pv.Diffs), Truncated: pv.Truncated}
		c.out, c.lines = diffRows(pv, look), nil
	}
	return c.out
}

// sealOpen reports whether the seal dialog takes the message: the draft can be sealed,
// or the check has not said yet.
func (ui *draftUI) sealOpen() bool {
	return ui.kind == dkSealPreview && (ui.loading || ui.preview.Token != "")
}

// sealHead writes the seal dialog's rows above the diff: what sealing does, or why it
// cannot be done, and the clashes.
func (m Model) sealHead(mb *modalBody, rl roles, ui *draftUI) {
	info, _ := m.draftInfo(ui.draft)
	n := len(ui.preview.Changes)
	switch {
	case ui.preview.Error != "":
		mb.text("cannot seal: "+visible(maskError(ui.preview.Error)), lipgloss.NewStyle().Foreground(rl.Danger))
	case ui.preview.Token == "":
		mb.text("this draft cannot be sealed now", lipgloss.NewStyle().Foreground(rl.Danger))
	case n == 0:
		mb.text("no changes since the last seal", lipgloss.NewStyle().Foreground(rl.Dim))
	default:
		mb.text(m.sealNext(info, n), lipgloss.NewStyle().Foreground(rl.Soft))
	}
	if len(ui.preview.Clashes) > 0 {
		mb.gap()
		mb.row(section(rl, "CLASHES", len(ui.preview.Clashes)))
		clashLines(mb, rl, ui.preview.Clashes, ui.clashKey())
	}
	if n > 0 {
		mb.gap()
	}
}

// clashKey is the key that lists all clashes: a letter goes into the message.
func (ui *draftUI) clashKey() string {
	if ui.sealOpen() {
		return "tab"
	}
	return "c"
}

// picks is how many rows the open step's cursor (cur) moves over, 0 for a step
// without one.
func (ui *draftUI) picks() int {
	switch ui.kind {
	case dkEditPick, dkRollbackPick:
		return len(ui.items)
	case dkCreds:
		return len(ui.creds)
	case dkSetup:
		return suCount
	}
	return 0
}

// previewWidth is the cells a seal preview row may take: the box's body.
func (m Model) previewWidth() int {
	return max(10, m.dialogWidth(reportW)-2*dialogEdge)
}

// diffRow is one preview row, coloured by its line's marker.
func diffRow(rl roles, row previewRow) string {
	style := lipgloss.NewStyle().Foreground(rl.Text)
	switch row.style {
	case 'c':
		style = lipgloss.NewStyle().Bold(true).Foreground(rl.Warn)
	case 'a':
		style = lipgloss.NewStyle().Bold(true).Foreground(rl.OK)
	case 'r':
		style = lipgloss.NewStyle().Bold(true).Foreground(rl.Danger)
	case '@', ' ':
		style = lipgloss.NewStyle().Foreground(rl.Dim)
	case '+':
		style = lipgloss.NewStyle().Foreground(rl.OK)
	case '-':
		style = lipgloss.NewStyle().Foreground(rl.Danger)
	}
	return style.Render(row.text)
}

// draftRollbackStart asks to go back to the seal under the cursor of the draft's page,
// else opens the list of its seals.
func (m *Model) draftRollbackStart() {
	name := m.selectedDraft()
	if info, ok := m.draftInfo(name); ok && info.HandedOver {
		m.setMsg(handedOverText(name), false)
		return
	}
	st, ok := m.drafts[name]
	if !ok || !st.loaded {
		m.setMsg("reading draft "+name+"…", false)
		return
	}
	if len(st.det.Seals) == 0 {
		m.setMsg("draft "+name+" has no seals: nothing to roll back to", false)
		return
	}
	if hash := m.draftRowPicked(name, draftSealRow); hash != "" {
		m.draftUI = &draftUI{kind: dkRollbackConfirm, draft: name, seal: hash}
		return
	}
	ui := &draftUI{kind: dkRollbackPick, draft: name}
	for _, s := range st.det.Seals {
		ui.items = append(ui.items, s.Hash)
		ui.label = append(ui.label, fmt.Sprintf("%s  %s  %s", shortHash(s.Hash),
			s.Time.Local().Format("2006-01-02 15:04"), visible(s.Message)))
	}
	m.draftUI = ui
}

// draftDiscardStart opens the discard prompt for the selected draft.
func (m *Model) draftDiscardStart() {
	m.draftUI = &draftUI{kind: dkDiscard, draft: m.selectedDraft()}
}

// shortHash is the first 7 characters of a commit id.
func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

// previewLanded stores the preview read for the seal modal that is open.
func (m *Model) previewLanded(msg draftPreviewMsg) {
	ui := m.draftUI
	if ui == nil || ui.kind != dkSealPreview || ui.draft != msg.name {
		return
	}
	ui.loading, ui.err = false, ""
	if msg.err != nil {
		ui.err = wireErr(msg.err)
		return
	}
	ui.preview = msg.pv
	// The page behind has the same diff, unless its own read is out, which lands too.
	if st := m.drafts[msg.name]; st != nil && !m.draftDiffBusy {
		st.setDiff(msg.pv, m.now())
	}
}

// draftKeys are the key line of the open draft modal.
func (m Model) draftKeys() [][2]string {
	switch m.draftUI.kind {
	case dkMessage:
		return [][2]string{{"esc", "close"}}
	case dkNew, dkFromApp, dkPreviewNew:
		return [][2]string{{"tab", "next field"}, {"enter", "create"}, {"esc", "cancel"}}
	case dkEditPick, dkRollbackPick:
		return [][2]string{{"j/k", "move"}, {"enter", "choose"}, {"esc", "cancel"}}
	case dkRollbackConfirm:
		return yesNo("roll it back", "keep the files", m.dialogWidth(dialogW)-2*dialogEdge)
	case dkSealPreview:
		ui, keys := m.draftUI, [][2]string(nil)
		if ui.sealOpen() && !ui.loading {
			keys = append(keys, [2]string{"enter", "seal"})
		}
		if len(ui.preview.Changes) > 0 {
			keys = append(keys, [2]string{ui.scrollKeys(), "scroll"})
		}
		if len(ui.preview.Clashes) > 0 {
			keys = append(keys, [2]string{ui.clashKey(), "clashes"})
		}
		return append(keys, [2]string{"esc", "cancel"})
	case dkDiscard:
		return [][2]string{{"enter", "discard"}, {"esc", "cancel"}}
	case dkAutoSyncOn, dkAppAutoSyncOn:
		return yesNo("turn it on", "leave it off", m.dialogWidth(dialogW)-2*dialogEdge)
	case dkPublish:
		return [][2]string{{"tab", "next field"}, {"enter", "review"}, {"esc", "cancel"}}
	case dkPublishConfirm:
		if m.draftUI.loading {
			return [][2]string{{"esc", "close (the publish still runs)"}}
		}
		return [][2]string{{"enter", "publish"}, {"esc", "back"}}
	case dkPublishResult:
		return [][2]string{{"enter", "close"}}
	case dkClashes:
		if m.draftUI.fromSeal {
			return [][2]string{{"enter", "back"}, {"esc", "back"}}
		}
		return [][2]string{{"enter", "close"}}
	case dkPreviewExpiry:
		return [][2]string{{"←/→", "choose"}, {"enter", "set"}, {"esc", "cancel"}}
	case dkPreviewDiscard:
		return [][2]string{{"enter", "discard"}, {"esc", "cancel"}}
	case dkAppForm:
		if m.draftUI.loading {
			// esc closes the form; it does not cancel the save.
			if m.draftUI.chk != nil {
				return [][2]string{{"esc", "close (the save still runs)"}}
			}
			return [][2]string{{"esc", "close (the check is dropped)"}}
		}
		switch chk := m.draftUI.chk; {
		case chk == nil:
			return [][2]string{{"tab", "next field"}, {"enter", "check"}, {"esc", "cancel"}}
		case chk.OK:
			return [][2]string{{"enter", "save"}, {"esc", "back to the form"}}
		}
		return [][2]string{{"tab", "next field"}, {"enter", "check again"}, {"esc", "cancel"}}
	case dkAppRemove:
		return [][2]string{{"enter", "remove"}, {"esc", "cancel"}}
	case dkCreds:
		if m.draftUI.loading {
			return [][2]string{{"esc", "close"}}
		}
		if len(m.draftUI.creds) == 0 {
			return [][2]string{{"a", "add one"}, {"esc", "close"}}
		}
		return [][2]string{{"↑/↓", "move"}, {"a", "add"}, {"x", "remove"}, {"esc", "close"}}
	case dkCredForm:
		if m.draftUI.loading {
			// esc closes the form; the check's late reply only toasts.
			return [][2]string{{"esc", "close (the check is dropped)"}}
		}
		// enter checks only from the last field; ctrl+s checks from any.
		if m.draftUI.field == cfRepo {
			return [][2]string{{"tab", "next field"}, {"enter", "check"}, {"esc", "back"}}
		}
		return [][2]string{{"tab", "next field"}, {"ctrl+s", "check"}, {"esc", "back"}}
	case dkCredChecked:
		if m.draftUI.loading {
			return [][2]string{{"esc", "close (the save still runs)"}}
		}
		if m.draftUI.cchk != nil && m.draftUI.cchk.OK {
			return [][2]string{{"enter", "save"}, {"esc", "back"}}
		}
		return [][2]string{{"esc", "back"}}
	case dkCredRemove:
		return [][2]string{{"enter", "remove"}, {"esc", "back"}}
	case dkSetup:
		return [][2]string{{"↑/↓", "move"}, {"enter", "open"}, {"esc", "close"}}
	case dkGitInterval:
		return [][2]string{{"tab", "next"}, {"enter", "save"}, {"esc", "cancel"}}
	}
	return [][2]string{{"esc", "cancel"}}
}

// handleDraftKey runs a key in the open draft modal. Enter takes the step on,
// esc backs out; the operations run as ops (toasts) through draftOp.
func (m Model) handleDraftKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	key := msg.String()
	if key == "esc" {
		switch ui.kind {
		case dkClashes:
			if ui.fromSeal {
				m.backToSeal()
				return m, nil
			}
		case dkPublishConfirm:
			// While it runs esc closes the dialog: the late reply is a toast then.
			if !ui.loading {
				ui.kind, ui.text, ui.err = dkPublish, "", ""
				return m, nil
			}
		case dkAppForm:
			if !ui.loading && ui.chk != nil && ui.chk.OK {
				ui.edited()
				return m, nil
			}
			// A check or a save that runs is closed by esc too: its late reply only toasts.
			if ui.setup {
				return m.setupBack(ui)
			}
		case dkCreds:
			if ui.setup {
				return m.setupBack(ui)
			}
		case dkCredForm:
			if !ui.loading {
				ui.wipe()
				ui.kind, ui.err = dkCreds, ""
				return m, nil
			}
		case dkCredChecked:
			if !ui.loading {
				ui.wipe()
				ui.kind, ui.cchk, ui.err, ui.settled = dkCredForm, nil, "", time.Time{}
				return m, nil
			}
		case dkCredRemove:
			ui.kind, ui.text, ui.err = dkCreds, "", ""
			return m, nil
		}
		ui.wipe()
		m.draftUI = nil
		return m, nil
	}
	if key == "enter" && (m.draftHeld() != "" || !ui.loading && ui.strayEnter(m.now())) {
		return m, nil
	}
	switch ui.kind {
	case dkNew:
		return m.newDraftKey(msg)
	case dkPublish:
		return m.publishFormKey(msg)
	case dkPublishConfirm:
		if ui.loading {
			return m, nil
		}
		if ui.typedName(msg, m.label(ui.draft), "publish it") {
			ui.loading, ui.err = true, ""
			cmd := m.publishCmd(ui)
			return m, cmd
		}
	case dkPublishResult:
		if key == "enter" {
			m.draftUI = nil
		}
	case dkClashes:
		switch key {
		case "enter":
			if ui.fromSeal {
				m.backToSeal()
			} else {
				m.draftUI = nil
			}
		case "up", "k":
			m.nudgeDialog(-1)
		case "down", "j":
			m.nudgeDialog(1)
		}
	case dkFromApp:
		return m.fromAppKey(msg)
	case dkPreviewNew:
		return m.previewNewKey(msg)
	case dkPreviewExpiry:
		return m.previewExpiryKey(msg)
	case dkPreviewDiscard:
		return m.previewDiscardKey(msg)
	case dkAppForm:
		return m.addAppKey(msg)
	case dkAppRemove:
		return m.removeAppKey(msg)
	case dkCreds:
		return m.credsKey(msg)
	case dkCredForm:
		return m.credFormKey(msg)
	case dkCredChecked:
		return m.credCheckedKey(msg)
	case dkCredRemove:
		return m.credRemoveKey(msg)
	case dkSetup:
		return m.setupKey(msg)
	case dkGitInterval:
		return m.gitIntervalKey(msg)
	case dkEditPick:
		if i, ok := pickMove(ui, key); ok {
			m.draftUI = nil
			cmd := m.draftEditFetch(ui.draft, ui.items[i])
			return m, cmd
		}
	case dkRollbackPick:
		if i, ok := pickMove(ui, key); ok {
			ui.seal = ui.items[i]
			ui.kind = dkRollbackConfirm
		}
	case dkRollbackConfirm:
		switch key {
		case "y", "Y":
			name, hash := ui.draft, ui.seal
			m.draftUI = nil
			backend := m.backend
			cmd := m.draftOp("rollback", name, func(ctx context.Context) error {
				return backend.RollbackDraft(ctx, name, hash, name)
			})
			return m, cmd
		case "n", "N":
			m.draftUI = nil
		}
	case dkSealPreview:
		return m.sealKey(msg)
	case dkAutoSyncOn:
		switch key {
		case "y", "Y":
			name := ui.draft
			m.draftUI = nil
			backend := m.backend
			cmd := m.draftOp("autosync", name, func(ctx context.Context) error {
				return backend.SetDraftAutoSync(ctx, name, true)
			})
			return m, cmd
		case "n", "N":
			m.draftUI = nil
		}
	case dkAppAutoSyncOn:
		switch key {
		case "y", "Y", "enter":
			app := ui.draft
			m.draftUI = nil
			cmd := m.appAutoSyncSet(app, true)
			return m, cmd
		case "n", "N":
			m.draftUI = nil
		}
	case dkDiscard:
		if ui.typedName(msg, m.label(ui.draft), "confirm") {
			name := ui.draft
			m.draftUI = nil
			backend := m.backend
			cmd := m.draftOp("discard", name, func(ctx context.Context) error {
				return backend.DiscardDraft(ctx, name, name)
			})
			return m, cmd
		}
	}
	return m, nil
}

// sealKey runs a key in the seal dialog. With the message's field open every letter is
// the message's; the arrows and the paging keys scroll the diff.
func (m Model) sealKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	key, typing := msg.String(), ui.sealOpen()
	switch {
	case key == "enter":
		return m.sealSend()
	case key == "up", key == "k" && !typing:
		m.nudgeDialog(-1)
	case key == "down", key == "j" && !typing:
		m.nudgeDialog(1)
	case key == ui.clashKey():
		if len(ui.preview.Clashes) > 0 {
			ui.kind, ui.clashes, ui.fromSeal, ui.sealAt = dkClashes, ui.preview.Clashes, true, m.dlg
		}
	case typing:
		ui.typeKey(msg)
	}
	return m, nil
}

// sealSend seals what the open dialog shows, with the message typed in it.
func (m Model) sealSend() (Model, tea.Cmd) {
	ui := m.draftUI
	message := strings.TrimSpace(ui.text)
	switch {
	case !ui.sealOpen():
		return m, nil
	case ui.loading:
		ui.err = "the draft is still being checked"
		return m, nil
	case !m.isDraft(ui.draft):
		ui.err = "draft " + m.label(ui.draft) + " is gone"
		return m, nil
	case message == "" || strings.ContainsAny(message, "\n\r"):
		ui.err = "the message is one line: type what this seal changes"
		return m, nil
	}
	name, token := ui.draft, ui.preview.Token
	m.draftUI = nil
	backend := m.backend
	cmd := m.draftOp("seal", name, func(ctx context.Context) error {
		_, err := backend.SealDraft(ctx, name, token, message)
		return err
	})
	return m, cmd
}

// scrollKeys are the keys that scroll the seal dialog's diff.
func (ui *draftUI) scrollKeys() string {
	if ui.sealOpen() {
		return "pgup/pgdn"
	}
	return "j/k"
}

// fromAppKey runs a key in the draft-from-app form: tab and arrows move
// between the fields, left/right choose the host or the secretEnv reference,
// and enter creates the draft.
func (m Model) fromAppKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if msg.String() != "enter" {
		ui.formKey(msg, faFields, func(step int) {
			switch ui.field {
			case faHost:
				ui.host = m.stepHost(ui.host, step)
			case faSecret:
				ui.secret = !ui.secret
			}
		})
		return m, nil
	}
	name := strings.TrimSpace(ui.text)
	if name == "" {
		ui.err = "name the draft: a-z, 0-9 and - (not starting with -)"
		return m, nil
	}
	host, ok := m.liveHost(ui)
	if !ok {
		return m, nil
	}
	spec := model.DraftSpec{Name: name, Host: host, From: ui.from, UseAppSecret: ui.secret}
	m.draftUI = nil
	cmd := m.draftFromCmd(spec)
	return m, cmd
}

// draftFromCmd makes the draft as spec says. Its result lands as a
// draftCreatedMsg, which lists the clashes when there are any.
func (m *Model) draftFromCmd(spec model.DraftSpec) tea.Cmd {
	op := m.startOp("create", spec.Name)
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		info, err := backend.CreateDraft(ctx, spec)
		return draftCreatedMsg{op: op, from: spec.From, info: info, err: err}
	}
}

// publishFormKey runs a key in the publish form: tab and arrows move between
// the fields, left/right choose the history, typing fills a text field, and
// enter reviews the publish.
func (m Model) publishFormKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	switch {
	case msg.String() != "enter":
		ui.formKey(msg, pubFields, func(int) {
			if ui.field == pubHistory {
				ui.squash = !ui.squash
			}
		})
	case strings.TrimSpace(ui.form[pubURL]) == "":
		ui.err = "type the repo URL: no credentials in it"
	case ui.squash && strings.TrimSpace(ui.form[pubMessage]) == "":
		ui.err = "one commit needs a one-line message: what this publish is"
	default:
		ui.kind, ui.text, ui.err = dkPublishConfirm, "", ""
	}
	return m, nil
}

// publishCmd pushes the draft as the form says, as a logged operation. Its result lands
// as a draftPublishDoneMsg.
func (m *Model) publishCmd(ui *draftUI) tea.Cmd {
	history := "full"
	if ui.squash {
		history = "squash"
	}
	spec := model.PublishSpec{URL: strings.TrimSpace(ui.form[pubURL]), Branch: strings.TrimSpace(ui.form[pubBranch]),
		Path: strings.TrimSpace(ui.form[pubPath]), History: history,
		Message: strings.TrimSpace(ui.form[pubMessage]), Confirm: ui.draft}
	ui.op = m.startOp("publish", ui.draft)
	op, name, backend, ctx := ui.op, ui.draft, m.backend, m.ctx
	return func() tea.Msg {
		res, err := backend.PublishDraft(ctx, name, spec)
		return draftPublishDoneMsg{op: op, name: name, res: res, err: err}
	}
}

// publishing reports whether a publish of the draft runs, its dialog open or closed.
func (m Model) publishing(name string) bool {
	return slices.ContainsFunc(m.ops, func(op opEntry) bool {
		return op.verb == "publish" && op.app == name && op.state == opRunning
	})
}

// pickMove moves a picked row for up/down (k/j, arrows) and reports the row
// that enter picked.
func pickMove(ui *draftUI, key string) (int, bool) {
	n := len(ui.items)
	switch key {
	case "up", "k":
		ui.cur = clamp(ui.cur-1, 0, n-1)
	case "down", "j":
		ui.cur = clamp(ui.cur+1, 0, n-1)
	case "enter":
		if n > 0 {
			return ui.cur, true
		}
	}
	return 0, false
}

// hostIndex is the position of the host called name in the live list, -1 when
// it has left the config (an attached server reloaded).
func (m Model) hostIndex(name string) int {
	for i, h := range m.snap.Hosts {
		if h.Name == name {
			return i
		}
	}
	return -1
}

// firstHost is the first host's name, "" when none is configured.
func (m Model) firstHost() string {
	if len(m.snap.Hosts) == 0 {
		return ""
	}
	return m.snap.Hosts[0].Name
}

// formHost is the host a form acts on: name while the config still has it,
// else the first host and false. A form keeps a name, never a position, so a
// shrunk host list cannot leave it pointing past the end.
func (m Model) formHost(name string) (string, bool) {
	if m.hostIndex(name) >= 0 {
		return name, true
	}
	return m.firstHost(), false
}

// hostChoice adds a form's host field.
func (m Model) hostChoice(mb *modalBody, rl roles, ui *draftUI, on bool) {
	names := make([]string, 0, len(m.snap.Hosts))
	for _, h := range m.snap.Hosts {
		names = append(names, h.Name)
	}
	label := m.formHostLabel(ui)
	mb.choice(rl, "host", label, others(names, slices.Index(names, label)), on)
}

// formHostLabel is the host a form shows.
func (m Model) formHostLabel(ui *draftUI) string {
	if len(m.snap.Hosts) == 0 {
		return "none configured"
	}
	host, _ := m.formHost(ui.host)
	return host
}

// stepHost moves a form's host choice by step through the live list. A host
// that left the config counts from the first one.
func (m Model) stepHost(name string, step int) string {
	n := len(m.snap.Hosts)
	if n == 0 {
		return ""
	}
	i := max(0, m.hostIndex(name))
	return m.snap.Hosts[(i+step+n)%n].Name
}

// liveHost is the host a form creates on, resolved now. A host that left the
// config refuses the create and moves the form to the first host, so the next
// enter creates there. A form opened before any host existed has no host
// chosen yet: it takes the first one without a refusal. A host that does not answer
// refuses too.
func (m Model) liveHost(ui *draftUI) (string, bool) {
	if len(m.snap.Hosts) == 0 {
		ui.err = "no host is configured"
		return "", false
	}
	gone := ui.host
	host, ok := m.formHost(ui.host)
	ui.host = host
	if !ok && gone != "" {
		ui.err = "host " + gone + " left the config: enter creates on " + host
		return host, false
	}
	if m.hostKeyDown(host) {
		ui.err = m.hostName(host) + " does not answer: nothing was sent"
		return host, false
	}
	return host, true
}

// textField is the text the open form's focused field types into, nil when
// that field takes no text. Typing and paste both write through it.
func (ui *draftUI) textField() *string {
	switch ui.kind {
	case dkNew:
		if ui.field == 0 {
			return &ui.text
		}
	case dkFromApp:
		if ui.field == faName {
			return &ui.text
		}
	case dkPublish:
		if ui.field != pubHistory {
			return &ui.form[ui.field]
		}
	case dkPublishConfirm:
		if !ui.loading {
			return &ui.text
		}
	case dkSealPreview:
		if ui.sealOpen() {
			return &ui.text
		}
	case dkDiscard:
		return &ui.text
	case dkPreviewNew:
		if ui.field == pvBranch || ui.field == pvName {
			return &ui.pv[ui.field]
		}
	case dkPreviewDiscard:
		return &ui.text
	case dkAppForm:
		if ui.field != afHost && !ui.loading {
			return &ui.af[ui.field]
		}
	case dkAppRemove:
		return &ui.text
	case dkCredForm:
		if ui.field != cfDaemon && !ui.loading {
			return &ui.cf[ui.field]
		}
	case dkCredRemove:
		return &ui.text
	case dkGitInterval:
		return &ui.iv[ui.field]
	}
	return nil
}

// keysTaken is whether the keys belong to something other than the screen: an
// overlay is open, or the APPS filter or a search is being typed in.
func (m Model) keysTaken() bool {
	return m.activeOverlay() != ovNone || m.filter.Focused() || m.typingSearch()
}

// openDraftUI opens ui as the draft modal. While the keys are taken it waits in
// pendingUI instead, so a result never replaces a form being typed in, a list
// being read, or the text a filter is taking; openPendingUI opens it once the
// keys are free.
func (m *Model) openDraftUI(ui *draftUI) {
	if m.keysTaken() {
		m.pendingUI = ui
		return
	}
	m.draftUI = ui
}

// openPendingUI opens the held draft modal once the keys are free. The enter that freed
// them may be a doubled one, so the next is held.
func (m *Model) openPendingUI() {
	if m.pendingUI != nil && !m.keysTaken() {
		m.draftUI, m.pendingUI = m.pendingUI, nil
		m.holdEnter()
	}
}

// editText is typed text after one key: backspace drops the last rune, any
// printed text is appended.
func editText(s string, msg tea.KeyPressMsg) string {
	switch msg.String() {
	case "backspace", "shift+backspace", "ctrl+h":
		if rs := []rune(s); len(rs) > 0 {
			return string(rs[:len(rs)-1])
		}
		return s
	}
	return s + msg.Text
}

// typeKey types msg into the open form's focused field, if that takes text.
func (ui *draftUI) typeKey(msg tea.KeyPressMsg) {
	if field := ui.textField(); field != nil {
		*field = editText(*field, msg)
	}
}

// formKey runs a key that every form reads the same: tab and the up and down arrows move
// between its n fields, left and right call choose with -1 or 1, and the rest is typed.
// choose looks at the field itself: in one that takes text it does nothing.
func (ui *draftUI) formKey(msg tea.KeyPressMsg, n int, choose func(step int)) {
	switch msg.String() {
	case "tab", "down":
		ui.field = (ui.field + 1) % n
	case "shift+tab", "up":
		ui.field = (ui.field + n - 1) % n
	case "left":
		choose(-1)
	case "right":
		choose(1)
	default:
		ui.typeKey(msg)
	}
}

// typedName runs a key of a dialog that asks for a name typed in full, and reports whether
// enter confirmed it. Another text is refused; does ends that refusal: "remove it".
func (ui *draftUI) typedName(msg tea.KeyPressMsg, want, does string) bool {
	if msg.String() != "enter" {
		ui.typeKey(msg)
		return false
	}
	if ui.text != want {
		ui.err = "type " + want + " exactly to " + does
		return false
	}
	return true
}

// newDraftKey runs a key in the new-draft form: tab and arrows move between
// the fields, the name is typed, left/right choose the host and the starter,
// enter creates.
func (m Model) newDraftKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if msg.String() != "enter" {
		ui.formKey(msg, 3, func(step int) {
			switch ui.field {
			case 1:
				ui.host = m.stepHost(ui.host, step)
			case 2:
				ui.start = (ui.start + step + len(draftStarters)) % len(draftStarters)
			}
		})
		return m, nil
	}
	name := strings.TrimSpace(ui.text)
	if name == "" {
		ui.err = "name the draft: a-z, 0-9 and - (not starting with -)"
		return m, nil
	}
	host, ok := m.liveHost(ui)
	if !ok {
		return m, nil
	}
	spec := model.DraftSpec{Name: name, Host: host, Starter: draftStarters[ui.start]}
	m.draftUI = nil
	backend := m.backend
	cmd := m.draftOp("create", name, func(ctx context.Context) error {
		_, err := backend.CreateDraft(ctx, spec)
		return err
	})
	return m, cmd
}

// draftTitle is the open draft modal's title, and whether its step removes or
// discards something.
func (m Model) draftTitle() (title string, danger bool) {
	ui := m.draftUI
	name := visible(m.titled(ui.draft))
	switch ui.kind {
	case dkMessage:
		return "Message", false
	case dkNew:
		return "New draft", false
	case dkEditPick:
		return "Edit file · " + name, false
	case dkRollbackPick:
		return "Roll back · " + name, false
	case dkRollbackConfirm:
		return "Roll back " + m.onHost(ui.draft) + "?", m.rollbackLoss(ui.draft, 0) != ""
	case dkSealPreview:
		return "Seal " + m.draftOnHost(ui.draft), false
	case dkPublish, dkPublishConfirm:
		return "Publish " + name + " to a repo", false
	case dkPublishResult:
		return "Published · " + name, false
	case dkAutoSyncOn, dkAppAutoSyncOn:
		return "Turn on auto-sync for " + m.onHost(ui.draft) + "?", false
	case dkFromApp:
		return "Draft a copy of " + m.hostSlash(ui.from), false
	case dkClashes:
		return clashTitle(ui, name, m.branchOf(ui.draft)), false
	case dkPreviewNew:
		return "Preview a branch of " + visible(m.titled(ui.from)), false
	case dkPreviewExpiry:
		return "When does " + m.branchOf(ui.draft) + " go away?", false
	case dkPreviewDiscard:
		return "Discard the preview " + m.branchOf(ui.draft) + "?", true
	case dkDiscard:
		return "Discard " + m.draftOnHost(ui.draft) + "?", true
	case dkAppForm:
		return addTitle(ui), false
	case dkAppRemove:
		return "Remove " + m.fromSeagull(ui.draft) + "?", true
	case dkCreds:
		return "Git credentials" + m.soleDaemonTag(), false
	case dkCredForm:
		return "Git credential · add", false
	case dkCredChecked:
		return "Git credential · " + visible(ui.cspec.Host) + " · checked", false
	case dkCredRemove:
		return "Remove credential " + visible(ui.draft) + "?", true
	case dkSetup:
		return m.setupTitle(ui), false
	case dkGitInterval:
		return "Git interval · " + visible(ui.where), false
	}
	return "", false
}

// draftOnHost is a draft and the host it is on, as a title says them. The host carries
// the daemon's name, so the draft does not repeat it.
func (m Model) draftOnHost(name string) string {
	if info, ok := m.draftInfo(name); ok {
		return visible(m.label(name) + " on " + m.titled(info.Host))
	}
	return visible(m.titled(name))
}

// hostSlash is an app as "host / app".
func (m Model) hostSlash(app string) string {
	if st, ok := m.statusOf(app); ok && st.Host != "" {
		return visible(m.hostName(st.Host) + " / " + m.label(app))
	}
	return visible(m.titled(app))
}

// fromSeagull is what the remove dialog's title asks about: the app "from seagull", on
// its host.
func (m Model) fromSeagull(app string) string {
	if st, ok := m.statusOf(app); ok && st.Host != "" {
		return visible(m.label(app) + " from seagull on " + m.titled(st.Host))
	}
	return visible(m.titled(app)) + " from seagull"
}

// branchOf is the branch of a preview, or its name once it has left the snapshot.
func (m Model) branchOf(name string) string {
	if p, ok := m.previewInfo(name); ok && p.Branch != "" {
		return visible(p.Branch)
	}
	return visible(m.titled(name))
}

// soleDaemonTag names the host of a dialog about all of the apps of a daemon, which has no
// name of its own. With more hosts than one the dialog is about all of them.
func (m Model) soleDaemonTag() string {
	if host := m.firstHost(); host != "" && !m.multi() && len(m.snap.Hosts) == 1 {
		return " · " + visible(host)
	}
	return ""
}

// clashTitle says what the clashes of the list stop, and how many do.
func clashTitle(ui *draftUI, name, branch string) string {
	what, stops := "Seal "+name, "block it"
	if stopsOf(ui) == "sync" {
		what = "Sync " + branch
	}
	n := countWhere(ui.clashes, func(c model.DraftClash) bool { return c.Blocking })
	switch {
	case ui.note != "":
		return what + " · clashes not checked"
	case n == 1:
		stops = "blocks it"
	case n == 0:
		n, stops = len(ui.clashes), "found, none blocks it"
	}
	noun := "clashes"
	if n == 1 {
		noun = "clash"
	}
	return fmt.Sprintf("%s · %d %s %s", what, n, noun, stops)
}

// draftHeld is why enter cannot send what the open dialog asks for now, "" when it can: the
// daemon does not answer, or the daemon would refuse it while a pass runs or the host is
// down, or the draft is being published already. Leaving the config, changing a setting and
// discarding a draft whose containers an app runs need no host.
func (m Model) draftHeld() string {
	ui := m.draftUI
	needsHost, needsIdle := false, false
	switch ui.kind {
	case dkDiscard, dkPreviewDiscard:
		needsHost, needsIdle = !m.appRunsDraft(ui.draft), true
	case dkAppRemove:
		needsIdle = true
	case dkPublishConfirm, dkPreviewExpiry, dkGitInterval:
	default:
		return ""
	}
	host := ""
	if st, ok := m.statusOf(ui.draft); ok {
		host = st.Host
	} else if info, ok := m.draftInfo(ui.draft); ok {
		host = info.Host
	} else if p, ok := m.previewInfo(ui.draft); ok {
		host = p.Host
	}
	switch {
	case m.multi() && m.daemonDown(m.daemonOf(ui.draft)):
		return visible(m.daemonOf(ui.draft)) + " does not answer: enter works when it is back."
	case !m.multi() && m.disconnected:
		return "The daemon does not answer: enter works when it is back."
	case needsHost && m.hostKeyDown(host):
		return visible(m.hostName(host)) + " does not answer: enter works when it is back."
	case ui.kind == dkPublishConfirm && m.publishing(ui.draft):
		return "Another publish of " + visible(m.label(ui.draft)) + " is in progress: enter works when it ends."
	case needsIdle && m.appBusy(ui.draft):
		return "A pass of the app is in progress: enter works when it ends."
	}
	return ""
}

// appRunsDraft reports whether an app of the config has taken the draft over: the
// containers are the app's then, and a discard leaves them alone.
func (m Model) appRunsDraft(name string) bool {
	info, ok := m.draftInfo(name)
	return ok && info.HandedOver && !info.Orphaned
}

// rollbackLoss says what a rollback of draft name destroys: the files changed since its
// last seal, with as many names as fit in room cells. It is "" when nothing changed.
func (m Model) rollbackLoss(name string, room int) string {
	st := m.draftKnown(name)
	changes := st.det.Pending
	if len(changes) == 0 {
		if known, _ := st.changesKnown(); known {
			return ""
		}
		return "What changed since the last seal is not known. Any such change is lost."
	}
	var names string
	for i, c := range changes {
		next := visible(c.Path)
		if i > 0 {
			next = names + ", " + next
		}
		if i > 0 && lipgloss.Width(next) > room {
			names += fmt.Sprintf(" and %d more", len(changes)-i)
			break
		}
		names = ansi.Truncate(next, max(1, room), "…")
	}
	return plural(len(changes), "file") + " changed since the last seal, and these changes are lost: " + names
}

// draftDialog is the open draft modal: the step's rows and the refusal, if any.
func (m Model) draftDialog() dialog {
	rl := r(m.opts.Theme)
	ui := m.draftUI
	width := dialogW
	if ui.kind == dkSealPreview {
		width = reportW
	}
	title, danger := m.draftTitle()
	mb := m.dialogBody(width, title)
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	var foot *modalBody
	keys := m.draftKeys()
	switch ui.kind {
	case dkMessage:
		mb.text(ui.text, soft)
	case dkNew:
		starters := []string{"empty", "minimal example"} // draftStarters in words
		mb.input(rl, "name", ui.text, "", ui.field == 0)
		m.hostChoice(mb, rl, ui, ui.field == 1)
		mb.choice(rl, "starter", starters[ui.start], others(starters, ui.start), ui.field == 2)
		mb.gap()
		mb.text("A folder on the host to edit. Nothing deploys until you seal it.", soft)
	case dkEditPick:
		for i, p := range ui.items {
			mb.field(pickRow(rl, visible(p), i == ui.cur, mb.w), i == ui.cur)
		}
		mb.gap()
		mb.text("Opens $VISUAL or $EDITOR on a copy. Saving writes the file back.", dim)
	case dkRollbackPick:
		for i, p := range ui.label {
			mb.field(pickRow(rl, p, i == ui.cur, mb.w), i == ui.cur)
		}
		mb.gap()
		mb.text("Restores the folder to the seal's files. Seal again to keep the history.", dim)
	case dkRollbackConfirm:
		mb.text("Restores the folder to seal "+shortHash(ui.seal)+". Files only: nothing deploys until you seal again.", soft)
		if loss := m.rollbackLoss(ui.draft, 2*mb.w); loss != "" {
			mb.gap()
			mb.text(loss, lipgloss.NewStyle().Foreground(rl.Warn))
		}
	case dkSealPreview:
		switch {
		case ui.loading:
			mb.text("checking the draft…", dim)
		case ui.preview.Token == "" && ui.err != "": // the check failed: the refusal below says why
		default:
			m.sealHead(mb, rl, ui)
			w := m.previewWidth()
			mb.add(block{w: w, lines: ui.rows.drawn(ui.preview, diffLook{w: w, indent: 2, gap: 1}, m.opts.Theme)})
		}
		if ui.sealOpen() {
			// The message stays on show under the diff.
			foot = newDialogBody(m.dialogWidth(width))
			foot.input(rl, "message", ui.text, "", true)
		}
	case dkPublish:
		history := []string{"full", "one commit"}
		mb.input(rl, "repo", ui.form[pubURL], "", ui.field == pubURL)
		mb.input(rl, "branch", ui.form[pubBranch], "", ui.field == pubBranch)
		mb.input(rl, "folder", ui.form[pubPath], "", ui.field == pubPath)
		mb.choice(rl, "history", history[btoi(ui.squash)], others(history, btoi(ui.squash)), ui.field == pubHistory)
		mb.input(rl, "message", ui.form[pubMessage], "", ui.field == pubMessage)
		mb.gap()
		mb.text("Pushes the sealed history only; unsealed edits stay out. Never forces: a branch with other history is refused.", soft)
	case dkPublishConfirm:
		mb.text("Push "+publishHistory(ui)+" to "+visible(ui.form[pubURL])+" on "+visible(ui.form[pubBranch])+"? Nothing unsealed goes.", soft)
		mb.gap()
		if ui.loading {
			mb.text("publishing…", dim)
		} else {
			mb.typeName(rl, m.label(ui.draft), ui.text)
		}
	case dkPublishResult:
		if res := ui.result; res != nil {
			mb.text(publishedText(res), soft)
			publishedEntry(mb, rl, res)
		}
	case dkAutoSyncOn:
		mb.text("Every seal of this draft then deploys on the next pass, with no person in the loop.", soft)
	case dkAppAutoSyncOn:
		to := ""
		if st, ok := m.statusOf(ui.draft); ok {
			to = " to " + visible(m.label(st.Host))
		}
		mb.text("seagull then applies every push"+to+".", soft)
	case dkFromApp:
		mb.input(rl, "name", ui.text, "", ui.field == faName)
		m.hostChoice(mb, rl, ui, ui.field == faHost)
		secretChoice(mb, rl, ui.secret, ui.field == faSecret)
		mb.gap()
		mb.text("Copies the app's folder at its deployed revision. Its ports, names and mounts must not clash with what runs there. Nothing deploys until you seal it.", soft)
	case dkClashes:
		clashBody(mb, rl, ui)
		if mb.solid() > m.dialogRoom() {
			keys = append([][2]string{{"j/k", "scroll"}}, keys...)
		}
	case dkPreviewNew, dkPreviewExpiry, dkPreviewDiscard:
		m.previewBox(mb, rl, ui)
	case dkAppForm:
		m.addFormBox(mb, rl, ui)
	case dkAppRemove:
		m.removeBox(mb, rl, ui)
	case dkCreds:
		m.credsBox(mb, rl, ui)
	case dkCredForm:
		m.credFormBox(mb, rl, ui)
	case dkCredChecked:
		m.credCheckedBox(mb, rl, ui)
	case dkCredRemove:
		m.credRemoveBox(mb, rl, ui)
	case dkSetup:
		m.setupBox(mb, rl, ui)
	case dkGitInterval:
		m.gitIntervalBox(mb, rl, ui)
	case dkDiscard:
		if info, ok := m.draftInfo(ui.draft); ok && info.Orphaned {
			mb.text("Its app is no longer in the config, so nothing else runs these containers.", soft)
		}
		if m.appRunsDraft(ui.draft) {
			mb.text("Deletes its folder and its seals. App "+visible(m.label(ui.draft))+" keeps running its containers.", soft)
		} else {
			mb.text("Stops its containers and removes them (compose down), then deletes its folder and its seals. Volumes are kept.", soft)
		}
		mb.gap()
		mb.typeName(rl, m.label(ui.draft), ui.text)
	}
	if held := m.draftHeld(); held != "" && !ui.loading {
		mb.gap()
		mb.text(held, lipgloss.NewStyle().Foreground(rl.Warn))
		keys = slices.DeleteFunc(slices.Clone(keys), func(k [2]string) bool { return k[0] == "enter" })
	}
	// On a narrow screen what enter does says more than how to move in the form.
	if len(keys) > 0 && (keys[0][0] == "tab" || keys[0][0] == "←/→") && keysWidth(keys) > mb.w {
		keys = keys[1:]
	}
	if len(keys) == 2 && keysWidth(keys) > mb.w && ui.kind == dkAppForm {
		keys[1][1] = "back"
	}
	err := ui.err
	if err != "" {
		foot = m.refusal(mb, foot, rl, ui)
	} else if ui.kind == dkAppForm && ui.chk != nil {
		err = fmt.Sprintf("check %d", ui.op) // what the check found comes into view as a refusal does
	}
	return dialog{id: fmt.Sprintf("%d|%s|%s|%s", ui.kind, ui.draft, ui.from, ui.seal), danger: danger,
		body: mb, keys: keys, err: err, foot: foot}
}

// keysWidth is the cells a key line takes.
func keysWidth(keys [][2]string) int {
	w := (len(keys) - 1) * len(hintGap)
	for _, k := range keys {
		w += lipgloss.Width(k[0] + " " + k[1])
	}
	return w
}

// refusal writes the last refusal under the body, or above the key line where it could stay
// out of view: under a message that does not scroll, or a long list, which follows its
// cursor. There it takes up to half the box. It returns the rows that do not scroll.
func (m Model) refusal(mb, foot *modalBody, rl roles, ui *draftUI) *modalBody {
	red := lipgloss.NewStyle().Foreground(rl.Danger)
	err := ui.err
	if ui.kind == dkPublishConfirm || ui.kind == dkSealPreview {
		err = maskError(err) // of a draft's files
	}
	text, room := wrapWords(visible(err), mb.w), m.dialogRoom()
	if foot == nil && (ui.picks() == 0 || mb.solid()+len(text) <= room) {
		mb.gap()
		y := len(mb.b.lines)
		for _, ln := range text {
			mb.row(red.Render(ln))
		}
		mb.refusal = mb.since(y)
		return nil
	}
	if foot == nil {
		foot = &modalBody{w: mb.w, b: block{w: mb.w}}
	}
	foot.gap()
	if most := max(1, room/2); len(text) > most {
		text = text[:most]
		text[most-1] = ansi.Truncate(text[most-1], mb.w-1, "") + "…"
	}
	for _, ln := range text {
		foot.row(red.Render(ln))
	}
	return foot
}

// secretChoice adds the field that says whether the copy reads the app's secrets. The
// file itself is never copied.
func secretChoice(mb *modalBody, rl roles, used, on bool) {
	if used {
		mb.choice(rl, "app secret", "read from the app", []string{"not used"}, on)
		return
	}
	mb.choice(rl, "app secret", "not used", []string{"read from the app"}, on)
}

// stopsOf is what a blocking clash of the list stops: the seal, or a sync for
// a preview.
func stopsOf(ui *draftUI) string {
	if ui.stops != "" {
		return ui.stops
	}
	return "seal"
}

// clashBody writes the clash list: why the check did not run (a create result), or each
// clash, the ones that block first.
func clashBody(mb *modalBody, rl roles, ui *draftUI) {
	danger, dim := lipgloss.NewStyle().Foreground(rl.Danger), lipgloss.NewStyle().Foreground(rl.Dim)
	if ui.note != "" {
		mb.text(visible(maskError(ui.note)), danger)
		return
	}
	clashes := blockingFirst(ui.clashes)
	blocks := len(clashes) > 0 && clashes[0].Blocking
	table := clashRows(rl, clashes, func(c model.DraftClash) (string, lipgloss.Style) {
		if c.Blocking {
			return "✗", danger
		}
		return "·", dim
	}, mb.w)
	for _, ln := range table {
		mb.row(ln)
	}
	if table != nil {
		clashes = nil
	}
	for _, c := range clashes {
		text := visible(maskError(c.Message))
		if c.Blocking {
			mb.marked("✗", danger, text, lipgloss.NewStyle().Foreground(rl.Text))
		} else {
			mb.marked("·", dim, text, lipgloss.NewStyle().Foreground(rl.Soft))
		}
	}
	if blocks {
		mb.gap()
		mb.text("Rename what one marked ✗ names, or the "+stopsOf(ui)+" is refused.", dim)
	}
}

// clashTone is the label of a clash and its colour: blocking in the danger
// colour, the others dim.
func clashTone(rl roles, c model.DraftClash, stops string) (string, lipgloss.Style) {
	if c.Blocking {
		return "blocks the " + stops, lipgloss.NewStyle().Foreground(rl.Danger)
	}
	return "listed", lipgloss.NewStyle().Foreground(rl.Dim)
}

// clashLines lists the first clashes of the seal preview, one row each, in columns where
// they fit and else cut to the box, then how many more there are: key lists them all.
func clashLines(mb *modalBody, rl roles, cl []model.DraftClash, key string) {
	first := cl[:min(len(cl), previewClashRows)]
	table := clashRows(rl, first, func(c model.DraftClash) (string, lipgloss.Style) {
		label, style := clashTone(rl, c, "seal")
		return label, style.Bold(true)
	}, mb.w)
	for _, ln := range table {
		mb.row(ln)
	}
	if table != nil {
		first = nil
	}
	for _, c := range first {
		label, style := clashTone(rl, c, "seal")
		mb.row(style.Bold(true).Render(label) + "  " + lipgloss.NewStyle().Foreground(rl.Text).Render(visible(c.Message)))
	}
	if n := len(cl) - previewClashRows; n > 0 {
		mb.row(lipgloss.NewStyle().Foreground(rl.Dim).Render(fmt.Sprintf("+%d more: press %s to list them all", n, key)))
	}
}

// publishedText is the commit a publish ended at.
func publishedText(res *model.PublishResult) string {
	text := "commit " + shortHash(res.Commit)
	if res.Unchanged {
		text += " (unchanged: nothing new to push)"
	}
	return text
}

// publishedEntry writes what a publish left out, and the apps: entry to paste.
func publishedEntry(mb *modalBody, rl roles, res *model.PublishResult) {
	if n := len(res.Unsealed); n > 0 {
		mb.text(fmt.Sprintf("%d unsealed change(s) left out: seal them to publish them", n), lipgloss.NewStyle().Foreground(rl.Dim))
	}
	mb.gap()
	mb.text("apps: entry to paste into config.yaml (select the lines to copy; the draft detail shows it again):", lipgloss.NewStyle().Foreground(rl.Soft))
	for _, line := range strings.Split(strings.TrimRight(res.Snippet, "\n"), "\n") {
		// YAML: its indentation is part of what is pasted.
		line = visible(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		for _, ln := range wrapWords(line, max(1, mb.w-len(indent))) {
			mb.row(indent + lipgloss.NewStyle().Foreground(rl.Text).Render(ln))
		}
	}
}

// publishHistory names the history the form chose.
func publishHistory(ui *draftUI) string {
	if ui.squash {
		return "one squash commit"
	}
	return "the full history"
}

// pickRow is one row of a pick list, the picked one with the marker.
func pickRow(rl roles, text string, picked bool, w int) block {
	seg := lipgloss.NewStyle()
	mark := seg.Render("  ")
	if picked {
		seg = seg.Background(rl.Panel)
		mark = seg.Foreground(rl.Accent).Render("▸") + seg.Render(" ")
	}
	return block{w: w, lines: []string{cellFill(mark+seg.Foreground(rl.Text).Render(text), w, seg)}}
}
