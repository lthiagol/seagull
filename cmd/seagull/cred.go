package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/charmbracelet/x/term"

	"github.com/lthiagol/seagull/internal/model"
)

// credUsage is `seagull cred -h`.
const credUsage = `usage: seagull cred <command> [flags]
  ls                          list the git credentials (never a token)
  add [-host H] [-username U] [-test-repo URL] [-token-stdin] [-yes]
                              check a token with git ls-remote and save it;
                              what is missing is asked for, and the token is
                              typed without echo
  rm HOST -yes                remove a host's credential (refused while apps
                              use it)

Every command takes -socket (default: the local seagull socket).
`

// credIn is where cred add gets its answers: the lines of the prompts, and
// the token from a terminal with no echo. Tests inject all three.
type credIn struct {
	lines        *bufio.Reader
	isTerminal   func() bool
	readPassword func() (string, error)
}

// credStdin is the real input: stdin, and its terminal for the token.
func credStdin() credIn {
	return credIn{
		lines:      bufio.NewReader(os.Stdin),
		isTerminal: func() bool { return term.IsTerminal(os.Stdin.Fd()) },
		readPassword: func() (string, error) {
			return readSecret(os.Stdin.Fd(), realTTY)
		},
	}
}

// ttyCalls are the terminal and signal calls readSecret makes. realTTY is the
// real set; tests inject their own so no tty is needed.
type ttyCalls struct {
	getState func(fd uintptr) (*term.State, error)
	read     func(fd uintptr) ([]byte, error)
	restore  func(fd uintptr, state *term.State) error
	notify   func(c chan<- os.Signal, sig ...os.Signal)
	stop     func(c chan<- os.Signal)
	stderr   io.Writer
	exit     func(code int)
}

var realTTY = ttyCalls{
	getState: term.GetState,
	read:     term.ReadPassword,
	restore:  term.Restore,
	notify:   signal.Notify,
	stop:     signal.Stop,
	stderr:   os.Stderr,
	exit:     os.Exit,
}

// readSecret reads a token from fd with no echo. The library clears echo and
// restores it only when the read returns, and Ctrl+C kills the process before
// that, so the terminal would stay without echo. A signal during the read
// puts the saved state back, ends the line and exits 130.
func readSecret(fd uintptr, t ttyCalls) (string, error) {
	state, err := t.getState(fd)
	if err != nil {
		return "", err
	}
	sigs := make(chan os.Signal, 1)
	t.notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer t.stop(sigs)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sigs:
			_ = t.restore(fd, state)
			fmt.Fprintln(t.stderr)
			t.exit(130)
		case <-done:
		}
	}()
	b, err := t.read(fd)
	return string(b), err
}

// ask prints prompt and reads one trimmed line; the end of input is an
// empty line.
func (in credIn) ask(out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	line, err := in.lines.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// askRequired asks until the answer is not empty: three re-asks, then it
// fails naming what is missing.
func (in credIn) askRequired(out io.Writer, prompt, what string) (string, error) {
	for i := 0; i < 4; i++ {
		line, err := in.ask(out, prompt)
		if err != nil {
			return "", fmt.Errorf("cred add: %s is required", what)
		}
		if line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("cred add: %s is required", what)
}

// credMain is `seagull cred ...`, run against the controller's socket.
func credMain(args []string) error {
	return credRun(args, os.Stdout, credStdin())
}

// credRun is credMain with its output and input, for tests.
func credRun(args []string, stdout io.Writer, in credIn) error {
	return socketCommand("cred", credUsage, args, stdout, socketCommands{
		"ls":  credLs,
		"add": func(args []string, stdout io.Writer) error { return credAdd(args, stdout, in) },
		"rm":  credRm,
	})
}

func credLs(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("cred ls", stdout)
	if _, err := parseArgs(fs, args, "cred ls"); err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	creds, err := b.Credentials(context.Background())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "HOST\tUSERNAME\tTOKEN FILE\tUSED BY")
	for _, c := range creds {
		printLine(tw, "%s\t%s\t%s\t%s\n", c.Host, dash(c.Username), dash(c.TokenFile), dash(joinClean(c.UsedBy)))
	}
	return tw.Flush()
}

// credAdd checks a token with git ls-remote and saves it for a host. The
// token is never a flag and never printed: it comes from a terminal with no
// echo, or from the first line of stdin with -token-stdin.
func credAdd(args []string, stdout io.Writer, in credIn) error {
	fs, socket := socketFlags("cred add", stdout)
	host := fs.String("host", "", "the git host, e.g. git.example.com (asked for when missing)")
	username := fs.String("username", "", "the account on the host (asked for when missing)")
	testRepo := fs.String("test-repo", "", "an https repo to try the token on (empty: an app's repo on HOST)")
	tokenStdin := fs.Bool("token-stdin", false, "read the token from the first line of stdin (needs -host and -username)")
	yes := fs.Bool("yes", false, "replace an existing token for HOST without asking")
	const synopsis = "cred add [-host H] [-username U] [-test-repo URL] [-token-stdin] [-yes]"
	if _, err := parseArgs(fs, args, synopsis); err != nil {
		return err
	}
	if *tokenStdin && (*host == "" || *username == "") {
		return usageErr(fs, synopsis, "cred add: -token-stdin needs -host and -username")
	}
	if !*tokenStdin && !in.isTerminal() {
		return usageErr(fs, synopsis, "cred add: the token is read from a terminal; use -token-stdin to pipe it")
	}
	var err error
	if *host == "" {
		if *host, err = in.askRequired(stdout, "host (e.g. git.example.com): ", "host"); err != nil {
			return usageErr(fs, synopsis, err.Error())
		}
	}
	if *username == "" {
		if *username, err = in.askRequired(stdout, "username: ", "username"); err != nil {
			return usageErr(fs, synopsis, err.Error())
		}
	}
	// -token-stdin asks no question but the token: at a terminal the token is
	// still typed without echo.
	interactive := in.isTerminal() && !*tokenStdin
	var token string
	if *tokenStdin && !in.isTerminal() {
		if token, err = in.ask(stdout, ""); err != nil || token == "" {
			return usageErr(fs, synopsis, "cred add: no token on stdin")
		}
	} else {
		fmt.Fprintf(stdout, "token for %s (typed without echo): ", *host)
		if token, err = in.readPassword(); err != nil || token == "" {
			fmt.Fprintln(stdout)
			return usageErr(fs, synopsis, "cred add: no token typed")
		}
		fmt.Fprintln(stdout)
	}
	if *testRepo == "" && interactive {
		if *testRepo, err = in.ask(stdout, fmt.Sprintf("test repo URL (empty: an app on %s): ", *host)); err != nil {
			return err
		}
	}
	spec := model.CredSpec{Host: *host, Username: *username, Token: token, TestRepo: *testRepo}
	b := socketClient(*socket)
	defer b.Close()
	chk, err := b.CheckCredential(context.Background(), spec)
	if err != nil {
		return err
	}
	printCredCheck(stdout, chk)
	if !chk.OK {
		return &exitErr{1, fmt.Sprintf("cred add: the token for %s is refused, nothing saved", *host)}
	}
	if chk.Replaces && !*yes {
		if !interactive {
			return usageErr(fs, synopsis, fmt.Sprintf("cred add: replacing the token for %s needs -yes (no prompt to answer)", *host))
		}
		answer, err := in.ask(stdout, fmt.Sprintf("replace the token for %s? [y/N] ", *host))
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			return &exitErr{1, fmt.Sprintf("cred add: the token for %s is unchanged", *host)}
		}
	}
	saved, err := b.SaveCredential(context.Background(), spec)
	if errors.Is(err, model.ErrCredRefused) {
		printCredCheck(stdout, saved)
		return &exitErr{1, fmt.Sprintf("cred add: the token for %s is refused, nothing saved", *host)}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "saved credential for %s (user %s)\n", *host, *username)
	return nil
}

// printCredCheck shows a credential check: the repo tried, the notes and the
// problems. It never shows the token.
func printCredCheck(w io.Writer, chk model.CredCheck) {
	if chk.TestedRepo != "" {
		printLine(w, "tested: %s\n", chk.TestedRepo)
	}
	for _, n := range chk.Notes {
		printText(w, "note: %s\n", n)
	}
	for _, p := range chk.Problems {
		printText(w, "problem: %s\n", p)
	}
}

func credRm(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("cred rm", stdout)
	yes := fs.Bool("yes", false, "confirm the removal")
	const synopsis = "cred rm HOST -yes"
	pos, err := parseArgs(fs, args, synopsis, "HOST")
	if err != nil {
		return err
	}
	if !*yes {
		return usageErr(fs, synopsis, fmt.Sprintf("cred rm: removing the credential for %s needs -yes", pos[0]))
	}
	b := socketClient(*socket)
	defer b.Close()
	if err := b.RemoveCredential(context.Background(), pos[0], pos[0]); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed credential for %s\n", pos[0])
	return nil
}
