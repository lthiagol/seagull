// seagull is the GitOps controller for docker hosts, driven by a terminal UI:
// it polls git for desired state, reconciles apps against their docker host,
// and shows sync/health/diff live. `seagull serve` runs the controller
// headless on a local unix socket; `seagull --attach` points the TUI at it.
// No web UI, no TCP API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/server"
)

var version = "v0.1"

func main() {
	// git runs this binary as its GIT_ASKPASS for credentialed repos.
	if os.Getenv(gitcred.EnvAskPass) == "1" {
		os.Exit(gitcred.AskPass(os.Args[1:], os.Stdout))
	}
	if err := containerEnv(); err != nil {
		fail(err, false)
	}
	startLowMem(os.Args)
	configPath := flag.String("config", "", "path to config file (default: the first found, see the list above; with -attach only its theme, icons, tui, memory and attach settings are used)")
	cacheDir := flag.String("git-cache", "", "git checkout dir (default: persistent state dir — see docs/patterns.md)")
	var attach attachFlag
	flag.Var(&attach, "attach", "attach the TUI to the seagull serve at `TARGET` (socket path or ssh://[user@]host[:port][/socket], optionally NAME=TARGET to name the daemon; repeat for several daemons, which replaces the config's attach list; bare, the attach list of the config, else "+config.ClientSocketPath()+")")
	remoteBin := flag.String("remote-bin", "", "for an ssh:// attach: the seagull command on the remote host (default seagull on its PATH; give flags before the target)")
	showVersion := flag.Bool("version", false, "print version")
	serious := flag.Bool("serious", false, "plain toast texts, no mascot jokes (also tui.serious in the config)")
	flag.Usage = func() {
		printUsage(flag.CommandLine.Output())
		flag.PrintDefaults()
		fmt.Fprint(flag.CommandLine.Output(), agentFooter)
	}
	// After the flags are defined: `seagull help` lists them.
	if len(os.Args) > 1 {
		if sub, ok := commands[os.Args[1]]; ok {
			if err := sub.run(os.Args[2:]); err != nil {
				fail(err, sub.logged)
			}
			return
		}
	}
	_ = flag.CommandLine.Parse(joinAttach(os.Args[1:])) // exits on error
	if *showVersion {
		fmt.Println(versionLine())
		return
	}
	// Without the TUI, what would open it fails at once: nothing is loaded, created or dialled.
	if !hasTUI && (attach.on || flag.NArg() == 0) {
		fail(errNoTUI, false)
	}
	var err error
	switch {
	case attach.on:
		if flag.NArg() > 1 {
			flag.Usage()
			os.Exit(2)
		}
		targets := attach.targets
		if flag.NArg() == 1 {
			targets = append(targets, flag.Arg(0))
		}
		var list []config.Attach
		if list, err = attachList(targets, *configPath); err == nil {
			err = runAttachList(list, *remoteBin, *configPath, *serious)
		}
	case flag.NArg() > 0:
		flag.Usage()
		os.Exit(2)
	default:
		var path string
		if path, err = resolveConfig(*configPath); err == nil {
			if list := clientOnlyAttach(path); list != nil {
				err = runAttachList(list, *remoteBin, path, *serious)
			} else {
				err = run(path, *cacheDir, *serious)
			}
		}
	}
	if err != nil {
		fail(err, true)
	}
}

// errNoTUI is what a command that needs the TUI returns in the notui build
// (see tui_off.go). Only the notui build reaches it.
var errNoTUI = errors.New("this seagull was built without the TUI: run `seagull serve`, or attach from a machine with the full build")

// subcommand is one `seagull NAME ...` command. logged marks the ones whose
// error exit is a timestamped log line, as serve and the TUI run have always
// printed it; the others print the error as it is.
type subcommand struct {
	run    func(args []string) error
	logged bool
}

// commands routes `seagull NAME ...` ahead of the flag-based TUI run. A name
// not in it falls through to the flags, so an unknown word is a usage error.
// dial-stdio is hidden from the help: ssh runs it on the server host.
var commands = map[string]subcommand{
	"serve":       {serveMain, true},
	"init":        {initMain, false},
	"notify-test": {notifyTestMain, false},
	"skill":       {skillMain, false},
	"help":        {helpMain, false},
	"version":     {func(args []string) error { return versionMain(args, os.Stdout) }, false},
	"draft":       {draftMain, false},
	"app":         {appMain, false},
	"settings":    {settingsMain, false},
	"cred":        {credMain, false},
	"setup":       {setupCommand, false},
	"uninstall":   {uninstallCommand, false},
	"preview":     {previewMain, false},
	"dial-stdio":  {dialStdioMain, false},
}

// setupCommand is `seagull setup`. setupMain writes its own output, so only
// its exit status comes back.
func setupCommand(args []string) error {
	if code := setupMain(args, os.Stdout, os.Stderr, os.Geteuid(), nil); code != 0 {
		return exitCode(code)
	}
	return nil
}

// attachFlag is the repeatable --attach. Each value is one target, optionally
// named NAME=TARGET (config.ParseAttach). A bare --attach (the flag package
// passes "true") asks for the config's attach list, else the default socket;
// a target named "true" is written "./true".
type attachFlag struct {
	on      bool
	targets []string
}

func (a *attachFlag) String() string   { return strings.Join(a.targets, " ") }
func (a *attachFlag) IsBoolFlag() bool { return true }

func (a *attachFlag) Set(v string) error {
	a.on = true
	if v != "true" {
		a.targets = append(a.targets, v)
	}
	return nil
}

// joinAttach rewrites "--attach X" as "--attach=X". A flag that may be bare
// never takes the next argument in the flag package, which would stop at X and
// leave out a second --attach.
func joinAttach(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		if (a == "-attach" || a == "--attach") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
			a += "=" + args[i]
		}
		out = append(out, a)
	}
	return out
}

// attachList is the daemons an attach runs against: the --attach targets when
// there are any (they replace the config's list), else the config's attach
// list, else the default socket.
func attachList(targets []string, configPath string) ([]config.Attach, error) {
	if len(targets) == 0 {
		// A broken config is reported by attachOptions, which reads it too.
		if path, err := resolveConfig(configPath); err == nil {
			if ui, err := config.LoadUI(path); err == nil && len(ui.Attach) > 0 {
				return ui.Attach, nil
			}
		}
		targets = []string{config.ClientSocketPath()}
	}
	list := make([]config.Attach, len(targets))
	for i, t := range targets {
		list[i] = config.ParseAttach(t)
	}
	return config.CheckAttach(list)
}

// clientOnlyAttach is the attach list of a config with no hosts and no apps
// (a machine that only attaches), so a plain `seagull` attaches to it instead
// of starting an empty controller. nil for any other config, or one that does
// not load (its error is then the one a plain run reports).
func clientOnlyAttach(path string) []config.Attach {
	ui, err := config.LoadUI(path)
	if err != nil || len(ui.Attach) == 0 {
		return nil
	}
	cfg, err := config.Load(path)
	if err != nil || len(cfg.Hosts) > 0 || len(cfg.Apps) > 0 {
		return nil
	}
	return ui.Attach
}

// startController builds the controller from cfg. cacheDir defaults to the
// persistent state dir.
func startController(cfg *config.Config, cacheDir string, opts ...app.Option) (*app.Controller, string, error) {
	if cacheDir == "" {
		cacheDir = config.DefaultCacheDir()
	}
	ctrl, err := app.New(cfg, cacheDir, opts...)
	if err != nil {
		return nil, "", err
	}
	return ctrl, cacheDir, nil
}

// notifierFor starts the ntfy channel of cfg, nil when none is configured.
func notifierFor(cfg *config.Config, serious bool, log *slog.Logger) *notify.Ntfy {
	if cfg.Notify.Ntfy == nil {
		return nil
	}
	return notify.NewNtfy(*cfg.Notify.Ntfy, serious, log)
}

// notifyOpts is the controller option for the ntfy channel, none when n is nil.
func notifyOpts(n *notify.Ntfy) []app.Option {
	if n == nil {
		return nil
	}
	return []app.Option{app.WithNotifier(n)}
}

// exitCode is a non-zero exit with nothing to print: the command has already
// written its own output.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

// fail is the one error exit for every command: it prints err (cleaned, and
// as a log line when logged) and exits with its code, 1 unless it is an exitErr
// (2 for a usage error) or an exitCode.
func fail(err error, logged bool) {
	var code exitCode
	if errors.As(err, &code) {
		os.Exit(int(code))
	}
	if logged {
		log.Print(errText(err))
	} else {
		fmt.Fprintln(os.Stderr, errText(err))
	}
	var ee *exitErr
	if errors.As(err, &ee) {
		os.Exit(ee.code)
	}
	os.Exit(1)
}

// helpMain is `seagull help`: the usage `seagull -h` prints, on stdout.
func helpMain(args []string) error {
	if len(args) > 0 {
		return &exitErr{2, "usage: seagull help (for one command: seagull COMMAND -h)"}
	}
	flag.CommandLine.SetOutput(os.Stdout)
	flag.Usage()
	return nil
}

// versionMain is `seagull version`: the line `seagull -version` prints.
func versionMain(args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return &exitErr{2, "usage: seagull version"}
	}
	fmt.Fprintln(stdout, versionLine())
	return nil
}

// versionLine is what `seagull version` and `seagull -version` print.
func versionLine() string {
	if !hasTUI {
		return "seagull " + version + " (no TUI)"
	}
	return "seagull " + version
}

// notifyTestMain is `seagull notify-test [-config FILE]`: one test
// notification to the ntfy topic, then its HTTP status.
func notifyTestMain(args []string) error {
	fs := flag.NewFlagSet("notify-test", flag.ExitOnError)
	configPath := fs.String("config", "", "path to config file (default: the first found, see seagull -h)")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return &exitErr{2, "usage: seagull notify-test [-config FILE]"}
	}
	path, err := resolveConfig(*configPath)
	if err != nil {
		return err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if cfg.Notify.Ntfy == nil {
		return errors.New("no notify.ntfy block in the config")
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ntfy := notifierFor(cfg, false, logger)
	defer ntfy.Close()
	status, err := ntfy.Test(context.Background())
	if err != nil {
		return fmt.Errorf("ntfy: %w", err)
	}
	fmt.Printf("ntfy: HTTP %d\n", status)
	if status/100 != 2 {
		return fmt.Errorf("ntfy: HTTP %d", status)
	}
	return nil
}

// resolveConfig is the config file a command uses: the -config value, else
// the default lookup (config.Locate).
func resolveConfig(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	return config.Locate()
}

// agentFooter ends the top-level help for agents.
const agentFooter = "\nAre you an agent running seagull?\nRun `seagull skill` to get context on how to use it.\n"

// printUsage writes the command summary and the config lookup order.
func printUsage(w io.Writer) {
	if !hasTUI {
		fmt.Fprint(w, "this build has no TUI: a bare seagull, --attach and the setup wizard are refused (setup needs -yes or -print)\n\n")
	}
	fmt.Fprint(w, `usage:
  seagull [-config FILE]            run the controller with the TUI
  seagull serve [-config FILE]      run the controller headless on a unix socket
  seagull --attach [SOCKET]         attach the TUI to seagull serve
  seagull --attach ssh://[user@]host[:port][/SOCKET]  the same, over ssh
  seagull --attach A --attach B     one TUI on several daemons (repeat the flag; or attach: in the config)
  seagull notify-test [-config FILE]  send one test notification (notify.ntfy)
  seagull init [-path FILE] [-force] [...]  write a starter config (seagull init -h)
  seagull help                      print this help (the same as -h)
  seagull version                   print the version (the same as -version)
  seagull skill                     print the agent skill; install | uninstall (seagull skill -h)
  seagull draft ls|new|files|cat|put|rm-file  drafts over the socket (seagull draft -h)
  seagull preview ls|new            branch previews over the socket (seagull preview -h)
  seagull app ls|add|rm|set|sync    config apps over the socket (seagull app -h)
  seagull settings [-interval D]    the global git interval over the socket (seagull settings -h)
  seagull cred ls|add|rm            git credentials over the socket (seagull cred -h)
  sudo seagull setup [-print]       install or upgrade the systemd service, step by step
  sudo seagull uninstall [-print]   remove the service; -stacks and -purge remove more

config file, when -config is not given (the first that applies):
  $SEAGULL_CONFIG                   must exist if set
  $XDG_CONFIG_HOME/seagull/config.yaml, else ~/.config/seagull/config.yaml
  /etc/seagull/config.yaml

flags:
`)
}

// initMain is `seagull init [flags]`: writes a commented starter config to
// the first user location (or -path). Without the prefill flags it writes
// CHANGE-ME placeholders, which seagull refuses until they are edited.
func initMain(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	path := fs.String("path", "", "file to write (default: $SEAGULL_CONFIG, else ~/.config/seagull/config.yaml)")
	force := fs.Bool("force", false, "overwrite an existing file; the old one is kept as FILE.bak")
	var s config.Starter
	fs.StringVar(&s.HostName, "host-name", "", "name of the host entry (default: a CHANGE-ME placeholder)")
	fs.StringVar(&s.Docker, "docker", "", "the host's docker endpoint, a DOCKER_HOST value (default: empty, the ambient docker)")
	fs.StringVar(&s.AppName, "app-name", "", "name of the example app (default: a CHANGE-ME placeholder)")
	fs.StringVar(&s.Repo, "repo", "", "git repo of the example app (default: a CHANGE-ME placeholder)")
	fs.StringVar(&s.PathInRepo, "path-in-repo", "", "compose file inside the repo (default: docker-compose.yml)")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return &exitErr{2, "usage: seagull init [-path FILE] [-force] [-host-name NAME] [-docker ENDPOINT] [-app-name NAME] [-repo URL] [-path-in-repo PATH]"}
	}
	dst := *path
	if dst == "" {
		var err error
		if dst, err = config.DefaultWritePath(); err != nil {
			return err
		}
	}
	if err := config.WriteStarter(dst, s, *force); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", dst)
	fmt.Printf("edit the CHANGE-ME values, then run: seagull -config %s\n", dst)
	return nil
}

// attachBackend is the client for an attach target: an ssh:// address (ssh
// runs per connection) or a unix socket path.
func attachBackend(target, remoteBin string) (*remote.Backend, error) {
	if !strings.HasPrefix(target, "ssh://") {
		if remoteBin != "" {
			return nil, &exitErr{2, "--remote-bin needs an ssh:// attach target"}
		}
		return remote.New(target), nil
	}
	t, err := remote.ParseSSH(target)
	if err != nil {
		return nil, err
	}
	if remoteBin != "" {
		t.Bin = remoteBin
	}
	return remote.NewSSH(t), nil
}

// dialStdioMain is `seagull dial-stdio [SOCKET]`, the hidden relay that an
// ssh attach runs on the server host (see remote.DialStdio).
func dialStdioMain(args []string) error {
	if len(args) > 1 {
		return &exitErr{2, "usage: seagull dial-stdio [SOCKET]"}
	}
	socket := config.ClientSocketPath()
	if len(args) == 1 {
		socket = args[0]
	}
	return remote.DialStdio(socket, os.Stdin, os.Stdout)
}

// parseSocketMode reads serve's -socket-mode: 0600, or 0660 for the group. No
// world bits, so the socket is never open to every user.
func parseSocketMode(v string) (os.FileMode, error) {
	n, err := strconv.ParseUint(v, 8, 32)
	if err != nil || (n != 0o600 && n != 0o660) {
		return 0, &exitErr{2, fmt.Sprintf("serve: -socket-mode %q: want 0600 or 0660", v)}
	}
	return os.FileMode(n), nil
}

// serveMain is `seagull serve`: the controller headless, its client.Backend
// (client/local) served on a unix socket until SIGINT/SIGTERM.
func serveMain(args []string) error {
	// First, so a HUP during startup (systemctl reload right after start) is
	// buffered here rather than killing the process: with the default action
	// systemd sees a death by SIGHUP as a clean exit and does not restart it.
	// reloadLoop reads it once the service runs.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := fs.String("config", "", "path to config file (default: the first found, see seagull -h)")
	cacheDir := fs.String("git-cache", "", "git checkout dir (default: persistent state dir — see docs/patterns.md)")
	defSocket, defMode := serveSocket()
	socket := fs.String("socket", defSocket, "unix socket to serve on (a missing parent dir is created 0700, an existing one must be ours and not group/world-writable)")
	socketMode := fs.String("socket-mode", defMode, "octal mode of the socket: 0600, or 0660 so the socket's group can attach (the unit runs as group seagull)")
	logFormat := fs.String("log-format", "text", "log format on stderr: text or json")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	serious := fs.Bool("serious", false, "no gull moods in the event log or ntfy titles (also tui.serious in the config)")
	noWatch := fs.Bool("no-watch", false, "do not reload when the config file changes (SIGHUP still reloads)")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
	mode, err := parseSocketMode(*socketMode)
	if err != nil {
		return err
	}
	logger, err := newLogger(os.Stderr, *logFormat, *logLevel, os.Getenv("JOURNAL_STREAM") != "")
	if err != nil {
		return err
	}
	marker := configMarker(*socket)
	if err := firstStart(*configPath, marker, "/proc/self/mountinfo", logger); err != nil {
		return err
	}
	linkHome(rootHome, logger)
	path, err := resolveConfig(*configPath)
	if err != nil {
		return err
	}
	// Take the socket first: a second serve fails before starting a controller.
	ln, err := server.Listen(*socket, mode)
	if err != nil {
		return err
	}
	watcher, cfg, err := loadWatched(path, !*noWatch, config.Load)
	if err != nil {
		ln.Close()
		return err
	}
	markConfig(path, marker, logger)
	plain := *serious || cfg.TUI.Serious
	ntfy := notifierFor(cfg, plain, logger)
	// An app added or removed over the socket is live at once: reloadLoop
	// runs its reload, as it runs every other.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	edits := make(chan chan struct{})
	edit := app.WithConfigFile(path, editReload(ctx, edits))
	ctrl, cache, err := startController(cfg, *cacheDir, append(notifyOpts(ntfy),
		app.WithLogger(logger), app.WithSerious(plain), app.WithHistoryPrune(), app.WithNotifierFactory(ntfyFactory(logger)), edit)...)
	if err != nil {
		ln.Close()
		ntfy.Close()
		return err
	}
	// Drafts are optional: a read-only drafts dir is a warning, not a refusal.
	if err := app.CheckDraftsDir(cfg); err != nil {
		d := cfg.Drafts.DirOrDefault()
		logger.Warn("drafts dir not writable: drafts cannot be created", "dir", d, "err", err,
			"hint", "under systemd add ReadWritePaths="+d+" to the unit")
	}
	defer ctrl.Close()
	if err := checkContainerPaths(ctx, ctrl, logger, "/proc/self/mountinfo", cache, cfg.Drafts.DirOrDefault()); err != nil {
		ln.Close()
		ntfy.Close()
		return err
	}
	go ctrl.Start(ctx)
	go reloadLoop(ctx, ctrl, path, *serious, hup, edits, watcher, configWatchInterval)
	logger.Info("started", "version", version, "config", path, "apps", len(cfg.Apps), "hosts", len(cfg.Hosts),
		"git_cache", cache, "socket", *socket)
	server.Version = version
	if err := server.ServeOn(ctx, ln, server.Logged(server.Handler(local.New(ctrl)), logger)); err != nil {
		return err
	}
	logger.Info("stopped", "socket_removed", *socket)
	return nil
}

// checkContainerPaths refuses to start a seagull container (the image sets
// SEAGULL_CONTAINER=1) whose checkouts or drafts have another path on the
// host: their ./ binds would mount empty folders and still show Synced. When
// it cannot tell it only warns, so a working controller is not taken down.
func checkContainerPaths(ctx context.Context, ctrl *app.Controller, logger *slog.Logger, mountinfoFile string, dirs ...string) error {
	if os.Getenv("SEAGULL_CONTAINER") != "1" {
		return nil
	}
	mountinfo, err := os.ReadFile(mountinfoFile)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		err = ctrl.CheckHostPaths(ctx, string(mountinfo), dirs...)
	}
	if err == nil || errors.Is(err, app.ErrHostPath) {
		return err
	}
	logger.Warn("cannot check that seagull's folders have the same path on the host", "err", err)
	return nil
}

// loadWatched stamps the config file (when watch) before load reads it: an
// edit made during startup then reloads, instead of being taken as the
// baseline.
func loadWatched(path string, watch bool, load func(string) (*config.Config, error)) (*config.Watcher, *config.Config, error) {
	var w *config.Watcher
	if watch {
		w = config.NewWatcher(path)
	}
	cfg, err := load(path)
	return w, cfg, err
}

// newLogger builds serve's stderr logger. Under journald (JOURNAL_STREAM
// set) text lines drop the time key: the journal stamps them itself.
func newLogger(w io.Writer, format, level string, journal bool) (*slog.Logger, error) {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		return nil, &exitErr{2, fmt.Sprintf("-log-level %q: want debug, info, warn or error", level)}
	}
	opts := &slog.HandlerOptions{Level: lv}
	switch format {
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text":
		if journal {
			opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
				if len(groups) == 0 && a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			}
		}
		return slog.New(slog.NewTextHandler(w, opts)), nil
	}
	return nil, &exitErr{2, fmt.Sprintf("-log-format %q: want text or json", format)}
}
