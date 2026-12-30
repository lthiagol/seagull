//go:build !notui

package setup

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/plaintext"
	"github.com/lthiagol/seagull/internal/theme"
	"github.com/lthiagol/seagull/internal/tui"
)

type phase int

const (
	phAsk          phase = iota // a pending step shows its commands
	phChecking                  // its check runs
	phRunning                   // its commands run
	phFailed                    // a step failed: its output, r retry
	phForm                      // the token form
	phTokenExists               // the host already has a token: r replace
	phTokenBlocked              // the token check found problems
	phTokenKept                 // credentials are saved: r replace, enter next
	phDone
)

// Token form fields.
const (
	fHost = iota
	fUser
	fToken
	fRepo
	fFields
)

var fieldNames = [fFields]string{"host", "username", "token", "test repo"}

// runMsg is a step's run that ended.
type runMsg struct {
	out string
	err error
}

// checkedMsg is the current step's check that ended.
type checkedMsg struct{ c Check }

// tokenMsg is the token step's list, check and save that ended.
type tokenMsg struct {
	exists bool
	chk    model.CredCheck
	saved  bool
	err    error
}

// Model is the setup wizard (layout A: the wizard gull left, the steps right).
type Model struct {
	ctx    context.Context
	cancel context.CancelFunc // quit stops a running check or command
	env    *Env
	steps  []Step
	states []State
	notes  []string
	check  Check // the current step's
	cur    int
	ph     phase
	out    string // the failed step's output, or the token check's lines

	field   int
	form    [fFields]string
	replace bool
	theme   string
	// quitting: q or ctrl+c came while a command ran; quit once it returns
	// (killing it could leave a half-written file).
	quitting bool
}

// NewModel is the wizard over steps (Steps() for real).
// Init runs the first check.
func NewModel(ctx context.Context, e *Env, steps []Step) Model {
	ctx, cancel := context.WithCancel(ctx)
	return Model{ctx: ctx, cancel: cancel, env: e, steps: steps, states: make([]State, len(steps)), notes: make([]string, len(steps)), theme: theme.Macchiato, ph: phChecking}
}

func (m Model) Init() tea.Cmd { return m.checkCmd() }

// States are the steps' states as shown.
func (m Model) States() []State { return append([]State(nil), m.states...) }

// advance checks the step at cur off Update (one check at a time; checked
// moves on), or ends the wizard past the last step.
func (m *Model) advance() tea.Cmd {
	for m.cur < len(m.steps) {
		if _, ok := m.steps[m.cur].(TokenStep); ok && !m.serviceUp() {
			m.states[m.cur], m.notes[m.cur] = Skipped, "skipped: the service is not answering"
			m.cur++
			continue
		}
		m.ph = phChecking
		return m.checkCmd()
	}
	m.ph = phDone
	return nil
}

func (m Model) checkCmd() tea.Cmd {
	if m.cur >= len(m.steps) {
		return nil
	}
	step, ctx, env := m.steps[m.cur], m.ctx, m.env
	return func() tea.Msg { return checkedMsg{CheckStep(ctx, env, step)} }
}

// checked takes the current step's check: done and skipped steps move on,
// the rest wait for the user.
func (m Model) checked(c Check) (Model, tea.Cmd) {
	c.Note = plaintext.Text(c.Note)
	m.check = c
	m.notes[m.cur] = plaintext.Value(c.Note)
	if _, ok := m.steps[m.cur].(TokenStep); ok {
		if c.State == Done {
			m.states[m.cur], m.ph = Done, phTokenKept
		} else {
			m.notes[m.cur] = ""
			m.ph, m.field = phForm, fHost
		}
		return m, nil
	}
	switch c.State {
	case Done, Skipped:
		m.states[m.cur] = c.State
		m.cur++
		cmd := m.advance()
		return m, cmd
	case Failed, Unknown:
		m.states[m.cur], m.ph, m.out = Failed, phFailed, c.Note
		return m, nil
	}
	m.states[m.cur], m.ph = Pending, phAsk
	return m, nil
}

// next marks the current step st and checks the following one.
func (m Model) next(st State, note string) (Model, tea.Cmd) {
	m.states[m.cur] = st
	if note != "" {
		m.notes[m.cur] = note
	}
	m.cur++
	cmd := m.advance()
	return m, cmd
}

// quit wipes the token and stops whatever runs.
func (m Model) quit() (Model, tea.Cmd) {
	m.wipe()
	if m.cancel != nil {
		m.cancel()
	}
	return m, tea.Quit
}

// serviceUp reports whether the service step is ✓ this run.
func (m Model) serviceUp() bool {
	for i, s := range m.steps {
		if _, ok := s.(serviceStep); ok {
			return m.states[i] == Done
		}
	}
	return false
}

// wipe drops the token: after a save, a skip or a quit.
func (m *Model) wipe() { m.form[fToken] = "" }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case runMsg:
		if m.quitting {
			return m.quit()
		}
		if msg.err != nil {
			m.states[m.cur], m.ph = Failed, phFailed
			m.out = strings.TrimRight(msg.out, "\n")
			if m.out != "" {
				m.out += "\n"
			}
			m.out = plaintext.Text(m.out + msg.err.Error())
			return m, nil
		}
		return m.next(Done, "")
	case checkedMsg:
		return m.checked(msg.c)
	case tokenMsg:
		if m.quitting {
			return m.quit()
		}
		return m.tokenDone(msg)
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.PasteMsg:
		if m.ph == phForm {
			m.form[m.field] += pasteLine(msg.Content)
		}
	}
	return m, nil
}

// pasteLine is pasted text for a one-line field: control characters
// (newlines included) dropped, so a token copied with its newline still fits.
func pasteLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func (m Model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if m.ph == phRunning && (k == "q" || k == "ctrl+c") {
		// A second ctrl+c kills the command.
		if m.quitting && k == "ctrl+c" {
			return m.quit()
		}
		m.quitting = true
		return m, nil
	}
	if k == "ctrl+c" {
		return m.quit()
	}
	switch m.ph {
	case phForm:
		return m.formKey(msg)
	case phDone:
		return m, tea.Quit
	case phRunning, phChecking:
		if k == "q" {
			return m.quit()
		}
		return m, nil
	case phTokenKept:
		switch k {
		case "q":
			return m.quit()
		case "r":
			m.replace, m.ph, m.field = true, phForm, fHost
		case "enter":
			return m.next(Done, "")
		}
		return m, nil
	}
	switch k {
	case "q":
		return m.quit()
	case "s":
		m.wipe()
		if m.ph == phTokenExists {
			// The host has a token already: keeping it is the step done.
			return m.next(Done, strings.TrimSpace(m.form[fHost])+" already has a token")
		}
		return m.next(Skipped, "")
	case "y":
		if m.ph == phAsk {
			m.ph = phRunning
			step, ctx, env, c := m.steps[m.cur], m.ctx, m.env, m.check
			return m, func() tea.Msg {
				out, err := step.Run(ctx, env, c)
				return runMsg{out: out, err: err}
			}
		}
	case "r":
		switch m.ph {
		case phFailed:
			cmd := m.advance()
			return m, cmd
		case phTokenExists:
			m.replace = true
			return m, m.submit()
		case phTokenBlocked:
			m.ph = phForm
		}
	}
	return m, nil
}

func (m Model) formKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.wipe()
		return m.next(Skipped, "")
	case "tab", "down":
		m.field = (m.field + 1) % fFields
	case "shift+tab", "up":
		m.field = (m.field + fFields - 1) % fFields
	case "enter":
		if m.field < fFields-1 {
			m.field++
			return m, nil
		}
		return m, m.submit()
	case "backspace":
		f := m.form[m.field]
		if f != "" {
			_, n := utf8.DecodeLastRuneInString(f)
			m.form[m.field] = f[:len(f)-n]
		}
	default:
		if msg.Text != "" {
			m.form[m.field] += msg.Text
		}
	}
	return m, nil
}

// submit lists the credentials (a host already there is done unless
// replace), checks the spec and saves it when the check passes.
func (m *Model) submit() tea.Cmd {
	m.ph = phRunning
	spec := model.CredSpec{Host: strings.TrimSpace(m.form[fHost]), Username: strings.TrimSpace(m.form[fUser]), Token: m.form[fToken], TestRepo: strings.TrimSpace(m.form[fRepo])}
	ctx, env, replace := m.ctx, m.env, m.replace
	return func() tea.Msg {
		b := env.Backend(env.P(SocketPath))
		if !replace {
			creds, err := b.Credentials(ctx)
			if err != nil {
				return tokenMsg{err: err}
			}
			for _, c := range creds {
				if strings.EqualFold(c.Host, spec.Host) {
					return tokenMsg{exists: true}
				}
			}
		}
		chk, err := b.CheckCredential(ctx, spec)
		if err != nil || !chk.OK {
			return tokenMsg{chk: chk, err: err}
		}
		chk, err = b.SaveCredential(ctx, spec)
		return tokenMsg{chk: chk, err: err, saved: err == nil && chk.OK}
	}
}

func (m Model) tokenDone(msg tokenMsg) (Model, tea.Cmd) {
	host := strings.TrimSpace(m.form[fHost])
	var lines []string
	if msg.chk.TestedRepo != "" {
		lines = append(lines, "tested: "+msg.chk.TestedRepo)
	}
	for _, n := range msg.chk.Notes {
		lines = append(lines, "note: "+n)
	}
	for _, p := range msg.chk.Problems {
		lines = append(lines, "✗ "+p)
	}
	if msg.err != nil {
		lines = append(lines, "✗ "+msg.err.Error())
	}
	m.out = plaintext.Text(strings.Join(lines, "\n"))
	switch {
	case msg.exists:
		m.ph = phTokenExists
	case msg.saved:
		m.wipe()
		return m.next(Done, "saved for "+host)
	default:
		m.ph = phTokenBlocked
	}
	return m, nil
}

func (m Model) View() tea.View {
	v := tea.NewView(m.Render())
	return v
}

// Render is the wizard screen as text: the gull left of the steps.
func (m Model) Render() string {
	op := m.env.SudoUser
	if op == "" {
		op = "none"
	}
	bold := lipgloss.NewStyle().Bold(true)
	right := []string{bold.Render("seagull setup") + "  (operator: " + op + ")", ""}
	for i, s := range m.steps {
		mark := m.states[i].Mark()
		if i == m.cur && m.ph != phDone && m.states[i] != Failed {
			mark = "▸"
		}
		line := fmt.Sprintf("%s %d %s", mark, i+1, s.Name())
		if m.notes[i] != "" && (i != m.cur || m.states[i] != Pending) {
			line += ": " + m.notes[i]
		}
		right = append(right, line)
		if i == m.cur {
			right = append(right, m.current()...)
		}
	}
	if m.ph == phDone {
		right = append(right, "", m.summary(), "attach with: seagull --attach", "any key quits")
	}
	left := tui.WizardGull(m.theme)
	w := 0
	if len(left) > 0 {
		w = lipgloss.Width(left[0])
	}
	var b strings.Builder
	for i := 0; i < max(len(left), len(right)); i++ {
		l := strings.Repeat(" ", w)
		if i < len(left) {
			l = left[i]
		}
		r := ""
		if i < len(right) {
			r = right[i]
		}
		b.WriteString(l + "  " + r + "\n")
	}
	return b.String()
}

// current is the lines under the current step.
func (m Model) current() []string {
	const pad = "    "
	var out []string
	switch m.ph {
	case phAsk:
		out = append(out, pad+"will run:")
		for _, c := range m.check.Cmds {
			out = append(out, pad+"  "+c.String())
		}
		if m.check.Note != "" {
			out = append(out, pad+m.check.Note)
		}
		out = append(out, pad+"y run · s skip · q quit")
	case phRunning:
		if m.quitting {
			out = append(out, pad+"finishing "+m.steps[m.cur].Name()+"… then quitting", pad+"ctrl+c again kills it")
		} else {
			out = append(out, pad+"running…")
		}
	case phChecking:
		out = append(out, pad+"checking…")
	case phTokenKept:
		for _, h := range strings.Split(m.check.Note, "; ") {
			out = append(out, pad+"✓ git token: "+h)
		}
		out = append(out, pad+"r replace · enter next")
	case phFailed:
		for _, ln := range strings.Split(m.out, "\n") {
			out = append(out, pad+ln)
		}
		out = append(out, pad+"r retry · s skip · q quit")
	case phForm:
		for i := 0; i < fFields; i++ {
			val := m.form[i]
			if i == fToken {
				val = strings.Repeat("•", utf8.RuneCountInString(val))
			}
			cur := " "
			if i == m.field {
				cur = ">"
			}
			out = append(out, fmt.Sprintf("%s%s %-9s %s", pad, cur, fieldNames[i], val))
		}
		out = append(out, pad+"enter next · tab field · esc skip")
	case phTokenExists:
		out = append(out, pad+strings.TrimSpace(m.form[fHost])+" already has a token", pad+"r replace · s skip · q quit")
	case phTokenBlocked:
		for _, ln := range strings.Split(m.out, "\n") {
			out = append(out, pad+ln)
		}
		out = append(out, pad+"nothing saved", pad+"r retry · s skip · q quit")
	}
	return out
}

func (m Model) summary() string {
	var done, skipped, failed int
	for _, s := range m.states {
		switch s {
		case Done:
			done++
		case Skipped:
			skipped++
		case Failed:
			failed++
		}
	}
	return fmt.Sprintf("done: %d ✓, %d skipped, %d failed", done, skipped, failed)
}
