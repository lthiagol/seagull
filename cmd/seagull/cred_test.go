package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// credToken is the canary: it must reach the socket and nothing printed.
const credToken = "tok-CANARY-7f3a"

// credSocket serves fb on a socket of the test's own, as fakeSocket does, and
// returns the bodies of the credential POSTs: the token travels in them only.
func credSocket(t *testing.T, fb *fake.Backend) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	h := server.Handler(fb)
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		h.ServeHTTP(w, r)
	})
	// The socket's directory must be private: Listen refuses a group-writable one.
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	stopped := make(chan struct{})
	go func() { serveErr = server.Serve(ctx, sock, wrapped); close(stopped) }()
	t.Cleanup(func() { cancel(); <-stopped })
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		select {
		case <-stopped:
			t.Fatalf("serve: %v", serveErr)
		default:
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return sock, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}
}

// credCmd runs a cred command on sock. input is what stdin holds; terminal
// is what isTerminal answers; the typed token is credToken.
func credCmd(sock, input string, terminal bool, args ...string) (string, error) {
	var out bytes.Buffer
	in := credIn{
		lines:        bufio.NewReader(strings.NewReader(input)),
		isTerminal:   func() bool { return terminal },
		readPassword: func() (string, error) { return credToken, nil },
	}
	err := credRun(append(args, "-socket", sock), &out, in)
	return out.String(), err
}

func TestCredLsColumns(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.Creds = []model.Credential{
		{Host: "git.example.com", Username: "seagull-bot", TokenFile: "/etc/seagull/secrets/gitea.token", UsedBy: []string{"api", "web"}},
		{Host: "git2.example.org", TokenFile: "/etc/seagull/secrets/other.token"},
	}
	sock, _ := credSocket(t, fb)
	out, err := credCmd(sock, "", false, "ls")
	want := "HOST              USERNAME     TOKEN FILE                        USED BY\n" +
		"git.example.com   seagull-bot  /etc/seagull/secrets/gitea.token  api, web\n" +
		"git2.example.org  -            /etc/seagull/secrets/other.token  -\n"
	if err != nil || out != want {
		t.Errorf("ls =\n%s (%v)\nwant\n%s", out, err, want)
	}
}

// TestCredAddAllPrompts: with a terminal, host, username, token (no echo) and
// the test repo are asked in that order; the check runs before the save; the
// token goes over the socket in both calls and is printed nowhere.
func TestCredAddAllPrompts(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.CredCheck = &model.CredCheck{OK: true, TestedRepo: "https://git.example.com/ops/stack.git", Notes: []string{"token reads 2 repos"}}
	sock, bodies := credSocket(t, fb)
	out, err := credCmd(sock, "git.example.com\nseagull-bot\nhttps://git.example.com/ops/stack.git\n", true, "add")
	want := "host (e.g. git.example.com): username: token for git.example.com (typed without echo): \n" +
		"test repo URL (empty: an app on git.example.com): tested: https://git.example.com/ops/stack.git\n" +
		"note: token reads 2 repos\n" +
		"saved credential for git.example.com (user seagull-bot)\n"
	if err != nil || out != want {
		t.Fatalf("add =\n%q (%v)\nwant\n%q", out, err, want)
	}
	if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com,save git.example.com" {
		t.Errorf("calls = %s", got)
	}
	if len(fb.Creds) != 1 || fb.Creds[0].Username != "seagull-bot" {
		t.Errorf("creds = %+v", fb.Creds)
	}
	sent := bodies()
	if len(sent) != 2 || !strings.Contains(sent[0], credToken) || !strings.Contains(sent[1], credToken) {
		t.Errorf("token not sent with check and save: %q", sent)
	}
	if strings.Contains(out, credToken) {
		t.Errorf("token printed: %q", out)
	}
}

func TestCredAddTokenStdin(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, bodies := credSocket(t, fb)
	out, err := credCmd(sock, credToken+"\n", false, "add", "-host", "git.example.com", "-username", "seagull-bot", "-token-stdin")
	if err != nil || out != "saved credential for git.example.com (user seagull-bot)\n" {
		t.Fatalf("add -token-stdin: %q %v", out, err)
	}
	if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com,save git.example.com" {
		t.Errorf("calls = %s", got)
	}
	if sent := bodies(); len(sent) != 2 || !strings.Contains(sent[1], credToken) {
		t.Errorf("token not sent on save: %q", sent)
	}
	if strings.Contains(out, credToken) {
		t.Errorf("token printed: %q", out)
	}
}

// TestCredAddRefusedWithoutTerminal: a token is never asked for from a pipe,
// so nothing is prompted and nothing is called.
func TestCredAddRefusedWithoutTerminal(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, _ := credSocket(t, fb)
	out, err := credCmd(sock, credToken+"\n", false, "add", "-host", "git.example.com", "-username", "seagull-bot")
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "use -token-stdin to pipe it") || out != "" {
		t.Errorf("no terminal: %q %v (exit %d), want exit 2 naming -token-stdin", out, err, exitOf(err))
	}
	if len(fb.CredCalls) != 0 {
		t.Errorf("calls = %v, want none", fb.CredCalls)
	}
}

// TestCredAddTokenStdinAtTerminal: -token-stdin at a terminal reads the token
// with no echo and asks nothing else: no test-repo prompt.
func TestCredAddTokenStdinAtTerminal(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, bodies := credSocket(t, fb)
	out, err := credCmd(sock, "", true, "add", "-host", "git.example.com", "-username", "seagull-bot", "-token-stdin")
	want := "token for git.example.com (typed without echo): \nsaved credential for git.example.com (user seagull-bot)\n"
	if err != nil || out != want {
		t.Fatalf("add -token-stdin at a terminal: %q %v, want %q", out, err, want)
	}
	if sent := bodies(); len(sent) != 2 || !strings.Contains(sent[0], credToken) || !strings.Contains(sent[1], credToken) {
		t.Errorf("token not sent with check and save: %q", sent)
	}
	if strings.Contains(out, credToken) {
		t.Errorf("token printed: %q", out)
	}
}

// TestCredAddEmptyToken: a token typed as nothing is a usage error, and the
// check never runs.
func TestCredAddEmptyToken(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, _ := credSocket(t, fb)
	var out bytes.Buffer
	in := credIn{
		lines:        bufio.NewReader(strings.NewReader("")),
		isTerminal:   func() bool { return true },
		readPassword: func() (string, error) { return "", nil },
	}
	err := credRun([]string{"add", "-host", "git.example.com", "-username", "seagull-bot", "-test-repo", "https://git.example.com/ops/stack.git", "-socket", sock}, &out, in)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "no token typed") {
		t.Errorf("empty token: %v (exit %d), want exit 2 no token typed", err, exitOf(err))
	}
	if len(fb.CredCalls) != 0 {
		t.Errorf("calls = %v, want none", fb.CredCalls)
	}
}

// TestCredAddSocketErrorHidesToken: a dead socket fails the command, and the
// error text carries no token.
func TestCredAddSocketErrorHidesToken(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	out, err := credCmd(sock, "", true, "add", "-host", "git.example.com", "-username", "seagull-bot", "-test-repo", "https://git.example.com/ops/stack.git")
	if err == nil || strings.Contains(err.Error(), credToken) || strings.Contains(out, credToken) {
		t.Errorf("socket error: %q %v, want an error without the token", out, err)
	}
}

// TestCredAddUsernameRetries: an empty username is asked again three times,
// then the command is a usage error.
func TestCredAddUsernameRetries(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, _ := credSocket(t, fb)
	out, err := credCmd(sock, "\n\n\n\n", true, "add", "-host", "git.example.com")
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "username is required") {
		t.Errorf("empty username: %v (exit %d)", err, exitOf(err))
	}
	if n := strings.Count(out, "username: "); n != 4 {
		t.Errorf("username asked %d times, want 4", n)
	}
	if len(fb.CredCalls) != 0 {
		t.Errorf("calls = %v, want none", fb.CredCalls)
	}
}

func TestCredAddTokenStdinNeedsHostAndUser(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, _ := credSocket(t, fb)
	_, err := credCmd(sock, credToken+"\n", false, "add", "-host", "git.example.com", "-token-stdin")
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "-token-stdin needs -host and -username") {
		t.Errorf("token-stdin without -username: %v (exit %d)", err, exitOf(err))
	}
	if len(fb.CredCalls) != 0 {
		t.Errorf("calls = %v, want none", fb.CredCalls)
	}
}

// TestCredAddHostRetries: an empty host is asked again three times, then the
// command is a usage error.
func TestCredAddHostRetries(t *testing.T) {
	fb := fake.New(nil, nil)
	sock, _ := credSocket(t, fb)
	out, err := credCmd(sock, "\n\n\n\n", true, "add")
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "host is required") {
		t.Errorf("empty host: %v (exit %d)", err, exitOf(err))
	}
	if n := strings.Count(out, "host (e.g. git.example.com): "); n != 4 {
		t.Errorf("host asked %d times, want 4", n)
	}
	if len(fb.CredCalls) != 0 {
		t.Errorf("calls = %v, want none", fb.CredCalls)
	}
}

// TestCredAddReplacePrompt: an existing host's token is replaced only on a
// yes; no, an empty answer or a pipe without -yes keeps the old one.
func TestCredAddReplacePrompt(t *testing.T) {
	args := []string{"add", "-host", "git.example.com", "-username", "seagull-bot", "-test-repo", "https://git.example.com/ops/stack.git"}
	existing := []model.Credential{{Host: "git.example.com", Username: "old-bot", TokenFile: "/etc/seagull/secrets/old.token"}}
	const question = "replace the token for git.example.com? [y/N] "

	t.Run("yes", func(t *testing.T) {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		out, err := credCmd(sock, "y\n", true, args...)
		if err != nil || !strings.Contains(out, question) || !strings.Contains(out, "saved credential for git.example.com (user seagull-bot)\n") {
			t.Fatalf("replace y: %q %v", out, err)
		}
		if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com,save git.example.com" {
			t.Errorf("calls = %s", got)
		}
	})
	for _, answer := range []string{"N\n", "\n"} {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		out, err := credCmd(sock, answer, true, args...)
		if exitOf(err) != 1 || !strings.Contains(out, question) || !strings.Contains(err.Error(), "unchanged") {
			t.Errorf("replace %q: %q %v (exit %d), want exit 1 unchanged", answer, out, err, exitOf(err))
		}
		if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com" {
			t.Errorf("answer %q: calls = %s, want only the check", answer, got)
		}
		if len(fb.Creds) != 1 || fb.Creds[0].Username != "old-bot" {
			t.Errorf("answer %q: creds = %+v, want the old entry", answer, fb.Creds)
		}
	}
	t.Run("yes word", func(t *testing.T) {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		out, err := credCmd(sock, "yes\n", true, args...)
		if err != nil || !strings.Contains(out, "saved credential for git.example.com (user seagull-bot)\n") {
			t.Fatalf("replace yes: %q %v", out, err)
		}
	})
	t.Run("pipe needs yes", func(t *testing.T) {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		_, err := credCmd(sock, credToken+"\n", false, append(args, "-token-stdin")...)
		if exitOf(err) != 2 || !strings.Contains(err.Error(), "needs -yes") {
			t.Errorf("pipe replace: %v (exit %d), want exit 2 asking for -yes", err, exitOf(err))
		}
		if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com" {
			t.Errorf("calls = %s, want only the check", got)
		}
	})
	t.Run("token-stdin at a terminal needs yes", func(t *testing.T) {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		out, err := credCmd(sock, "", true, append(args, "-token-stdin")...)
		if exitOf(err) != 2 || !strings.Contains(err.Error(), "needs -yes") || strings.Contains(out, "[y/N]") {
			t.Errorf("token-stdin replace at a terminal: %q %v (exit %d), want exit 2 asking for -yes and no question", out, err, exitOf(err))
		}
		if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com" {
			t.Errorf("calls = %s, want only the check", got)
		}
	})
	t.Run("yes flag skips the question", func(t *testing.T) {
		fb := fake.New(nil, nil)
		fb.Creds = append([]model.Credential(nil), existing...)
		sock, _ := credSocket(t, fb)
		out, err := credCmd(sock, "", true, append(args, "-yes")...)
		if err != nil || strings.Contains(out, "[y/N]") || !strings.Contains(out, "saved credential") {
			t.Errorf("-yes: %q %v", out, err)
		}
	})
}

// TestCredAddRefusedCheck: a check with problems prints them, exits 1 and
// saves nothing.
func TestCredAddRefusedCheck(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.CredCheck = &model.CredCheck{TestedRepo: "https://git.example.com/ops/stack.git", Problems: []string{"token refused by git.example.com"}}
	sock, _ := credSocket(t, fb)
	out, err := credCmd(sock, "", true, "add", "-host", "git.example.com", "-username", "seagull-bot", "-test-repo", "https://git.example.com/ops/stack.git")
	want := "token for git.example.com (typed without echo): \ntested: https://git.example.com/ops/stack.git\nproblem: token refused by git.example.com\n"
	if exitOf(err) != 1 || out != want || !strings.Contains(err.Error(), "nothing saved") {
		t.Errorf("refused check: %q %v (exit %d), want exit 1 and %q", out, err, exitOf(err), want)
	}
	if got := strings.Join(fb.CredCalls, ","); got != "check git.example.com" {
		t.Errorf("calls = %s, want only the check", got)
	}
	if len(fb.Creds) != 0 {
		t.Errorf("creds = %+v, want none saved", fb.Creds)
	}
	if strings.Contains(err.Error(), credToken) {
		t.Errorf("refused check error carries the token: %v", err)
	}
}

// TestReadSecretRestoresOnSignal: a Ctrl+C during the no-echo read puts the
// saved terminal state back, ends the line and exits 130. The fake read waits
// for that exit, as the blocked read would end with the process.
func TestReadSecretRestoresOnSignal(t *testing.T) {
	var calls []string
	var stderr bytes.Buffer
	var sigs chan<- os.Signal
	released := make(chan struct{})
	state := &term.State{}
	tty := ttyCalls{
		getState: func(fd uintptr) (*term.State, error) {
			calls = append(calls, fmt.Sprintf("state %d", fd))
			return state, nil
		},
		read: func(fd uintptr) ([]byte, error) {
			sigs <- os.Interrupt
			<-released
			return nil, io.EOF
		},
		restore: func(fd uintptr, s *term.State) error {
			calls = append(calls, fmt.Sprintf("restore %v", s == state))
			return nil
		},
		notify: func(c chan<- os.Signal, sig ...os.Signal) { sigs = c; calls = append(calls, "notify") },
		stop:   func(c chan<- os.Signal) { calls = append(calls, "stop") },
		stderr: &stderr,
		exit:   func(code int) { calls = append(calls, fmt.Sprintf("exit %d", code)); close(released) },
	}
	if _, err := readSecret(42, tty); err == nil {
		t.Errorf("read after the signal: err nil, want the read's error")
	}
	want := "state 42,notify,restore true,exit 130,stop"
	if got := strings.Join(calls, ","); got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
	if stderr.String() != "\n" {
		t.Errorf("stderr = %q, want a newline", stderr.String())
	}
}

// TestReadSecretNoSignal: a read that ends on its own returns the line and
// leaves the terminal alone.
func TestReadSecretNoSignal(t *testing.T) {
	var calls []string
	var stderr bytes.Buffer
	tty := ttyCalls{
		getState: func(fd uintptr) (*term.State, error) { return &term.State{}, nil },
		read:     func(fd uintptr) ([]byte, error) { return []byte(credToken), nil },
		restore:  func(fd uintptr, s *term.State) error { calls = append(calls, "restore"); return nil },
		notify:   func(c chan<- os.Signal, sig ...os.Signal) { calls = append(calls, "notify") },
		stop:     func(c chan<- os.Signal) { calls = append(calls, "stop") },
		stderr:   &stderr,
		exit:     func(code int) { calls = append(calls, "exit") },
	}
	got, err := readSecret(42, tty)
	if err != nil || got != credToken {
		t.Errorf("readSecret = %q %v, want the token", got, err)
	}
	if want := "notify,stop"; strings.Join(calls, ",") != want || stderr.Len() != 0 {
		t.Errorf("calls = %v stderr %q, want %s and no stderr", calls, stderr.String(), want)
	}
}

// TestReadSecretNoTerminalState: when the terminal state cannot be read, the
// token is not read at all.
func TestReadSecretNoTerminalState(t *testing.T) {
	reads := 0
	tty := ttyCalls{
		getState: func(fd uintptr) (*term.State, error) { return nil, errors.New("not a terminal") },
		read:     func(fd uintptr) ([]byte, error) { reads++; return nil, nil },
	}
	if _, err := readSecret(42, tty); err == nil || reads != 0 {
		t.Errorf("err %v reads %d, want the state error and no read", err, reads)
	}
}

func TestCredRm(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.Creds = []model.Credential{{Host: "git.example.com", Username: "seagull-bot"}}
	sock, _ := credSocket(t, fb)
	if _, err := credCmd(sock, "", false, "rm", "git.example.com"); exitOf(err) != 2 || !strings.Contains(err.Error(), "-yes") {
		t.Fatalf("rm without -yes: %v (exit %d)", err, exitOf(err))
	}
	if out, err := credCmd(sock, "", false, "rm", "git.example.com", "-yes"); err != nil || out != "removed credential for git.example.com\n" {
		t.Fatalf("rm: %q %v", out, err)
	}
	if len(fb.Creds) != 0 {
		t.Errorf("creds = %+v, want none", fb.Creds)
	}
	if _, err := credCmd(sock, "", false, "rm", "nope.example.com", "-yes"); exitOf(err) != 1 {
		t.Errorf("rm of an unknown host: %v (exit %d), want exit 1", err, exitOf(err))
	}
	if got := strings.Join(fb.CredCalls, ","); got != "rm git.example.com,rm nope.example.com" {
		t.Errorf("calls = %s", got)
	}
}

func TestCredUsage(t *testing.T) {
	var out bytes.Buffer
	in := credIn{lines: bufio.NewReader(strings.NewReader("")), isTerminal: func() bool { return false }}
	if err := credRun(nil, &out, in); exitOf(err) != 2 || !strings.Contains(err.Error(), "usage: seagull cred") {
		t.Errorf("no command: %v (exit %d)", err, exitOf(err))
	}
	if err := credRun([]string{"sync"}, &out, in); exitOf(err) != 2 {
		t.Errorf("unknown command: %v", err)
	}
	if err := credRun([]string{"add", "-h"}, &out, in); err != nil || !strings.Contains(out.String(), "-token-stdin") {
		t.Errorf("add -h: %v, out %q", err, out.String())
	}
}
