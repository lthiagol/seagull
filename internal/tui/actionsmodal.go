package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The actions dialog (a): what can run now on the containers of one app, by the
// snapshot, a row each. The cursor is on an action, not on a place: enter never runs
// another one than the row that was highlighted.

// lifecycleActions are the actions in the order the dialog lists them, each with its
// key.
var lifecycleActions = []struct{ key, action string }{
	{"r", "restart"}, {"s", "stop"}, {"p", "pause"}, {"t", "start"}, {"u", "unpause"},
}

// actionNameW is the cells of an action's name and the gap after it.
const actionNameW = 10

// crew is the containers of an app that a lifecycle action reaches, by state. up has
// those that restart now too.
type crew struct{ all, up, restarting, paused, down []string }

// serviceGone reports whether the service has left the compose file: the diff removes
// all of its containers. Of a service in the file it removes the extra replicas alone.
// One whose profile is inactive is in the file and has no diff: the daemon marks its
// containers. An older daemon does not, and then the diff alone tells.
func serviceGone(st *model.AppStatus, service string) bool {
	if slices.ContainsFunc(st.Live, func(ctr model.Container) bool { return ctr.Service == service && ctr.Undesired }) {
		return true
	}
	return st.Diff != nil && !slices.ContainsFunc(st.Live, func(ctr model.Container) bool {
		return ctr.Service == service && !slices.ContainsFunc(st.Diff.Items, func(it model.DiffItem) bool {
			return it.Type == model.DiffRemove && it.Container == ctr.Name
		})
	})
}

// crewOf is the app's crew. An action names the services of the compose file, so it
// reaches their extra replicas, and no container of a service that has left the file
// or whose profile is inactive.
func crewOf(st *model.AppStatus) crew {
	var c crew
	for _, ctr := range st.Live {
		if serviceGone(st, ctr.Service) {
			continue
		}
		name := visible(ctr.Name)
		c.all = append(c.all, name)
		switch ctr.State {
		case "restarting":
			c.up, c.restarting = append(c.up, name), append(c.restarting, name)
		case "running":
			c.up = append(c.up, name)
		case "paused":
			c.paused = append(c.paused, name)
		default:
			c.down = append(c.down, name)
		}
	}
	return c
}

// crewKnown reports whether the snapshot says which containers the app has now.
func (m Model) crewKnown(st *model.AppStatus) bool {
	return !liveUnknown(st) && !m.hostKeyDown(st.Host)
}

// actionRow is an action that can run now, and what it does.
type actionRow struct{ key, action, what string }

// actionRows are the actions that can run now on the dialog's app, and the text above
// them.
func (m Model) actionRows() (rows []actionRow, text string) {
	st, ok := m.statusOf(m.actionsFor)
	if !ok {
		return nil, "seagull has no app of this name any more."
	}
	if info, ok := m.draftInfo(st.App); ok && info.Seals == 0 && !info.HandedOver {
		return nil, "No containers: the draft is not sealed yet. S seals it on its page, then s creates them."
	}
	c, known := crewOf(st), m.crewKnown(st)
	switch {
	case !known && m.hostKeyDown(st.Host):
		return nil, "Nothing can run now: " + visible(m.hostName(st.Host)) + " does not answer."
	case m.appBusy(st.App):
		return nil, "Nothing can run now: a pass of the app is in progress. The actions are back when it ends."
	case !known && st.Sync == model.SyncError:
		text = "The containers are not known: the last pass failed."
	case !known:
		text = "The containers are not known: the app was never checked."
	case len(c.all) == 0 && st.Paused:
		return nil, "No containers yet, and s (sync) is refused until you press P: then it creates them on the app's page."
	case len(c.all) == 0:
		return nil, "No containers yet: s creates them on the app's page."
	default:
		text = crewText(c)
	}
	for _, a := range lifecycleActions {
		what := unknownWhat[a.action]
		if known {
			what = c.what(a.action)
		}
		if what != "" {
			rows = append(rows, actionRow{a.key, a.action, what})
		}
	}
	holds := slices.ContainsFunc(rows, func(a actionRow) bool { return a.action == "stop" })
	switch {
	case st.AutoSync && st.Paused:
		text += " Auto-sync is held: P resumes it."
	case st.AutoSync && holds:
		hold := "stop also holds it"
		if actionIndex(rows, "pause") >= 0 {
			hold = "stop and pause also hold it"
		}
		text += " Auto-sync is on: " + hold + " until you press P."
	}
	return rows, text
}

// unknownWhat is what each action does where the containers are not known.
var unknownWhat = map[string]string{
	"restart": "stops and starts the containers", "stop": "stops the containers, keeps them",
	"pause": "freezes them in memory", "start": "starts what is stopped", "unpause": "goes on with what is paused",
}

// crewText says how many of the containers run, and what the others do.
func crewText(c crew) string {
	n, up := len(c.all), len(c.up)
	be := func(n int, state string) string {
		if n == 1 {
			return "1 is " + state
		}
		return fmt.Sprintf("%d are %s", n, state)
	}
	var rest []string
	if len(c.down) > 0 {
		rest = append(rest, be(len(c.down), "stopped"))
	}
	if len(c.paused) > 0 {
		rest = append(rest, be(len(c.paused), "paused"))
	}
	switch {
	case n == 1 && up == 1:
		return "The container runs now."
	case n == 1:
		return "The container" + strings.TrimPrefix(rest[0], "1") + "."
	case up == n:
		return fmt.Sprintf("%d containers run now.", n)
	case up == 0:
		return "No container runs now: " + strings.Join(rest, ", ") + "."
	case up == 1:
		return fmt.Sprintf("1 of %d containers runs now: %s.", n, strings.Join(rest, ", "))
	}
	return fmt.Sprintf("%d of %d containers run now: %s.", up, n, strings.Join(rest, ", "))
}

// what is what the action does to the containers, "" when it has nothing to do.
func (c crew) what(action string) string {
	all := len(c.all)
	// some is n of the containers: with the noun, and without it.
	some := func(n int) (long, short string) {
		switch {
		case n < all:
			s := fmt.Sprintf("%d of %d", n, all)
			return s, s
		case all == 1:
			return "the container", "it"
		case all == 2:
			return "both containers", "both"
		}
		s := fmt.Sprintf("all %d", all)
		return s + " containers", s
	}
	switch action {
	case "restart": // it starts the stopped ones too
		if len(c.up) > 0 {
			long, _ := some(all)
			return "stops and starts " + long
		}
	case "stop":
		if len(c.up) > 0 {
			_, short := some(len(c.up) + len(c.paused))
			if all == 1 {
				return "stops it, keeps the container"
			}
			return "stops " + short + ", keeps the containers"
		}
	// Docker refuses to pause one that is paused or restarting, to start a paused one and
	// to unpause one that runs; the action then fails.
	case "pause":
		if len(c.up) > 0 && len(c.paused) == 0 && len(c.restarting) == 0 {
			_, short := some(len(c.up))
			return "freezes " + short + " in memory"
		}
	case "start":
		if len(c.down) > 0 && len(c.paused) == 0 {
			long, _ := some(len(c.down))
			return "starts " + long
		}
	case "unpause":
		if len(c.paused) > 0 && len(c.up) == 0 {
			long, _ := some(len(c.paused))
			return "goes on with " + long
		}
	}
	return ""
}

// whyNot is why the action has nothing to do, or would be refused.
func (c crew) whyNot(action string) string {
	switch {
	case action != "start" && action != "unpause" && len(c.up) == 0:
		return "nothing runs"
	case action == "start" && len(c.down) == 0:
		return "nothing is stopped"
	case action == "unpause" && len(c.paused) == 0:
		return "nothing is paused"
	case action == "unpause":
		return "something runs"
	case len(c.paused) > 0:
		return "something is paused"
	}
	return "something is restarting"
}

// notListed says why the actions that rows leaves out are not there, "" with none left
// out. Actions with one reason share it.
func (m Model) notListed(rows []actionRow) string {
	st, ok := m.statusOf(m.actionsFor)
	if !ok {
		return ""
	}
	c := crewOf(st)
	var names []string // of the actions with the reason why
	var out []string
	why := ""
	flush := func() {
		if len(names) > 0 {
			out = append(out, namesText(names)+" ("+why+")")
		}
		names = nil
	}
	for _, a := range lifecycleActions {
		if actionIndex(rows, a.action) >= 0 {
			continue
		}
		reason := c.whyNot(a.action)
		if why == "nothing is stopped" && reason == "nothing is paused" {
			why, reason = "nothing is stopped or paused", "nothing is stopped or paused"
		}
		if reason != why {
			flush()
			why = reason
		}
		names = append(names, a.key+" "+a.action)
	}
	if flush(); len(out) == 0 {
		return ""
	}
	return "Not now: " + strings.Join(out, ", ")
}

// actionIndex is the row of an action, -1 when it is not listed.
func actionIndex(rows []actionRow, action string) int {
	return slices.IndexFunc(rows, func(a actionRow) bool { return a.action == action })
}

// openActions opens the dialog for the app the keys act on, on its first action.
func (m *Model) openActions() {
	name := m.actionable()
	if name == "" {
		return
	}
	m.actionsOpen, m.actionsFor, m.actionsCur = true, name, ""
	m.moveActions(0)
}

// moveActions puts the cursor on row i, clamped; with no rows it stays.
func (m *Model) moveActions(i int) {
	if rows, _ := m.actionRows(); len(rows) > 0 {
		m.actionsCur = rows[clamp(i, 0, len(rows)-1)].action
	}
}

// settleActions runs after every message: when the highlighted action is gone the
// cursor is on none until a key moves it. While a pass runs no action is listed, and
// that says nothing about the highlighted one.
func (m *Model) settleActions() {
	if m.actionsOpen && m.actionsCur != "" && !m.appBusy(m.actionsFor) {
		if rows, _ := m.actionRows(); actionIndex(rows, m.actionsCur) < 0 {
			m.actionsCur = ""
		}
	}
}

// handleActionsKey: j/k and the arrows move, enter runs the highlighted action, a
// letter runs its own; esc and q close. Other keys, and the letter of an action that is
// not listed, do nothing.
func (m Model) handleActionsKey(key string) (Model, tea.Cmd) {
	rows, _ := m.actionRows()
	cur := actionIndex(rows, m.actionsCur)
	switch key {
	case "esc", "q":
		m.actionsOpen = false
	case "down", "j":
		m.moveActions(cur + 1)
	case "up", "k":
		if cur < 0 {
			cur = len(rows)
		}
		m.moveActions(cur - 1)
	case "enter":
		return m.runAction(m.actionsCur)
	default:
		for _, a := range rows {
			if a.key == key {
				return m.runAction(a.action)
			}
		}
	}
	return m, nil
}

// clickAction is a click on the row of an action: it selects the row, and runs the
// selected one.
func (m Model) clickAction(action string) (Model, tea.Cmd) {
	if m.actionsCur == action {
		return m.runAction(action)
	}
	if rows, _ := m.actionRows(); actionIndex(rows, action) >= 0 {
		m.actionsCur = action
	}
	return m, nil
}

// runAction runs a listed action on the dialog's app. stop asks for confirmation; the
// rest dispatch directly.
func (m Model) runAction(action string) (Model, tea.Cmd) {
	if rows, _ := m.actionRows(); actionIndex(rows, action) < 0 {
		return m, nil
	}
	m.actionsOpen = false
	if action == "stop" {
		m.confirm = &confirmState{app: m.actionsFor, action: action}
		return m, nil
	}
	cmd := m.lifecycle(m.actionsFor, action)
	return m, cmd
}

// lifecycle runs a lifecycle action on app as a logged operation.
func (m *Model) lifecycle(app, action string) tea.Cmd {
	backend := m.backend
	m.markBusy(app)
	op := m.startOp(action, app)
	return m.actionCmd(op, app, func(ctx context.Context) error {
		return backend.Lifecycle(ctx, app, action)
	})
}

// actionsDialog draws the dialog: how the containers are, a row per action, and why
// the other actions are not there.
func (m Model) actionsDialog() dialog {
	sty := newOvStyles(r(m.opts.Theme))
	mb := m.dialogBody(dialogW, "Actions · "+m.hostSlash(m.actionsFor))
	rows, text := m.actionRows()
	mb.text(text, sty.soft)
	d := dialog{id: m.actionsFor, body: mb, keys: [][2]string{{"esc", "close"}}}
	if len(rows) == 0 {
		return d
	}
	mb.gap()
	for _, a := range rows {
		mb.field(m.actionBlock(a, a.action == m.actionsCur, mb.w), a.action == m.actionsCur)
	}
	if rest := m.notListed(rows); rest != "" {
		mb.gap()
		for _, ln := range wrapWords(rest, max(1, mb.w-2)) {
			mb.row("  " + sty.dim.Render(ln))
		}
	}
	d.keys = [][2]string{{"↑/↓", "move"}, {"enter", "run"}, {"esc", "cancel"}}
	return d
}

// actionBlock is an action's row, on more lines where what it does is longer than its
// column.
func (m Model) actionBlock(a actionRow, picked bool, w int) block {
	rl := r(m.opts.Theme)
	seg, mark := lipgloss.NewStyle(), "  "
	if picked {
		seg, mark = seg.Background(rl.Panel), "▸ "
	}
	lead := seg.Foreground(rl.Accent).Render(mark) + seg.Bold(true).Foreground(rl.Accent).Render(a.key) + seg.Render(" ") +
		cellFill(seg.Bold(picked).Foreground(rl.Text).Render(a.action), actionNameW, seg)
	leadW := lipgloss.Width(lead)
	out := block{w: w}
	for _, ln := range wrapWords(a.what, max(1, w-leadW)) {
		out.lines = append(out.lines, cellFill(lead+seg.Foreground(rl.Soft).Render(ln), w, seg))
		lead = seg.Render(strings.Repeat(" ", leadW))
	}
	out.hits = []hit{{id: "action:" + a.action, x: 0, y: 0, w: w, h: len(out.lines)}}
	return out
}
