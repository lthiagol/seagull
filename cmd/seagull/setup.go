package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/user"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/setup"
)

// noWizard is what setup says in the notui build without -print, or without
// root. It names no command: `seagull` on the PATH may be another build, and
// `sudo seagull setup` would then install that one over itself.
const noWizard = "this seagull was built without the TUI: run this same file again with sudo and `setup -yes`, or with `setup -print` to see the steps"

// wizard is runWizard; tests replace it, as the real one needs a terminal.
var wizard = runWizard

// setupMain is `seagull setup`: the install wizard (root), -print (anyone,
// read only) or -yes (root, no questions). It returns the exit code.
func setupMain(args []string, stdout, stderr io.Writer, euid int, env *setup.Env) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	print := fs.Bool("print", false, "list the pending steps' commands, run nothing (no root needed)")
	yes := fs.Bool("yes", false, "run every pending step without asking (the token step is skipped)")
	root := fs.String("root", "/", "") // tests: prefix of every path; hidden from usage
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: sudo seagull setup [-print] [-yes]\n\ninstall or upgrade seagull as a systemd service, step by step")
		if !hasTUI {
			fmt.Fprintln(stderr, "this build has no TUI, so no wizard: give -print or -yes")
		}
		fs.VisitAll(func(f *flag.Flag) {
			if f.Usage != "" {
				fmt.Fprintf(stderr, "  -%s\n    \t%s\n", f.Name, f.Usage)
			}
		})
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	rootSet := false
	fs.Visit(func(f *flag.Flag) { rootSet = rootSet || f.Name == "root" })
	// -root moves the paths, not the commands (useradd, systemctl): only a
	// print is safe under it.
	if rootSet && !*print {
		fmt.Fprintln(stderr, "-root is only for -print")
		return 2
	}
	// Without the TUI only -print and -yes do anything: the wizard needs it.
	if !hasTUI && !*print && !*yes {
		fmt.Fprintln(stderr, noWizard)
		return 2
	}
	if !*print && euid != 0 {
		if !hasTUI {
			fmt.Fprintln(stderr, noWizard)
			return 2
		}
		fmt.Fprintln(stderr, "run it with sudo: sudo seagull setup")
		return 2
	}
	if env == nil {
		env = setup.DefaultEnv(func(sock string) client.Backend { return remote.New(sock) })
	}
	if rootSet || env.Root == "" {
		env.Root = *root
	}
	// A print by a plain user checks that user's groups; a real root run
	// without sudo still skips the operator (root is never added).
	if *print && euid != 0 && env.SudoUser == "" {
		if u, err := user.Current(); err == nil {
			env.SudoUser = u.Username
		}
	}
	if !hasTUI {
		fmt.Fprintln(stderr, "note: this build has no TUI and takes the place of "+setup.BinPath+"; attach from a machine with the full build")
	}
	ctx := context.Background()
	switch {
	case *print:
		setup.Print(ctx, env, stdout)
		return 0
	case *yes:
		if err := setup.RunAll(ctx, env, stdout); err != nil {
			fmt.Fprintln(stderr, errText(err))
			return 1
		}
		return 0
	}
	if err := wizard(ctx, env); err != nil {
		fmt.Fprintln(stderr, errText(err))
		return 1
	}
	return 0
}
