package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/plaintext"
)

// draftUsage is `seagull draft -h`. Sealing, rollback, discard and sync are
// not commands here: they are TUI actions, by design.
const draftUsage = `usage: seagull draft <command> [flags]
  ls                          list drafts
  new NAME -host H [-starter empty|minimal] [-secret-env PATH]
                              make a draft (not sealed: nothing deploys yet)
  new NAME -from APP [-host H] [-app-secret]
                              copy an app's folder at its deployed revision
                              (-app-secret references the app's secretEnv file)
  files NAME                  list the draft's files and folders
  cat NAME PATH               print a file (its version goes to stderr)
  put NAME PATH [-version V] [-file FILE]
                              write a file from FILE or stdin; V is the version
                              cat printed (omit it to create the file); prints the new version
  rm-file NAME PATH           remove a file or an empty folder

Drafts are sealed, rolled back and discarded in the TUI, by a person.
Every command takes -socket (default: the local seagull socket).
`

// draftMain is `seagull draft ...`, run against the controller's socket.
func draftMain(args []string) error {
	return draftRun(args, os.Stdin, os.Stdout, os.Stderr)
}

// draftRun is draftMain with its streams, for tests.
func draftRun(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return socketCommand("draft", draftUsage, args, stdout, socketCommands{
		"ls":      draftLs,
		"new":     draftNew,
		"files":   draftFiles,
		"cat":     func(args []string, stdout io.Writer) error { return draftCat(args, stdout, stderr) },
		"put":     func(args []string, stdout io.Writer) error { return draftPut(args, stdin, stdout) },
		"rm-file": draftRm,
	})
}

func draftLs(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("draft ls", stdout)
	if _, err := parseArgs(fs, args, "draft ls"); err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	snap, err := b.Snapshot(context.Background())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tHOST\tSEALS\tLAST SEAL\tFOLDER")
	for _, d := range snap.Drafts {
		last := "-"
		if !d.LastSeal.IsZero() {
			last = d.LastSeal.Local().Format("2006-01-02 15:04") + " " + plaintext.Value(d.LastMessage)
		}
		printLine(tw, "%s\t%s\t%d\t%s\t%s\n", d.Name, d.Host, d.Seals, last, d.Folder)
	}
	return tw.Flush()
}

func draftNew(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("draft new", stdout)
	host := fs.String("host", "", "the configured host the draft deploys to (required, unless -from: the app's host)")
	starter := fs.String("starter", "empty", "empty or minimal (one commented example service)")
	secret := fs.String("secret-env", "", "env file copied next to the compose file as .env (never in the draft)")
	from := fs.String("from", "", "copy this app's folder at its deployed revision")
	appSecret := fs.Bool("app-secret", false, "with -from: reference the app's secretEnv file (read only, never copied)")
	const synopsis = "draft new NAME -host H [-starter empty|minimal] [-secret-env PATH]"
	pos, err := parseArgs(fs, args, synopsis, "NAME")
	if err != nil {
		return err
	}
	if *from == "" && *host == "" {
		return usageErr(fs, synopsis, "draft new: -host is required")
	}
	if *from != "" && *starter != "empty" {
		return &exitErr{2, "draft new: -from takes no -starter"}
	}
	b := socketClient(*socket)
	defer b.Close()
	spec := model.DraftSpec{Name: pos[0], Host: *host, Starter: *starter, SecretEnv: *secret,
		From: *from, UseAppSecret: *appSecret}
	if *from != "" {
		spec.Starter = ""
	}
	info, err := b.CreateDraft(context.Background(), spec)
	if err != nil {
		return err
	}
	printCreated(stdout, info)
	return nil
}

// printCreated tells what a create made: the draft, then its clashes, or the
// reason its clash check did not run (never "no clashes" in that case).
func printCreated(stdout io.Writer, info model.DraftInfo) {
	printLine(stdout, "created draft %s in %s (not sealed: nothing deploys until a person seals it)\n", info.Name, info.Folder)
	if info.ClashNote != "" {
		printText(stdout, "%s\n", info.ClashNote)
	}
	for _, c := range info.Clashes {
		printText(stdout, "clash (%s): %s\n", clashLabel(c, "seal"), c.Message)
	}
}

func draftFiles(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("draft files", stdout)
	pos, err := parseArgs(fs, args, "draft files NAME", "NAME")
	if err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	det, err := b.DraftDetail(context.Background(), pos[0])
	if err != nil {
		return err
	}
	for _, f := range det.Files {
		if f.Dir {
			printLine(stdout, "%s/\n", f.Path)
			continue
		}
		printLine(stdout, "%s\t%d\n", f.Path, f.Size)
	}
	return nil
}

func draftCat(args []string, stdout, stderr io.Writer) error {
	fs, socket := socketFlags("draft cat", stdout)
	pos, err := parseArgs(fs, args, "draft cat NAME PATH", "NAME", "PATH")
	if err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	f, err := b.DraftRead(context.Background(), pos[0], pos[1])
	if err != nil {
		return err
	}
	printLine(stderr, "version: %s\n", f.Version)
	_, err = io.WriteString(stdout, f.Content)
	return err
}

func draftPut(args []string, stdin io.Reader, stdout io.Writer) error {
	fs, socket := socketFlags("draft put", stdout)
	version := fs.String("version", "", "the version cat printed (omit to create the file)")
	file := fs.String("file", "-", "file with the new content (- for stdin)")
	pos, err := parseArgs(fs, args, "draft put NAME PATH [-version V] [-file FILE]", "NAME", "PATH")
	if err != nil {
		return err
	}
	src := stdin
	if *file != "-" {
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		src = f
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	ver, err := b.DraftWrite(context.Background(), pos[0], pos[1], string(data), *version)
	if err != nil {
		return err
	}
	printLine(stdout, "%s\n", ver)
	return nil
}

func draftRm(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("draft rm-file", stdout)
	pos, err := parseArgs(fs, args, "draft rm-file NAME PATH", "NAME", "PATH")
	if err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	if err := b.DraftRemove(context.Background(), pos[0], pos[1]); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed %s from draft %s\n", pos[1], pos[0])
	return nil
}
