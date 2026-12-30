//go:build !notui

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/client/multi"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/setup"
	"github.com/lthiagol/seagull/internal/tui"
)

// hasTUI is whether this build has the terminal UI: false in the notui build.
const hasTUI = true

func run(configPath, cacheDir string, serious bool) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	// The TUI owns stderr: the notifier logs nowhere.
	ntfy := notifierFor(cfg, serious || cfg.TUI.Serious, slog.New(slog.DiscardHandler))
	defer ntfy.Close()
	var ctrl *app.Controller
	edit := app.WithConfigFile(configPath, ownReload(&ctrl, configPath, serious))
	ctrl, cacheDir, err = startController(cfg, cacheDir, append(notifyOpts(ntfy), edit)...)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go ctrl.Start(ctx)

	fmt.Printf("seagull %s: %d app(s) on %d host(s); config %s; git cache %s\n",
		version, len(cfg.Apps), len(cfg.Hosts), configPath, cacheDir)
	return runTUI(ctx, local.New(ctrl), tui.Options{Theme: cfg.Theme, Icons: cfg.Icons, Serious: serious || cfg.TUI.Serious})
}

// ownReload is the reload that an app edit runs on this process's own controller, which
// is made after it.
func ownReload(ctrl **app.Controller, path string, serious bool) func() {
	return func() { reloadConfig(*ctrl, path, serious, model.ByRequest) }
}

func runTUI(ctx context.Context, b client.Backend, opts tui.Options) error {
	return play(tui.New(b, ctx, opts), os.Stderr)
}

// editor is a TUI that knows which edits of drafts it left in temp files.
type editor interface {
	tea.Model
	KeptEdits() []string
}

// play runs the TUI to its end, then names on w the edits of drafts that may not be
// saved. The screen that could say so is gone.
func play(m editor, w io.Writer, opts ...tea.ProgramOption) error {
	_, err := tea.NewProgram(m, opts...).Run()
	for _, path := range m.KeptEdits() {
		fmt.Fprintln(w, "seagull: an edit of a draft may not be saved, it is still in", path)
	}
	return err
}

// runAttachList starts the TUI against the daemons of list: one is attached
// alone, as always; several go through one multi-daemon client.
func runAttachList(list []config.Attach, remoteBin, configPath string, serious bool) error {
	if len(list) == 1 {
		return runAttach(list[0].Target, remoteBin, configPath, serious)
	}
	opts, err := attachOptions(configPath, serious)
	if err != nil {
		return err
	}
	var members []multi.Member
	closeAll := func() {
		for _, mb := range members {
			_ = mb.B.(io.Closer).Close()
		}
	}
	for _, a := range list {
		b, err := attachBackend(a.Target, remoteBin)
		if err != nil {
			closeAll()
			return err
		}
		transport := "socket"
		if strings.HasPrefix(a.Target, "ssh://") {
			transport = "ssh"
		}
		members = append(members, multi.Member{Name: a.Name, Transport: transport, B: b})
	}
	m, err := multi.New(members...)
	if err != nil {
		closeAll()
		return err
	}
	defer m.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := m.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	if !anyConnected(s.Daemons) {
		return errors.New("attach: no daemon answered (is `seagull serve` running on any of the daemons?)")
	}
	return runTUI(ctx, m, opts)
}

// anyConnected is whether one of the daemons answered its last read.
func anyConnected(ds []client.DaemonStatus) bool {
	for _, d := range ds {
		if d.State == client.DaemonConnected {
			return true
		}
	}
	return false
}

// runAttach starts the TUI against the server at target, a unix socket path
// or an ssh:// address. The config only supplies the theme, icon set and
// serious flag (see attachOptions).
func runAttach(target, remoteBin, configPath string, serious bool) error {
	opts, err := attachOptions(configPath, serious)
	if err != nil {
		return err
	}
	b, err := attachBackend(target, remoteBin)
	if err != nil {
		return err
	}
	defer b.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, err := b.Snapshot(ctx); err != nil {
		if strings.HasPrefix(target, "ssh://") {
			// dial-stdio already says whether seagull serve is running.
			return fmt.Errorf("attach: %w", err)
		}
		return fmt.Errorf("attach: %w (is `seagull serve` running?)", err)
	}
	return runTUI(ctx, b, opts)
}

// attachOptions is the TUI look for --attach: theme, icons and serious from
// the config (-config, else the default lookup, via config.LoadUI). With no
// config file anywhere, the defaults.
func attachOptions(configPath string, serious bool) (tui.Options, error) {
	path, err := resolveConfig(configPath)
	// No config, or a default one this user cannot read (the systemd
	// service's /etc/seagull): attach still runs, on the UI defaults.
	if errors.Is(err, config.ErrNoConfig) || errors.Is(err, config.ErrUnreadableDefault) {
		return tui.Options{Serious: serious}, nil
	}
	if err != nil {
		return tui.Options{}, err
	}
	cfg, err := config.LoadUI(path)
	if err != nil {
		return tui.Options{}, err
	}
	return tui.Options{Theme: cfg.Theme, Icons: cfg.Icons, Serious: serious || cfg.TUI.Serious}, nil
}

// runWizard is the setup wizard, the TUI for `seagull setup` without -print or -yes.
func runWizard(ctx context.Context, env *setup.Env) error {
	_, err := tea.NewProgram(setup.NewModel(ctx, env, setup.Steps())).Run()
	return err
}
