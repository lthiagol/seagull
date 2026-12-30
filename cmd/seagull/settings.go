package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// settingsMain is `seagull settings`, run against the controller's socket.
func settingsMain(args []string) error {
	return settingsRun(args, os.Stdout)
}

// settingsRun is settingsMain with its output, for tests. It prints the global
// git interval, after setting it when -interval is given. A -h prints the
// flags and succeeds.
func settingsRun(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("settings", stdout)
	interval := fs.String("interval", "", "set the git interval of every app without its own, e.g. 15m (0 for the default)")
	const synopsis = "settings [-interval D] [-socket S]"
	if _, err := parseArgs(fs, args, synopsis); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	ctx := context.Background()
	if *interval != "" {
		if err := b.SetSettings(ctx, "", model.Settings{Interval: interval}); err != nil {
			return err
		}
	}
	snap, err := b.Snapshot(ctx)
	if err != nil {
		return err
	}
	// An older daemon reports no interval.
	if snap.GitInterval == "" {
		return client.ErrOldDaemon
	}
	printLine(stdout, "git interval: %s\n", snap.GitInterval)
	return nil
}
