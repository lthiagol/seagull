package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// Drafts (drafts.go, draftmodal.go): a draft is a stack that is not in a repo
// yet. It shows in the sidebar under its host (DRAFTS, badge "draft"), and has a
// page of its own (draftpage.go). The keys act on the selected draft: e edits a file
// in $VISUAL/$EDITOR, S seals, R rolls back to a seal and D discards. Each writes through the backend, as an
// operation (a toast when it ends).

// draftStale is how old a draft's detail may be before the tick reads it again.
const draftStale = 3 * time.Second

// draftState is one draft's detail as the TUI last read it.
type draftState struct {
	det    model.DraftDetail
	loaded bool      // a read landed, det is set
	at     time.Time // when the last read landed (zero = stale)
	busy   bool      // a read is in flight
	err    string    // the last read's error, "" after a good one
	read   time.Time // when det was read

	// The diff on the draft's page (draftpage.go) is the last good seal preview pv, read at
	// diffAt for the state pvKey (draftDiffKey). diffKey is the state the last read was
	// started for, and diffTried when it landed.
	pv        model.SealPreview
	diffRead  bool   // pv is set
	diffDue   bool   // to read again whatever diffKey says
	diffErr   string // the last read's error, "" after a good one
	diffKey   string
	pvKey     string
	diffAt    time.Time
	diffTried time.Time
	cache     diffCache // the diff's rows
}

// setDiff keeps a seal preview as the page's diff.
func (st *draftState) setDiff(pv model.SealPreview, at time.Time) {
	st.pv, st.pvKey, st.diffRead, st.diffErr, st.diffAt, st.diffTried = pv, st.diffKey, true, "", at, at
}

// draftDetailMsg is a landed draft detail read.
type draftDetailMsg struct {
	name string
	det  model.DraftDetail
	err  error
}

// draftEditReadyMsg is a draft file fetched into a temp file for the editor.
type draftEditReadyMsg struct {
	name, path, version, orig, tmp string
	err                            error
}

// draftEditDoneMsg is the editor's exit: tmp holds the edited content.
type draftEditDoneMsg struct {
	name, path, version, orig, tmp string
	err                            error
}

// draftSaveFailedMsg is an edit that could not be written back: it is still in tmp.
type draftSaveFailedMsg struct {
	errMsg
	tmp string
}

// draftEdits are the temp files made for the editor in this session, each with the text
// it was made with. The copies of a Model share it, and so do its commands.
type draftEdits struct {
	mu    sync.Mutex
	files []draftEdit
}

type draftEdit struct{ tmp, orig string }

func (e *draftEdits) add(tmp, orig string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files = append(e.files, draftEdit{tmp: tmp, orig: orig})
}

// KeptEdits are the temp files that still hold an edit of a draft, for when the TUI has
// ended: a save that failed, or one that had not ended. A file with no edit is removed.
func (m Model) KeptEdits() []string {
	m.edits.mu.Lock()
	defer m.edits.mu.Unlock()
	var kept []string
	for _, f := range m.edits.files {
		data, err := os.ReadFile(f.tmp)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err == nil && string(data) == f.orig:
			os.Remove(f.tmp)
		default:
			kept = append(kept, f.tmp)
		}
	}
	return kept
}

// isDraft reports whether app is a draft (its status is an app's, too).
func (m Model) isDraft(app string) bool {
	for _, d := range m.snap.Drafts {
		if d.Name == app {
			return true
		}
	}
	return false
}

// draftInfo is the snapshot's entry of draft name.
func (m Model) draftInfo(name string) (model.DraftInfo, bool) {
	for _, d := range m.snap.Drafts {
		if d.Name == name {
			return d, true
		}
	}
	return model.DraftInfo{}, false
}

// hostDrafts lists the drafts of host that pass the filters, in snapshot order.
func (m Model) hostDrafts(host string) []string {
	var out []string
	for _, d := range m.snap.Drafts {
		if d.Host != host {
			continue
		}
		st := model.AppStatus{App: d.Name, Host: d.Host}
		if s, ok := m.statusOf(d.Name); ok {
			st = *s
		}
		if m.matches(&st) {
			out = append(out, d.Name)
		}
	}
	return out
}

// selectedDraft is the draft the sidebar cursor implies, "" for an app.
func (m Model) selectedDraft() string {
	if app := m.selectedApp(); m.isDraft(app) {
		return app
	}
	return ""
}

// inAppOnly is the enabled test of the draft-from-app and preview keys: the cursor
// is on the own row of an app (not a draft or a preview).
func inAppOnly(m Model) bool {
	return onAppRow(m) && !m.isDraft(m.rowApp()) && !m.isPreview(m.rowApp())
}

// inDraft is the enabled test of the draft keys: the cursor is on a draft's own row.
func inDraft(m Model) bool { return onAppRow(m) && m.isDraft(m.rowApp()) }

// draftState is the TUI's record of draft name, made on first use.
func (m *Model) draftState(name string) *draftState {
	st := m.drafts[name]
	if st == nil {
		st = &draftState{}
		m.drafts[name] = st
	}
	return st
}

// draftRead reads a draft's detail (a command: the view never reads).
func (m *Model) draftRead(name string) tea.Cmd {
	m.draftState(name).busy = true
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		det, err := backend.DraftDetail(ctx, name)
		return draftDetailMsg{name: name, det: det, err: err}
	}
}

// draftTick reads the selected draft's detail when it is new or stale, and the draft on
// show: the first tick after the Docker view or a dialog closed reads it. The page behind a
// dialog still gets its first read, and a draft's own dialog keeps it fresh: the rollback
// question names the changes that it loses.
func (m *Model) draftTick() tea.Cmd {
	name := m.selectedDraft()
	if name == "" || m.docker || m.tooSmall() {
		return nil
	}
	st := m.draftState(name)
	if st.busy || st.loaded && (m.activeOverlay() != ovNone && m.draftUI == nil || m.now().Sub(st.at) < draftStale) {
		return nil
	}
	return m.draftRead(name)
}

// invalidateDraft makes a draft's detail stale, so the next tick reads it.
func (m *Model) invalidateDraft(name string) {
	if st := m.drafts[name]; st != nil {
		st.at = time.Time{}
	}
}

// draftMsg handles the draft messages: a detail read, a seal preview, an
// editor fetch and an editor exit.
func (m Model) draftMsg(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case draftDetailMsg:
		st := m.drafts[msg.name]
		if st == nil {
			return m, nil // the draft left meanwhile
		}
		st.busy = false
		st.at = m.now()
		if msg.err != nil {
			st.err = wireErr(msg.err)
			return m, nil
		}
		if st.err != "" && st.diffErr != "" {
			st.diffDue = true // what stopped both reads is over
		}
		st.err, st.read = "", st.at
		// Files, pending paths and the snippet are drawn through visible(),
		// which shows hidden characters as warnings; scrub only the rest.
		det := msg.det
		det.Info = scrubbed(det.Info)
		det.Seals = slices.Clone(det.Seals)
		for i := range det.Seals {
			det.Seals[i].Hash = wireText(det.Seals[i].Hash)
		}
		st.det = det
		st.loaded = true
		return m, nil

	case draftDiffMsg:
		m.draftDiffLanded(msg)
		return m, nil

	case draftPreviewMsg:
		m.previewLanded(msg)
		return m, nil

	case draftCreatedMsg:
		msg.info = scrubbed(msg.info)
		m.invalidateDraft(msg.info.Name)
		if msg.err != nil {
			cmd := tea.Batch(m.finishOp(msg.op, "", msg.err), m.requestRead())
			return m, cmd
		}
		text := "draft " + msg.info.Name + " created from " + msg.from + ": nothing clashes"
		switch n := len(msg.info.Clashes); {
		case msg.info.ClashNote != "":
			text = "draft " + msg.info.Name + " created from " + msg.from + ": " + maskError(msg.info.ClashNote)
			m.openDraftUI(&draftUI{kind: dkClashes, draft: msg.info.Name, note: msg.info.ClashNote})
		case n > 0:
			text = fmt.Sprintf("draft %s created from %s: %d clash(es), the seal checks them", msg.info.Name, msg.from, n)
			m.openDraftUI(&draftUI{kind: dkClashes, draft: msg.info.Name, clashes: msg.info.Clashes})
		}
		cmd := tea.Batch(m.finishOp(msg.op, text, nil), m.requestRead())
		return m, cmd

	case draftEditReadyMsg:
		if msg.err != nil {
			m.editing = ""
			m.setMsg(wireErr(msg.err), true)
			return m, nil
		}
		if m.keysTaken() || m.docker || m.selectedDraft() != msg.name {
			// The editor would take the keys meant for what is on the screen now.
			m.editing = ""
			os.Remove(msg.tmp)
			m.setMsg(msg.path+" was not opened, as you went on to something else: press e on it again", false)
			return m, nil
		}
		if strings.HasPrefix(m.msg, "reading ") {
			m.setMsg("", false) // it is read
		}
		argv := editorCommand()
		c := exec.Command(argv[0], append(argv[1:], msg.tmp)...)
		return m, tea.ExecProcess(c, func(err error) tea.Msg {
			return draftEditDoneMsg{name: msg.name, path: msg.path, version: msg.version, orig: msg.orig, tmp: msg.tmp, err: err}
		})

	case draftEditDoneMsg:
		m.editing = ""
		return m.editDone(msg)

	case draftSaveFailedMsg:
		delete(m.busy, msg.app)
		cmd := m.editKept(msg.op, msg.err, msg.tmp)
		return m, cmd

	case draftPublishDoneMsg:
		// Only the dialog that sent it shows the reply; the toast and the log always do.
		ui := m.draftUI
		open := ui != nil && ui.kind == dkPublishConfirm && ui.op == msg.op
		m.invalidateDraft(msg.name)
		if msg.err != nil {
			text := maskError(wireErr(msg.err)) // it may quote the draft's files
			if open {
				ui.loading, ui.err, ui.text = false, text, ""
			}
			cmd := tea.Batch(m.finishOp(msg.op, "", errors.New(text)), m.requestRead())
			return m, cmd
		}
		res := msg.res // Snippet is drawn through visible()
		res.Commit = wireText(res.Commit)
		if open {
			ui.loading, ui.kind, ui.result, ui.text, ui.err = false, dkPublishResult, &res, "", ""
		}
		if op := m.opByID(msg.op); op != nil {
			op.published = &res
		}
		cmd := tea.Batch(m.finishOp(msg.op, publishedText(&res), nil), m.requestRead())
		return m, cmd
	}
	return m, nil
}

// editorCommand is $VISUAL, else $EDITOR, else vi, split into words.
func editorCommand() []string {
	for _, v := range []string{os.Getenv("VISUAL"), os.Getenv("EDITOR")} {
		if f := strings.Fields(v); len(f) > 0 {
			return f
		}
	}
	return []string{"vi"}
}

// draftOp logs a draft operation as verb on name and runs it; its toast says
// how it ended.
func (m *Model) draftOp(verb, name string, run func(context.Context) error) tea.Cmd {
	op := m.startOp(verb, name)
	return m.actionCmd(op, name, run)
}

// editDone writes the edited file back when the editor changed it. The temp file goes
// when nothing changed or the write was good: until then it is the only copy of the edit.
func (m Model) editDone(msg draftEditDoneMsg) (Model, tea.Cmd) {
	data, rerr := os.ReadFile(msg.tmp)
	if rerr == nil && string(data) == msg.orig {
		os.Remove(msg.tmp)
		if msg.err != nil {
			m.setMsg("editor: "+msg.err.Error(), true)
		} else {
			m.setMsg("no changes to "+msg.path, false)
		}
		return m, nil
	}
	if rerr != nil {
		m.setMsg(rerr.Error(), true) // it names the file
		return m, nil
	}
	if msg.err != nil {
		cmd := m.editKept(m.startOp("edit", msg.name), fmt.Errorf("editor: %w", msg.err), msg.tmp)
		return m, cmd
	}
	backend := m.backend
	content, name, path, version, tmp := string(data), msg.name, msg.path, msg.version, msg.tmp
	write := m.draftOp("edit", name, func(ctx context.Context) error {
		if !utf8.ValidString(content) { // on the wire it would be another text
			return errors.New(path + " is not UTF-8 text")
		}
		if _, err := backend.DraftWrite(ctx, name, path, content, version); err != nil {
			return err
		}
		os.Remove(tmp)
		return nil
	})
	return m, func() tea.Msg {
		done := write()
		if failed, ok := done.(errMsg); ok {
			return draftSaveFailedMsg{errMsg: failed, tmp: tmp}
		}
		return done
	}
}

// editKept ends operation op as an edit that was not saved, and says where the edit is:
// in a dialog, on the toast and in the operation's record.
func (m *Model) editKept(op int, err error, tmp string) tea.Cmd {
	cmd := m.finishOp(op, "", err)
	// The path comes after the masking, which can cut the rest of a line.
	text := maskError(wireErr(err)) + " · your edit is in " + tmp
	if e := m.opByID(op); e != nil {
		e.text = text
		m.toasts[len(m.toasts)-1].detail = text
	}
	m.setMsg(text, true)
	// In a dialog too: a toast goes away, and a failing read replaces the last message.
	m.openDraftUI(&draftUI{kind: dkMessage, text: ansi.Strip(m.msg)})
	return cmd
}

// draftPickEdit edits the file under the cursor of the draft's page, else opens the
// list of its files. While a file is being read for the editor it only says so.
func (m *Model) draftPickEdit() tea.Cmd {
	if m.editing != "" {
		m.setMsg("reading "+m.editing+"…", false)
		return nil
	}
	name := m.selectedDraft()
	if info, ok := m.draftInfo(name); ok && info.HandedOver {
		m.setMsg(handedOverText(name), false)
		return nil
	}
	st := m.draftState(name)
	if path := m.draftRowPicked(name, draftFileRow); path != "" {
		if slices.Contains(st.files(), draftFile{path: path, kind: "removed"}) {
			m.setMsg(visible(path)+" is removed: there is nothing to edit", false)
			return nil
		}
		return m.draftEditFetch(name, path)
	}
	var files []string
	for _, f := range st.det.Files {
		if !f.Dir {
			files = append(files, f.Path)
		}
	}
	if len(files) == 0 {
		m.setMsg("no files in draft "+name+" yet", false)
		return nil
	}
	m.draftUI = &draftUI{kind: dkEditPick, draft: name, items: files}
	return nil
}

// draftEditFetch reads a draft file into a temp file for the editor.
func (m *Model) draftEditFetch(name, path string) tea.Cmd {
	m.editing = path
	m.setMsg("reading "+path+"…", false)
	backend, ctx, edits := m.backend, m.ctx, m.edits
	return func() tea.Msg {
		f, err := backend.DraftRead(ctx, name, path)
		if err != nil {
			return draftEditReadyMsg{name: name, path: path, err: err}
		}
		tmp, err := writeTemp(path, f.Content)
		if err == nil {
			edits.add(tmp, f.Content)
		}
		return draftEditReadyMsg{name: name, path: path, version: f.Version, orig: f.Content, tmp: tmp, err: err}
	}
}

// writeTemp writes content to a new 0600 temp file named after path. The name has
// only plain characters and is short, as messages show it.
func writeTemp(path, content string) (string, error) {
	base := strings.Map(func(r rune) rune {
		if r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r)) {
			return r
		}
		return '_'
	}, filepath.Base(path))
	base = base[max(0, len(base)-64):]
	f, err := os.CreateTemp("", "seagull-draft-*-"+base)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
