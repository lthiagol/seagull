package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/lthiagol/seagull/internal/setup"
)

// uninstallCommand is `seagull uninstall`; as setupCommand.
func uninstallCommand(args []string) error {
	if code := uninstallMain(args, os.Stdin, os.Stdout, os.Stderr, os.Geteuid(), setup.DefaultEnv(nil)); code != 0 {
		return exitCode(code)
	}
	return nil
}

// uninstallMain shows the commands and, unless -print, runs them as root after
// a yes. It returns the exit code.
func uninstallMain(args []string, stdin io.Reader, stdout, stderr io.Writer, euid int, env *setup.Env) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var u setup.Uninstall
	fs.BoolVar(&u.Stacks, "stacks", false, "also take down the stacks seagull deployed on this host's docker; their volumes are kept")
	fs.BoolVar(&u.Purge, "purge", false, "also move the config, the secrets and the state aside (nothing is deleted) and remove the seagull user")
	print := fs.Bool("print", false, "list the commands, run nothing")
	yes := fs.Bool("yes", false, "do not ask")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: sudo seagull uninstall [-stacks] [-purge] [-print] [-yes]\n\nremove the systemd service and the binary; containers keep running\n")
		fs.PrintDefaults()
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
	if !*print && euid != 0 {
		fmt.Fprintln(stderr, "run it with sudo: sudo seagull uninstall")
		return 2
	}
	ctx := context.Background()
	cmds, err := u.Plan(ctx, env)
	if err != nil {
		fmt.Fprintln(stderr, errText(err))
		return 1
	}
	if len(cmds) == 0 {
		fmt.Fprintln(stdout, "nothing to remove: seagull is not installed as a systemd service here")
		return 0
	}
	if *print || !*yes {
		for _, c := range cmds {
			fmt.Fprintln(stdout, "    "+c.String())
		}
		fmt.Fprintln(stdout, u.Kept())
	}
	if *print {
		return 0
	}
	if !*yes {
		fmt.Fprint(stdout, "run these? type yes: ")
		if answer, _ := bufio.NewReader(stdin).ReadString('\n'); strings.TrimSpace(answer) != "yes" {
			fmt.Fprintln(stdout, "nothing was changed")
			return 1
		}
	}
	if err := u.Run(ctx, env, stdout); err != nil {
		fmt.Fprintln(stderr, errText(err))
		return 1
	}
	if *yes {
		fmt.Fprintln(stdout, u.Kept())
	}
	return 0
}
