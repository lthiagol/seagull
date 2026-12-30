//go:build !notui

package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// press sends one message and runs the commands that follow (checks, runs),
// feeding each message back until none is left or the wizard quits.
func press(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	upd, cmd := m.Update(msg)
	m = upd.(Model)
	return drain(m, cmd)
}

func drain(m Model, cmd tea.Cmd) Model {
	for cmd != nil {
		msg := cmd()
		if _, quit := msg.(tea.QuitMsg); quit || msg == nil {
			return m
		}
		var upd tea.Model
		upd, cmd = m.Update(msg)
		m = upd.(Model)
	}
	return m
}

// start is a wizard after its first checks.
func start(e testEnv) Model {
	m := NewModel(context.Background(), e.Env, Steps())
	return drain(m, m.Init())
}

func keyOf(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func typeText(t *testing.T, m Model, s string) Model {
	for _, r := range s {
		m = press(t, m, keyOf(string(r)))
	}
	return m
}

func screen(m Model) string { return stripANSI(m.Render()) }

// stripANSI drops escape sequences from the rendered frame.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i++; i < len(s) && !(s[i] >= 'A' && s[i] <= 'Z' || s[i] >= 'a' && s[i] <= 'z'); i++ {
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestWizardRunsSkipsAndRetries(t *testing.T) {
	e := newEnv(t)
	m := start(e)
	if m.cur != 0 || m.ph != phAsk {
		t.Fatalf("start: step %d phase %d", m.cur, m.ph)
	}
	if s := screen(m); !strings.Contains(s, "▸ 1 binary in /usr/local/bin") || !strings.Contains(s, "install -m 0755 "+e.Exe) || !strings.Contains(s, "y run · s skip · q quit") || !strings.Contains(s, "(operator: alex)") {
		t.Errorf("first frame:\n%s", s)
	}
	m = press(t, m, keyOf("y")) // binary
	m = press(t, m, keyOf("y")) // user
	m = press(t, m, keyOf("s")) // docker group: skipped
	if got := e.run.mutating(); !slices.Equal(got, []string{
		"install -m 0755 " + e.Exe + " " + e.P(BinPath),
		"useradd --system --home /var/lib/seagull --shell /usr/sbin/nologin seagull",
	}) {
		t.Errorf("runs: %q", got)
	}
	if st := m.States(); st[0] != Done || st[1] != Done || st[2] != Skipped || m.cur != 3 {
		t.Errorf("states %v cur %d", st, m.cur)
	}
	// The operator step fails once: ✗ with its output, then r retries.
	e.run.fail["usermod -aG seagull alex"] = "usermod: group 'seagull' does not exist\n"
	m = press(t, m, keyOf("y"))
	s := screen(m)
	if m.ph != phFailed || m.States()[3] != Failed || !strings.Contains(s, "✗ 4 operator in group seagull") || !strings.Contains(s, "usermod: group 'seagull' does not exist") || !strings.Contains(s, "r retry · s skip · q quit") {
		t.Fatalf("failed frame (phase %d):\n%s", m.ph, s)
	}
	m = press(t, m, keyOf("r"))
	if m.ph != phAsk || m.cur != 3 {
		t.Fatalf("after r: phase %d cur %d", m.ph, m.cur)
	}
	e.run.calls = nil
	m = press(t, m, keyOf("y"))
	if got := e.run.mutating(); !slices.Equal(got, []string{"usermod -aG seagull alex"}) {
		t.Errorf("retry runs: %q", got)
	}
	if m.States()[3] != Done || m.cur != 4 {
		t.Errorf("after retry: %v cur %d", m.States(), m.cur)
	}
}

// fullRun walks every step with y, then fills nothing in the token form (esc).
func fullRun(t *testing.T, e testEnv) Model {
	t.Helper()
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		m = press(t, m, keyOf("y"))
	}
	if m.ph != phForm {
		t.Fatalf("no token form after the steps: phase %d\n%s", m.ph, screen(m))
	}
	return m
}

func TestWizardSecondRunChangesNothing(t *testing.T) {
	e := newEnv(t)
	m := press(t, fullRun(t, e), keyOf("esc"))
	if m.ph != phDone || !strings.Contains(screen(m), "attach with: seagull --attach") {
		t.Fatalf("end:\n%s", screen(m))
	}
	e.run.calls = nil
	m = start(e)
	if m.ph != phForm {
		t.Fatalf("second run stops at phase %d step %d:\n%s", m.ph, m.cur, screen(m))
	}
	for i, st := range m.States()[:9] {
		if st != Done {
			t.Errorf("step %d: %v", i+1, st)
		}
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("second run ran %q", got)
	}
}

const secret = "s3cr3t-T0KEN"

func TestTokenStepChecksThenSaves(t *testing.T) {
	e := newEnv(t)
	e.be.CredCheck = &model.CredCheck{OK: true, TestedRepo: "https://git.example/me/app.git", Notes: []string{"read only"}}
	m := fullRun(t, e)
	m = typeText(t, m, "git.example")
	m = press(t, m, keyOf("enter"))
	m = typeText(t, m, "me")
	m = press(t, m, keyOf("enter"))
	m = typeText(t, m, secret)
	frames := []string{screen(m)}
	if !strings.Contains(frames[0], "token     "+strings.Repeat("•", len(secret))) {
		t.Errorf("token not masked:\n%s", frames[0])
	}
	m = press(t, m, keyOf("enter"))
	m = typeText(t, m, "https://git.example/me/app.git")
	frames = append(frames, screen(m))
	m = press(t, m, keyOf("enter"))
	frames = append(frames, screen(m))
	if !slices.Equal(e.be.CredCalls, []string{"check git.example", "save git.example"}) {
		t.Errorf("cred calls: %q", e.be.CredCalls)
	}
	if m.States()[9] != Done || m.form[fToken] != "" || !strings.Contains(frames[2], "git token (optional): saved for git.example") {
		t.Errorf("after save: %v token %q\n%s", m.States(), m.form[fToken], frames[2])
	}
	var printed bytes.Buffer
	Print(context.Background(), e.Env, &printed)
	for _, f := range append(frames, printed.String()) {
		if strings.Contains(f, secret) {
			t.Errorf("token on screen or in print:\n%s", f)
		}
	}
}

func TestTokenStepProblemsBlockSave(t *testing.T) {
	e := newEnv(t)
	e.be.CredCheck = &model.CredCheck{OK: false, Problems: []string{"git ls-remote: authentication failed"}}
	m := fullRun(t, e)
	m = typeText(t, m, "git.example")
	m = press(t, m, keyOf("enter"))
	m = typeText(t, m, "me")
	m = press(t, m, keyOf("enter"))
	m = typeText(t, m, secret)
	m = press(t, m, keyOf("enter"))
	m = press(t, m, keyOf("enter"))
	s := screen(m)
	if m.ph != phTokenBlocked || !strings.Contains(s, "✗ git ls-remote: authentication failed") || !strings.Contains(s, "nothing saved") || strings.Contains(s, secret) {
		t.Fatalf("blocked frame:\n%s", s)
	}
	if !slices.Equal(e.be.CredCalls, []string{"check git.example"}) || len(e.be.Creds) != 0 {
		t.Errorf("cred calls %q creds %v", e.be.CredCalls, e.be.Creds)
	}
	m = press(t, m, keyOf("s"))
	if m.States()[9] != Skipped || m.form[fToken] != "" || m.ph != phDone {
		t.Errorf("after skip: %v token %q phase %d", m.States(), m.form[fToken], m.ph)
	}
}

func TestTokenStepHostAlreadySaved(t *testing.T) {
	e := newEnv(t)
	m := fullRun(t, e)
	// Saved by someone else while the form was open.
	e.be.Creds = []model.Credential{{Host: "git.example", Username: "me"}}
	m = typeText(t, m, "git.example")
	for range 4 {
		m = press(t, m, keyOf("enter"))
	}
	if m.ph != phTokenExists || len(e.be.CredCalls) != 0 {
		t.Fatalf("existing host: phase %d calls %q", m.ph, e.be.CredCalls)
	}
	m = press(t, m, keyOf("r"))
	if !slices.Equal(e.be.CredCalls, []string{"check git.example", "save git.example"}) || m.States()[9] != Done {
		t.Errorf("replace: calls %q states %v", e.be.CredCalls, m.States())
	}
}

// A saved credential shows ✓ before any token is typed: enter keeps it, r
// opens the form to replace it.
func TestTokenStepKeepsSavedCredential(t *testing.T) {
	e := newEnv(t)
	e.be.Creds = []model.Credential{{Host: "git.example", Username: "me"}}
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		m = press(t, m, keyOf("y"))
	}
	s := screen(m)
	if m.ph != phTokenKept || m.States()[9] != Done || !strings.Contains(s, "✓ git token: git.example (user me)") || !strings.Contains(s, "r replace · enter next") {
		t.Fatalf("kept (phase %d):\n%s", m.ph, s)
	}
	r := press(t, m, keyOf("r"))
	if r.ph != phForm || !r.replace {
		t.Errorf("r: phase %d replace %v", r.ph, r.replace)
	}
	m = press(t, m, keyOf("enter"))
	if m.ph != phDone || m.States()[9] != Done || len(e.be.CredCalls) != 0 {
		t.Errorf("enter: phase %d %v calls %q", m.ph, m.States(), e.be.CredCalls)
	}
}

func TestTokenStepNeedsService(t *testing.T) {
	e := newEnv(t)
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		if m.cur == 8 {
			m = press(t, m, keyOf("s"))
			continue
		}
		m = press(t, m, keyOf("y"))
	}
	if m.ph != phDone || m.States()[9] != Skipped || !strings.Contains(screen(m), "skipped: the service is not answering") {
		t.Errorf("token without the service: phase %d %v\n%s", m.ph, m.States(), screen(m))
	}
	if len(e.be.CredCalls) != 0 {
		t.Errorf("cred calls %q", e.be.CredCalls)
	}
}

func TestPrintUnknownWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every dir")
	}
	e := newEnv(t)
	etc := e.P(ConfigDir)
	os.MkdirAll(etc+"/secrets", 0o700)
	os.Chmod(etc, 0)
	t.Cleanup(func() { os.Chmod(etc, 0o700) })
	if st, _, note := check(t, e, dirsStep{}); st != Unknown || note != "unknown (needs root)" {
		t.Errorf("unreadable dir: %v %q", st, note)
	}
}

// TestWizardOpenEscapeHidesNothing: an escape that never ends, in what the
// service, a check or a command said, takes no text off the screen.
func TestWizardOpenEscapeHidesNothing(t *testing.T) {
	const open = "web\x1b]: "
	for name, tc := range map[string]struct {
		cur  int
		msg  tea.Msg
		want []string
	}{
		"token check": {9, tokenMsg{chk: model.CredCheck{TestedRepo: open + "repo", Notes: []string{open + "note"},
			Problems: []string{open + "problem", "second"}}, err: errors.New(open + "error")},
			[]string{"tested: web]: repo\n", "note: web]: note\n", "✗ web]: problem\n", "✗ second\n", "✗ web]: error\n"}},
		"failed command": {0, runMsg{out: open + "output\n", err: errors.New(open + "error")},
			[]string{"    web]: output\n", "    web]: error\n"}},
		"failed check": {0, checkedMsg{Check{State: Failed, Note: open + "one\n" + open + "two"}},
			[]string{"/usr/local/bin: web]: one web]: two\n", "    web]: one\n", "    web]: two\n"}},
		"pending check": {0, checkedMsg{Check{Note: open + "note"}}, []string{"    web]: note\n"}},
	} {
		m := NewModel(context.Background(), newEnv(t).Env, Steps())
		m.cur = tc.cur
		upd, _ := m.Update(tc.msg)
		got := upd.(Model).Render()
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%q", name, want, got)
			}
		}
		if strings.Contains(got, "\x1b]") {
			t.Errorf("%s: an escape reached the screen:\n%q", name, got)
		}
	}
}
