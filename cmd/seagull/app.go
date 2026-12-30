package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// appUsage is `seagull app -h`.
const appUsage = `usage: seagull app <command> [flags]
  ls                          list the config apps
  add NAME -repo URL -host HOST -path FILE [-ref R] [-secret-env FILE]
                              check the app (clone, compose, clashes, dry diff)
                              and add it to config.yaml with autoSync off
  rm NAME -yes                remove a config app from config.yaml (its
                              containers keep running)
  set NAME [-autosync on|off] [-interval D]
                              change a config app's autoSync or git interval
                              (e.g. 15m, or 0 for the global one)
  sync NAME                   sync the app now and print its state

Every command takes -socket (default: the local seagull socket).
`

// exitErr is an error with its own exit code.
type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

// appMain is `seagull app ...`, run against the controller's socket.
func appMain(args []string) error {
	return appRun(args, os.Stdout)
}

// appRun is appMain with its output, for tests.
func appRun(args []string, stdout io.Writer) error {
	return socketCommand("app", appUsage, args, stdout, socketCommands{
		"ls":   appLs,
		"add":  appAdd,
		"rm":   appRm,
		"set":  appSet,
		"sync": appSync,
	})
}

func appLs(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("app ls", stdout)
	if _, err := parseArgs(fs, args, "app ls"); err != nil {
		return err
	}
	b := socketClient(*socket)
	defer b.Close()
	snap, err := b.Snapshot(context.Background())
	if err != nil {
		return err
	}
	return writeAppLs(stdout, snap, time.Now())
}

// writeAppLs prints the config apps of a snapshot; now sets the LAST SYNC ages.
func writeAppLs(stdout io.Writer, snap client.Snapshot, now time.Time) error {
	// Drafts and previews are apps too in the snapshot: only config apps here.
	other := map[string]bool{}
	for _, d := range snap.Drafts {
		other[d.Name] = true
	}
	for _, p := range snap.Previews {
		other[p.Name] = true
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tHOST\tREPO\tREF\tREV\tAUTOSYNC\tINTERVAL\tSYNC\tHEALTH\tLAST SYNC")
	for _, a := range snap.Apps {
		if other[a.App] {
			continue
		}
		// A paused app syncs nothing, whatever its autoSync says: say so here.
		auto := onOff(a.AutoSync)
		if a.Paused {
			auto += " (paused)"
		}
		// INTERVAL is the app's own: "-" is the global one (seagull settings), and
		// "?" an older daemon, which reports neither.
		interval := dash(a.Interval)
		if snap.GitInterval == "" {
			interval = "?"
		}
		printLine(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.App, a.Host, dash(a.Repo), dash(a.Ref),
			dash(shortSha(a.Revision)), auto, interval, a.Sync, dash(string(a.Health)), lastSyncAgo(a.LastSync, now))
	}
	return tw.Flush()
}

// shortSha is the first 7 characters of a revision (the git short form).
func shortSha(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// lastSyncAgo is the age of a pass: never for a zero time, else 12s / 3m / 2h ago.
func lastSyncAgo(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func appAdd(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("app add", stdout)
	repo := fs.String("repo", "", "the git repo of the compose file (required)")
	host := fs.String("host", "", "the configured host the app deploys to (required)")
	ref := fs.String("ref", "", "branch, tag or commit (default: as an entry without ref)")
	path := fs.String("path", "", "the compose file inside the repo, e.g. docker-compose.yml (required)")
	secret := fs.String("secret-env", "", "env file on the server, read by seagull for interpolation")
	const synopsis = "app add NAME -repo URL -host HOST -path FILE [-ref R] [-secret-env FILE]"
	pos, err := parseArgs(fs, args, synopsis, "NAME")
	if err != nil {
		return err
	}
	if *repo == "" || *host == "" || *path == "" {
		return usageErr(fs, synopsis, "app add: -repo, -host and -path are required")
	}
	b := socketClient(*socket)
	defer b.Close()
	spec := model.AppSpec{Name: pos[0], Repo: *repo, Ref: *ref, Path: *path, Host: *host, SecretEnv: *secret}
	chk, err := b.CheckApp(context.Background(), spec)
	if err != nil {
		return err
	}
	printCheck(stdout, chk)
	if !chk.OK {
		return fmt.Errorf("app add: %s refused", spec.Name)
	}
	if _, err := b.AddApp(context.Background(), spec); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "added %s (autoSync off): sync it in the TUI\n", spec.Name)
	return nil
}

// printCheck shows a pre-check: revision, services, clashes, notes, the first diff
// lines, notes and the problems.
func printCheck(w io.Writer, chk model.AppCheck) {
	if chk.Revision != "" {
		printLine(w, "revision: %s\n", chk.Revision)
	}
	if len(chk.Services) > 0 {
		printLine(w, "services: %s\n", joinClean(chk.Services))
	}
	for _, c := range chk.Clashes {
		printText(w, "clash: %s\n", c)
	}
	for _, n := range chk.Notes {
		printText(w, "note: %s\n", n)
	}
	if chk.Diff != nil {
		const most = 10
		for i, it := range chk.Diff.Items {
			if i == most {
				fmt.Fprintf(w, "  ... %d more\n", len(chk.Diff.Items)-most)
				break
			}
			printLine(w, "  %s %s", strings.ToLower(string(it.Type)), it.Service)
			if it.Reason != "" {
				printLine(w, " (%s)", it.Reason)
			}
			fmt.Fprintln(w)
		}
	}
	for _, p := range chk.Problems {
		printText(w, "problem: %s\n", p)
	}
}

func appRm(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("app rm", stdout)
	yes := fs.Bool("yes", false, "confirm the removal")
	const synopsis = "app rm NAME -yes"
	pos, err := parseArgs(fs, args, synopsis, "NAME")
	if err != nil {
		return err
	}
	if !*yes {
		return usageErr(fs, synopsis, fmt.Sprintf("app rm: removing %s from the config needs -yes (its containers keep running)", pos[0]))
	}
	b := socketClient(*socket)
	defer b.Close()
	if err := b.RemoveApp(context.Background(), pos[0], pos[0]); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed %s from the config; its containers keep running\n", pos[0])
	return nil
}

func appSet(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("app set", stdout)
	autosync := fs.String("autosync", "", "on or off: sync the app on every pass")
	interval := fs.String("interval", "", "the app's git interval, e.g. 15m (0 for the global one)")
	const synopsis = "app set NAME [-autosync on|off] [-interval D]"
	pos, err := parseArgs(fs, args, synopsis, "NAME")
	if err != nil {
		return err
	}
	var s model.AppSettings
	var changes []string
	switch *autosync {
	case "":
	case "on", "off":
		on := *autosync == "on"
		s.AutoSync = &on
		changes = append(changes, "autoSync "+*autosync)
	default:
		return usageErr(fs, synopsis, "app set: -autosync is on or off")
	}
	if *interval != "" {
		s.Interval = interval
		changes = append(changes, "interval "+*interval)
	}
	if len(changes) == 0 {
		return usageErr(fs, synopsis, "app set: give -autosync, -interval or both")
	}
	b := socketClient(*socket)
	defer b.Close()
	if err := b.SetApp(context.Background(), pos[0], s); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: %s\n", pos[0], strings.Join(changes, ", "))
	return nil
}

// Pass-wait pacing; tests replace them.
var (
	syncPollEvery = 500 * time.Millisecond
	syncNow       = time.Now
	syncSleep     = time.Sleep
)

// appSync runs a sync of the app and waits for its pass to end. It prints the
// app's state and its last event; a sync that ended in error exits 1, and so
// does a paused app (nothing runs) or a pass still running at the timeout.
func appSync(args []string, stdout io.Writer) error {
	fs, socket := socketFlags("app sync", stdout)
	// A pass that applies may take 30 minutes, and the sync may wait for one first.
	timeout := fs.Duration("timeout", time.Hour, "how long to wait for the sync to end")
	const synopsis = "app sync NAME [-timeout D]"
	pos, err := parseArgs(fs, args, synopsis, "NAME")
	if err != nil {
		return err
	}
	// With no time to wait the sync might not even be sent.
	if *timeout <= 0 {
		return usageErr(fs, synopsis, "app sync: -timeout must be more than 0")
	}
	b := socketClient(*socket)
	defer b.Close()
	ctx := context.Background()
	before, err := b.Snapshot(ctx)
	if err != nil {
		return err
	}
	if a := appStatus(before, pos[0]); a != nil && a.Paused {
		return &exitErr{1, fmt.Sprintf("%s is paused: nothing synced (resume it first)", pos[0])}
	}
	start := syncNow()
	// Sync answers when the pass ends. Giving up on it only ends the wait: the
	// daemon goes on with the sync.
	syncCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	syncErr := b.Sync(syncCtx, pos[0])
	if syncErr != nil && syncCtx.Err() != nil {
		return stillSyncing(*timeout)
	}
	var snap client.Snapshot
	if syncErr == nil {
		snap, err = awaitPass(ctx, b, pos[0], start, *timeout, appStatus(before, pos[0]) != nil)
	} else {
		snap, err = b.Snapshot(ctx)
	}
	if err != nil {
		if syncErr != nil {
			return syncErr
		}
		return err
	}
	a := appStatus(snap, pos[0])
	if a == nil {
		if syncErr != nil {
			return syncErr
		}
		return fmt.Errorf("no app named %s", pos[0])
	}
	printLine(stdout, "%s: %s / %s", a.App, a.Sync, dash(string(a.Health)))
	switch {
	case a.Revision != "" && a.Sync == model.SyncError:
		printLine(stdout, ", still running %s", shortSha(a.Revision))
	case a.Revision != "":
		printLine(stdout, " at %s", shortSha(a.Revision))
	}
	fmt.Fprintln(stdout)
	evs, _, evErr := b.Events(ctx, client.EventQuery{App: a.App, Limit: 1})
	for _, ev := range evs {
		printText(stdout, "%s\n", ev.Summary)
	}
	if syncErr != nil {
		return syncErr
	}
	if a.Sync == model.SyncError {
		msg := a.Error
		if msg == "" {
			msg = "sync failed"
		}
		return &exitErr{1, msg}
	}
	return evErr
}

// awaitPass polls the snapshot until the app's pass ends: not in flight, and
// a LastSync after start. A sync queued behind a running pass is run after it,
// so the pass that answers is the one that started after start. An app just
// added has no status until its first pass ends, so a missing one is waited
// for; once seen (before the sync, or here), a missing one is a removed app.
func awaitPass(ctx context.Context, b client.Backend, name string, start time.Time, timeout time.Duration, seen bool) (client.Snapshot, error) {
	deadline := start.Add(timeout)
	for {
		snap, err := b.Snapshot(ctx)
		if err != nil {
			return snap, err
		}
		a := appStatus(snap, name)
		if a == nil && seen || a != nil && !a.InFlight && a.LastSync.After(start) {
			return snap, nil
		}
		seen = a != nil
		// Paused before the pass started (or with the sync still queued):
		// the controller drops it, so nothing will run.
		if a != nil && a.Paused && !a.InFlight {
			return snap, &exitErr{1, name + " is paused: nothing synced (resume it first)"}
		}
		left := deadline.Sub(syncNow())
		if left <= 0 {
			return snap, stillSyncing(timeout)
		}
		syncSleep(min(syncPollEvery, left))
	}
}

// stillSyncing is the error of a sync that did not end within the -timeout.
func stillSyncing(timeout time.Duration) error {
	return &exitErr{1, fmt.Sprintf("still syncing after %v", timeout)}
}

// appStatus is the snapshot's entry for the app, nil when there is none.
func appStatus(snap client.Snapshot, name string) *model.AppStatus {
	for i := range snap.Apps {
		if snap.Apps[i].App == name {
			return &snap.Apps[i]
		}
	}
	return nil
}
