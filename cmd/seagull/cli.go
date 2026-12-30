package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// What the commands that talk to the controller's socket share.

// socketCommands are the commands of one family, by name.
type socketCommands map[string]func(args []string, stdout io.Writer) error

// socketCommand runs `seagull FAMILY <command> ...`: args[0] picks the command.
// A -h anywhere prints the usage, or the command's flags, to stdout and
// succeeds.
func socketCommand(family, usage string, args []string, stdout io.Writer, cmds socketCommands) error {
	if len(args) == 0 {
		return &exitErr{2, strings.TrimSpace(usage)}
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	run, ok := cmds[args[0]]
	if !ok {
		return &exitErr{2, fmt.Sprintf("unknown %s command %q\n%s", family, args[0], strings.TrimSpace(usage))}
	}
	err := run(args[1:], stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// socketFlags is the flag set of a command, named as it is typed ("app ls");
// -socket is in all of them. Its usage (for -h) goes to out.
func socketFlags(name string, out io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	socket := fs.String("socket", config.ClientSocketPath(), "the seagull socket to talk to")
	return fs, socket
}

// socketClient dials the socket.
func socketClient(socket string) *remote.Backend {
	return remote.New(socket)
}

// parseArgs parses flags that may come before or after the positional
// arguments, and returns the positionals; after a "--" all are positional. want
// names them. A wrong count is a usage error: see usageErr. synopsis is the
// command's usage line, without "seagull".
func parseArgs(fs *flag.FlagSet, args []string, synopsis string, want ...string) ([]string, error) {
	var pos, flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			// A value flag takes the next argument.
			if !strings.Contains(a, "=") && i+1 < len(args) && flagTakesValue(fs, a) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		// The flag package has printed its own usage already.
		return nil, &exitErr{2, err.Error()}
	}
	if len(pos) != len(want) {
		what := "no arguments"
		if len(want) > 0 {
			what = strings.Join(want, " ")
		}
		return nil, usageErr(fs, synopsis, fmt.Sprintf("%s: want %s (got %d arguments)", fs.Name(), what, len(pos)))
	}
	return pos, nil
}

// usageErr is a usage error (exit 2): msg, then the command's usage line and
// its flags, so the person sees how to call it.
func usageErr(fs *flag.FlagSet, synopsis, msg string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nusage: seagull %s\n", msg, synopsis)
	out := fs.Output()
	fs.SetOutput(&b)
	fs.PrintDefaults()
	fs.SetOutput(out)
	return &exitErr{2, strings.TrimRight(b.String(), "\n")}
}

// flagTakesValue reports whether the flag named by arg takes a value.
func flagTakesValue(fs *flag.FlagSet, arg string) bool {
	f := fs.Lookup(strings.TrimLeft(arg, "-"))
	if f == nil {
		return false
	}
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !bf.IsBoolFlag()
}

// clashLabel is "blocks the ACTION" (a draft's seal, a preview's sync) or
// "listed" for a clash line.
func clashLabel(c model.DraftClash, action string) string {
	if c.Blocking {
		return "blocks the " + action
	}
	return "listed"
}
