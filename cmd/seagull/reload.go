package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
)

// configWatchInterval is how often serve checks the config file for changes.
const configWatchInterval = 2 * time.Second

// reloadLoop applies config changes to ctrl until ctx is done. A SIGHUP
// always reloads; with w set (config.NewWatcher on the config file), so does a
// settled change of the file, checked every poll interval. serious is the
// -serious flag, which stays on over the config's tui.serious. A request on
// edits (an app added or removed over the socket, see editReload) reloads
// too, and is answered by closing it: every reload runs on this goroutine,
// so the watcher is never used from two, and an older read cannot land after
// a newer one.
func reloadLoop(ctx context.Context, ctrl *app.Controller, path string, serious bool, hup <-chan os.Signal, edits <-chan chan struct{}, w *config.Watcher, every time.Duration) {
	var tick <-chan time.Time
	if w != nil {
		t := time.NewTicker(every)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case done := <-edits:
			// The edit has just written the file: Mark it so the poll does
			// not reload the same change again.
			if w != nil {
				w.Mark()
			}
			reloadConfig(ctrl, path, serious, model.ByRequest)
			close(done)
		case <-hup:
			// Mark before the read, so an edit that lands during the load is
			// still seen by the next poll. A reload that the file already
			// caused is not reloaded again.
			if w != nil {
				w.Mark()
			}
			reloadConfig(ctrl, path, serious, model.ByRequest)
		case <-tick:
			if w.Poll() {
				reloadConfig(ctrl, path, serious, model.ByDaemon)
			}
		}
	}
}

// editReload is the reload an app edit runs (app.WithConfigFile): it asks
// reloadLoop for a reload and waits until it is done. Once ctx is done
// reloadLoop is gone, and the edit returns without a reload.
func editReload(ctx context.Context, edits chan<- chan struct{}) func() {
	return func() {
		done := make(chan struct{})
		select {
		case edits <- done:
		case <-ctx.Done():
			return
		}
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// reloadConfig loads the config file and hands it to the controller. The
// controller logs and records a failed load or apply; a bad file keeps the
// running config. by says who asked, for the event.
func reloadConfig(ctrl *app.Controller, path string, serious bool, by string) {
	cfg, err := config.Load(path)
	if err != nil {
		ctrl.ReloadFailedBy(by, err)
		return
	}
	ctrl.ReloadBy(by, cfg, serious || cfg.TUI.Serious)
}

// ntfyFactory is the controller's notifier for a notify block, nil without a
// ntfy channel. Used when a reload changes the block or the serious setting.
func ntfyFactory(log *slog.Logger) app.NotifierFactory {
	return func(n config.Notify, serious bool) app.Notifier {
		if n.Ntfy == nil {
			return nil
		}
		return notify.NewNtfy(*n.Ntfy, serious, log)
	}
}
