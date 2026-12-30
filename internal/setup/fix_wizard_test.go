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

func TestTokenPasteMasked(t *testing.T) {
	e := newEnv(t)
	m := fullRun(t, e)
	m = press(t, m, tea.PasteMsg{Content: "git.example"})
	m = press(t, m, keyOf("enter"))
	m = press(t, m, keyOf("enter"))
	m = press(t, m, tea.PasteMsg{Content: secret + "\n"})
	s := screen(m)
	if m.form[fHost] != "git.example" || m.form[fToken] != secret || strings.Contains(s, secret) || !strings.Contains(s, "token     "+strings.Repeat("•", len(secret))+"\n") {
		t.Errorf("paste: host %q token %q\n%s", m.form[fHost], m.form[fToken], s)
	}
}

func TestTokenWipedOnLeave(t *testing.T) {
	e := newEnv(t)
	e.be.CredCheck = &model.CredCheck{OK: false, Problems: []string{"bad"}}
	form := func() Model {
		m := fullRun(t, e)
		m.field = fToken
		return typeText(t, m, secret)
	}
	for _, k := range []tea.KeyPressMsg{keyOf("esc"), {Code: 'c', Mod: tea.ModCtrl}} {
		upd, _ := form().Update(k)
		if m := upd.(Model); m.form[fToken] != "" {
			t.Errorf("%s kept the token", k)
		}
	}
	m := form()
	m.field = fRepo
	m = press(t, m, keyOf("enter")) // blocked
	if m.ph != phTokenBlocked {
		t.Fatalf("phase %d", m.ph)
	}
	upd, cmd := m.Update(keyOf("q"))
	if upd.(Model).form[fToken] != "" || cmd == nil {
		t.Errorf("q kept the token or did not quit")
	}
}

func TestQuitDuringCheckCancels(t *testing.T) {
	e := newEnv(t)
	m := NewModel(context.Background(), e.Env, Steps())
	if m.ph != phChecking || !strings.Contains(screen(m), "▸ 1 binary in /usr/local/bin\n") || !strings.Contains(screen(m), "checking…") {
		t.Fatalf("first frame:\n%s", screen(m))
	}
	for _, k := range []string{"q", "ctrl+c"} {
		m := NewModel(context.Background(), e.Env, Steps())
		key := keyOf("q")
		if k == "ctrl+c" {
			key = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		}
		_, cmd := m.Update(key)
		if cmd == nil || m.ctx.Err() == nil {
			t.Errorf("%s during a check: cmd %v ctx %v", k, cmd != nil, m.ctx.Err())
		} else if _, quit := cmd().(tea.QuitMsg); !quit {
			t.Errorf("%s did not quit", k)
		}
	}
	m = start(e)
	m = press(t, m, keyOf("y"))
	m.ph = phRunning
	if _, cmd := m.Update(keyOf("q")); cmd != nil || m.ctx.Err() != nil {
		t.Error("q while running cancelled the command")
	}
}

// blockRunner holds "systemctl restart" until release is closed.
type blockRunner struct {
	*fakeRunner
	started, release chan struct{}
}

func (b *blockRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	if name == "systemctl" && len(args) > 0 && args[0] == "restart" {
		close(b.started)
		<-b.release
	}
	return b.fakeRunner.Run(ctx, name, args...)
}

func TestQuitDuringCommandWaits(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{keyOf("q"), {Code: 'c', Mod: tea.ModCtrl}} {
		e := newEnv(t)
		br := &blockRunner{e.run, make(chan struct{}), make(chan struct{})}
		e.Runner = br
		m := NewModel(context.Background(), e.Env, []Step{serviceStep{}})
		m = drain(m, m.Init())
		upd, cmd := m.Update(keyOf("y"))
		m = upd.(Model)
		msgs := make(chan tea.Msg, 1)
		go func() { msgs <- cmd() }()
		<-br.started
		upd, qcmd := m.Update(k)
		m = upd.(Model)
		s := screen(m)
		if qcmd != nil || m.ctx.Err() != nil || !strings.Contains(s, "finishing service running… then quitting") || !strings.Contains(s, "ctrl+c again kills it") {
			t.Fatalf("%s during a command: cmd %v ctx %v\n%s", k, qcmd != nil, m.ctx.Err(), s)
		}
		close(br.release)
		upd, qcmd = m.Update(<-msgs)
		if qcmd == nil {
			t.Fatalf("%s: no quit after the command", k)
		}
		if _, quit := qcmd().(tea.QuitMsg); !quit || upd.(Model).ctx.Err() == nil {
			t.Errorf("%s: did not quit after the command", k)
		}
	}
	// A second ctrl+c kills it.
	e := newEnv(t)
	m := NewModel(context.Background(), e.Env, []Step{serviceStep{}})
	m = drain(m, m.Init())
	m.ph = phRunning
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	upd, _ := m.Update(ctrlC)
	upd, cmd := upd.(Model).Update(ctrlC)
	if cmd == nil || m.ctx.Err() == nil {
		t.Error("second ctrl+c did not cancel")
	} else if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Error("second ctrl+c did not quit")
	}
	_ = upd
}

// TestQuitDuringTokenSaveWaits: q while the token save runs lets the save
// finish, then quits with the token wiped.
func TestQuitDuringTokenSaveWaits(t *testing.T) {
	e := newEnv(t)
	e.be.CredCheck = &model.CredCheck{OK: true}
	m := fullRun(t, e)
	m.field = fToken
	m = typeText(t, m, secret)
	m.field = fRepo
	upd, cmd := m.Update(keyOf("enter"))
	m = upd.(Model)
	if cmd == nil || m.ph != phRunning {
		t.Fatalf("enter on the form: phase %d, cmd %v", m.ph, cmd != nil)
	}
	upd, qcmd := m.Update(keyOf("q"))
	m = upd.(Model)
	if !m.quitting || qcmd != nil {
		t.Fatalf("q during the save: quitting %v, cmd %v", m.quitting, qcmd != nil)
	}
	if !strings.Contains(screen(m), "then quitting") {
		t.Errorf("no finishing line:\n%s", screen(m))
	}
	upd, done := m.Update(tokenMsg{saved: true})
	m = upd.(Model)
	if done == nil {
		t.Fatal("the save's result did not quit")
	}
	if _, ok := done().(tea.QuitMsg); !ok || m.form[fToken] != "" {
		t.Errorf("after the save: quit %T, token kept %v", done(), m.form[fToken] != "")
	}
}

func TestStateDirWithDataBlocksTheService(t *testing.T) {
	e := newEnv(t)
	seagullIsOther(e)
	data := e.P(StateDir + "/data")
	os.MkdirAll(data, 0o755)
	wantNote := "move " + data + " out first: see deploy/systemd/README.md, Moving data out of the state dir"
	if st, cmds, note := check(t, e, stateDirStep{}); st != Failed || cmds != nil || note != wantNote {
		t.Errorf("data under the state dir: %v %q %q", st, cmds, note)
	}
	// The wizard: s on the refusal must not start the service.
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		m = press(t, m, keyOf("y"))
	}
	if m.ph != phFailed || m.cur != 7 || !strings.Contains(screen(m), "r retry · s skip · q quit") {
		t.Fatalf("state dir frame (phase %d cur %d):\n%s", m.ph, m.cur, screen(m))
	}
	m = press(t, m, keyOf("s"))
	if st := m.States(); st[7] != Skipped || st[8] != Skipped || m.notes[8] != "skipped: the state dir needs you" || st[9] != Skipped {
		t.Errorf("after s: %v %q", st, m.notes[8])
	}
	for _, c := range e.run.calls {
		if strings.HasPrefix(c, "systemctl enable") || strings.HasPrefix(c, "systemctl restart") {
			t.Errorf("ran %q over a blocked state dir", c)
		}
	}
}

func TestServiceRetryNeedsTheSocket(t *testing.T) {
	e := newEnv(t)
	e.be.Err = errors.New("dial unix: no such file")
	e.Wait = 1
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		m = press(t, m, keyOf("y"))
	}
	if m.ph != phFailed || m.cur != 8 {
		t.Fatalf("dead socket: phase %d cur %d\n%s", m.ph, m.cur, screen(m))
	}
	m = press(t, m, keyOf("r"))
	if m.ph != phFailed || m.States()[8] != Failed || !strings.Contains(screen(m), "does not answer") {
		t.Fatalf("r on a dead socket: phase %d %v\n%s", m.ph, m.States(), screen(m))
	}
	if !e.changed {
		t.Error("changed cleared before the socket answered")
	}
	e.be.Err = nil
	m = press(t, m, keyOf("r"))
	if m.States()[8] != Done || m.ph != phForm || e.changed {
		t.Errorf("r once it answers: phase %d %v changed %v", m.ph, m.States(), e.changed)
	}
	var restarts int
	for _, c := range e.run.calls {
		if c == "systemctl restart seagull" {
			restarts++
		}
	}
	if restarts != 1 {
		t.Errorf("restarts: %d", restarts)
	}
}

// A second run after an upgrade restarts the active service.
func TestRestartAfterUpgrade(t *testing.T) {
	for name, stale := range map[string]func(e testEnv){
		"binary": func(e testEnv) { os.WriteFile(e.Exe, []byte("binary v2"), 0o755) },
		"dirs":   func(e testEnv) { os.Chmod(e.P("/srv/seagull/drafts"), 0o757) },
		"unit":   func(e testEnv) { os.WriteFile(e.P(UnitPath), []byte("[Unit]\n"), 0o644) },
	} {
		e := newEnv(t)
		var out bytes.Buffer
		if err := RunAll(context.Background(), e.Env, &out); err != nil {
			t.Fatal(err)
		}
		stale(e)
		e.run.calls = nil
		out.Reset()
		Print(context.Background(), e.Env, &out)
		if !strings.Contains(out.String(), "· service running: then waits for "+e.P(SocketPath)+"\n    systemctl enable seagull\n    systemctl restart seagull\n") {
			t.Errorf("%s: print:\n%s", name, out.String())
		}
		e.changed = false
		m := start(e)
		for i := 0; m.ph == phAsk && i < 20; i++ {
			m = press(t, m, keyOf("y"))
		}
		if !slices.Contains(e.run.calls, "systemctl restart seagull") {
			t.Errorf("%s changed: no restart in %q", name, e.run.mutating())
		}
	}
}

// An active service whose socket is silent, nothing changed: the wizard plans
// a restart; only a restart that leaves it silent is ✗.
func TestActiveSilentServicePlansRestart(t *testing.T) {
	for _, answers := range []bool{true, false} {
		e := newEnv(t)
		e.run.active = true
		e.be.Err = errors.New("connection refused")
		e.Wait = 1
		st, cmds, note := check(t, e, serviceStep{})
		if st != Pending || !slices.Equal(cmds, []string{"systemctl enable seagull", "systemctl restart seagull"}) || note != "active, but the socket does not answer" {
			t.Fatalf("active, silent: %v %q %q", st, cmds, note)
		}
		m := NewModel(context.Background(), e.Env, []Step{serviceStep{}})
		m = drain(m, m.Init())
		if m.ph != phAsk {
			t.Fatalf("phase %d\n%s", m.ph, screen(m))
		}
		if answers {
			e.be.Err = nil
		}
		m = press(t, m, keyOf("y"))
		if !slices.Contains(e.run.calls, "systemctl restart seagull") {
			t.Errorf("no restart: %q", e.run.calls)
		}
		if answers && m.States()[0] != Done {
			t.Errorf("answering after restart: %v\n%s", m.States(), screen(m))
		}
		if !answers && (m.States()[0] != Failed || !strings.Contains(screen(m), JournalHint)) {
			t.Errorf("still silent: %v\n%s", m.States(), screen(m))
		}
		if !answers {
			// r re-probes: still ✗, no second restart planned.
			m = press(t, m, keyOf("r"))
			if m.States()[0] != Failed || m.ph != phFailed {
				t.Errorf("r after restart: %v phase %d", m.States(), m.ph)
			}
		}
	}
}

func TestTokenExistsSkipIsDone(t *testing.T) {
	e := newEnv(t)
	m := fullRun(t, e)
	e.be.Creds = []model.Credential{{Host: "git.example", Username: "me"}}
	m = typeText(t, m, "git.example")
	for range 4 {
		m = press(t, m, keyOf("enter"))
	}
	m = press(t, m, keyOf("s"))
	if m.States()[9] != Done || m.notes[9] != "git.example already has a token" || m.ph != phDone {
		t.Errorf("s on an existing token: %v %q phase %d", m.States(), m.notes[9], m.ph)
	}
}

func TestStateDirRetryClearsBlock(t *testing.T) {
	e := newEnv(t)
	seagullIsOther(e)
	data := e.P(StateDir + "/data")
	os.MkdirAll(data, 0o755)
	m := start(e)
	for i := 0; m.ph == phAsk && i < 20; i++ {
		m = press(t, m, keyOf("y"))
	}
	if m.ph != phFailed || m.cur != 7 {
		t.Fatalf("phase %d cur %d", m.ph, m.cur)
	}
	os.RemoveAll(data)
	m = press(t, m, keyOf("r"))
	if m.ph != phAsk || m.States()[7] != Pending {
		t.Fatalf("after moving data out: phase %d %v", m.ph, m.States())
	}
	if st, _, note := check(t, e, serviceStep{}); st == Skipped {
		t.Errorf("service still skipped: %q", note)
	}
}
