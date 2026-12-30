package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/lthiagol/seagull/internal/model"
)

// previewUsage is `seagull preview -h`. Syncing, expiry changes and discarding
// are not commands here: they are TUI actions, by design.
const previewUsage = `usage: seagull preview <command> [flags]
  ls                          list branch previews
  new APP BRANCH [-name N] [-host H] [-expire D] [-app-secret]
                              preview another branch of APP's repo, beside the app
                              (not synced: nothing deploys until a person syncs it)
                              D is a duration such as 24h or 7d; none by default
                              -app-secret references the app's secretEnv file

Previews are synced, given an expiry and discarded in the TUI, by a person.
Every command takes -socket (default: the local seagull socket).
`

// previewMain is `seagull preview ...`, run against the controller's socket.
func previewMain(args []string) error {
	return previewRun(args, os.Stdout)
}

// previewRun is previewMain with its output, for tests.
func previewRun(args []string, stdout io.Writer) error {
	return socketCommand("preview", previewUsage, args, stdout, socketCommands{
		"ls":  previewLs,
		"new": previewNew,
	})
}

func previewLs(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("preview ls", stdout)
	if _, err := parseArgs(fs, args, "preview ls"); err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	snap, err := b.Snapshot(context.Background())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tAPP\tBRANCH\tHOST\tEXPIRES\tSYNCED")
	for _, p := range snap.Previews {
		expires := "never"
		if !p.ExpiresAt.IsZero() {
			expires = p.ExpiresAt.Local().Format("2006-01-02 15:04")
		}
		synced := "no"
		if p.Synced != "" {
			synced = "yes"
		}
		printLine(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.App, p.Branch, p.Host, expires, synced)
	}
	return tw.Flush()
}

func previewNew(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("preview new", stdout)
	name := fs.String("name", "", "the preview's name and project (default APP-BRANCH)")
	host := fs.String("host", "", "the host it deploys to (default the app's host)")
	expire := fs.String("expire", "", "expire after this duration, such as 24h or 7d (default: never)")
	appSecret := fs.Bool("app-secret", false, "reference the app's secretEnv file (read only, never copied)")
	pos, err := parseArgs(fs, args, "preview new APP BRANCH [-name N] [-host H] [-expire D] [-app-secret]", "APP", "BRANCH")
	if err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	info, err := b.CreatePreview(context.Background(), model.PreviewSpec{App: pos[0], Branch: pos[1],
		Name: *name, Host: *host, Expire: *expire, AppSecret: *appSecret})
	if err != nil {
		return err
	}
	printLine(stdout, "created preview %s of app %s at branch %s (not synced: nothing deploys until a person syncs it)\n",
		info.Name, info.App, info.Branch)
	for _, c := range info.Clashes {
		printText(stdout, "clash (%s): %s\n", clashLabel(c, "sync"), c.Message)
	}
	return nil
}
