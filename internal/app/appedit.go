package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// Config apps can be added and removed from seagull itself: the entry is
// spliced into config.yaml (config.AddApp/RemoveApp) and the controller
// reloads from the file at once. An add runs the same pre-check twice: once
// for the client to show (CheckApp), and again before the write, which a
// failure refuses. A check never reaches the store, the event history or
// the notifier.

// WithConfigFile names the config file add and remove edit, and the reload
// that applies it (cmd/seagull: Mark the file watcher, then reload as SIGHUP
// does). Without it add and remove answer model.ErrNoConfigFile. The path is
// made absolute: token files written next to it are named by absolute path.
func WithConfigFile(path string, reload func()) Option {
	return func(c *Controller) {
		if abs, err := filepath.Abs(path); path != "" && err == nil {
			path = abs
		}
		c.cfgPath = path
		c.cfgReload = reload
	}
}

// CheckApp runs the pre-check of spec: the entry must pass the config's own
// checks, the name must be new, the host configured, secretEnv readable, the
// repo and ref cloneable, the compose file loadable and free of blocking
// clashes. The dry diff against the host is returned. An error means the
// check could not run; problems are in the result. The spec's secretEnv
// values are masked in all of it: a compose error may quote an interpolated
// value, and a check must not read another app's secrets out.
func (c *Controller) CheckApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	chk, err := c.checkApp(ctx, spec)
	secrets := c.secrets.ofSpec(specApp(spec).ToModel())
	scrubCheck(&chk, secrets)
	if err != nil {
		err = errors.New(scrubSecrets(err.Error(), secrets))
	}
	return chk, err
}

func (c *Controller) checkApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	var chk model.AppCheck
	problem := func(format string, args ...any) {
		chk.Problems = append(chk.Problems, fmt.Sprintf(format, args...))
	}
	a := specApp(spec)
	if err := checkEntry(a); err != nil {
		problem("%v", err)
		return chk, nil
	}
	// The name becomes a compose project and a checkout key: the draft rule.
	if err := draft.CheckName(a.Name); err != nil {
		problem("app name %q: want 1-41 characters of a-z, 0-9 and - (not starting with -)", a.Name)
		return chk, nil
	}
	c.mu.Lock()
	taken := c.cfgApp(a.Name) != nil || c.draftNames[a.Name]
	c.mu.Unlock()
	if _, ok := c.appFor(a.Name); ok || taken || c.isPreview(a.Name) {
		problem("name %q is already an app, draft or preview", a.Name)
	}
	rt, hostOK := c.runtimeFor(a.Host)
	if !hostOK {
		problem("host %q is not a configured host", a.Host)
	}
	if strings.TrimSpace(a.Path) == "" {
		// A blank path names the checkout dir itself, which no pass can load.
		problem("path is required: the compose file inside the repo, e.g. docker-compose.yml")
	}
	if a.SecretEnv != "" {
		// Opened only: its content never goes into a response.
		f, err := os.Open(source.ExpandPath(a.SecretEnv))
		if err != nil {
			problem("secretEnv: %v", err)
		} else {
			f.Close()
		}
	}
	if len(chk.Problems) > 0 {
		return chk, nil
	}
	m := a.ToModel()
	proj, path, err := c.git.Load(ctx, m)
	if err != nil {
		problem("repo %s at ref %q: %v", source.RedactURL(m.Repo), m.Ref, err)
		return chk, nil
	}
	if rev, err := c.git.Revision(ctx, m); err == nil {
		chk.Revision = rev
	}
	for s := range proj.Services {
		chk.Services = append(chk.Services, s)
	}
	sort.Strings(chk.Services)
	cl, err := c.clashesOf(ctx, orc.Deploy{Name: m.Name, Host: m.Host, Project: proj})
	if err != nil {
		return model.AppCheck{}, fmt.Errorf("clash check: %w", err)
	}
	for _, x := range cl {
		chk.Clashes = append(chk.Clashes, x.Message)
		if x.Blocking {
			problem("clash: %s", x.Message)
		}
	}
	// An add holds appEditMu here: a host that hangs must not keep it.
	ctx, cancel := context.WithTimeout(ctx, c.scanBound())
	defer cancel()
	// The dry diff: no bind state (nothing is saved), and the project just
	// loaded, so the claim registry is not touched.
	// Two apps on one project would each undo the other, and a restart could give
	// it to the new one. A project already running unowned is adopted: say so.
	project := model.ProjectOf(m, proj)
	if owner := c.projectOwner(m.Host, project); owner != "" {
		problem("project %s on %s is deployed by %s: give the compose file another name:, or remove %s first", project, m.Host, owner, owner)
	} else {
		if cs, err := rt.ListContainers(ctx, project); err == nil && len(cs) > 0 {
			chk.Notes = append(chk.Notes, fmt.Sprintf("project %s is already running on %s: adding adopts it", project, m.Host))
		}
	}
	rec := &orc.Reconciler{Source: loadedSource{proj, path}, Runtime: rt, StateDir: c.stateDir}
	st, err := rec.Reconcile(ctx, m, false)
	switch {
	case err != nil:
		problem("diff: %v", err)
	case st.Error != "":
		problem("diff: %s", st.Error)
	default:
		chk.Diff = st.Diff
	}
	chk.OK = len(chk.Problems) == 0
	return chk, nil
}

// loadedSource answers a project already loaded, with its compose file's
// path (relative binds resolve against its dir, as in a real pass).
type loadedSource struct {
	proj *model.ComposeProject
	path string
}

func (s loadedSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	return s.proj, s.path, nil
}

// projectOwner is the app, draft or preview on host that deploys project, "" for none.
// One whose first pass has not loaded it yet has no claim: its status may name it.
func (c *Controller) projectOwner(host, project string) string {
	if owner, held := c.claimedBy(host, project); held {
		return owner
	}
	for _, a := range c.appList() {
		if a.Host != host {
			continue
		}
		var desired *model.ComposeProject
		if st, ok := c.Store.Get(a.Name); ok {
			desired = st.Desired
		}
		if model.ProjectOf(a, desired) == project {
			return a.Name
		}
	}
	return ""
}

// scrubCheck masks secrets in every text of chk.
func scrubCheck(chk *model.AppCheck, secrets []string) {
	if len(secrets) == 0 {
		return
	}
	for _, l := range [][]string{chk.Problems, chk.Clashes, chk.Notes, chk.Services} {
		for i, v := range l {
			l[i] = scrubSecrets(v, secrets)
		}
	}
	if chk.Diff == nil {
		return
	}
	for i := range chk.Diff.Items {
		it := &chk.Diff.Items[i]
		it.Reason = scrubSecrets(it.Reason, secrets)
		it.Container = scrubSecrets(it.Container, secrets)
		it.Image = scrubSecrets(it.Image, secrets)
		for j := range it.Changes {
			ch := &it.Changes[j]
			scrubArgvChange(ch, secrets)
			ch.Old, ch.New = scrubSecrets(ch.Old, secrets), scrubSecrets(ch.New, secrets)
			for k, v := range ch.Keys {
				ch.Keys[k] = scrubSecrets(v, secrets)
			}
			for k, v := range ch.Added {
				ch.Added[k] = scrubSecrets(v, secrets)
			}
		}
	}
}

// specApp is the config entry a spec saves: autoSync always off.
func specApp(s model.AppSpec) config.App {
	return config.App{Name: s.Name, Repo: s.Repo, Ref: s.Ref, Path: s.Path, Host: s.Host, SecretEnv: s.SecretEnv}
}

// checkEntry runs config.Load's checks on a alone, by loading a file that
// holds only that entry.
func checkEntry(a config.App) error {
	e := map[string]string{"name": a.Name, "repo": a.Repo, "host": a.Host}
	for k, v := range map[string]string{"ref": a.Ref, "path": a.Path, "secretEnv": a.SecretEnv} {
		if v != "" {
			e[k] = v
		}
	}
	raw, err := yaml.Marshal(map[string]any{"apps": []map[string]string{e}})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "seagull-appcheck-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		return err
	}
	_, err = config.Load(p)
	return err
}

// AddApp checks spec again and, when it passes, writes it to the config file
// and reloads, so the app is live at once (autoSync off). A failed check is
// model.ErrAppRefused with the problems, and the file is left as it was.
func (c *Controller) AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	if c.cfgPath == "" {
		return model.AppCheck{}, model.ErrNoConfigFile
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	chk, err := c.CheckApp(ctx, spec)
	if err != nil {
		return chk, err
	}
	if !chk.OK {
		return chk, fmt.Errorf("%w: %s", model.ErrAppRefused, strings.Join(chk.Problems, "; "))
	}
	if err := config.AddApp(c.cfgPath, specApp(spec)); err != nil {
		return chk, err
	}
	c.cfgReload()
	if _, ok := c.appFor(spec.Name); !ok {
		return chk, fmt.Errorf("app %s was written to %s but the reload did not pick it up: %s",
			spec.Name, c.cfgPath, c.reloadError())
	}
	return chk, nil
}

// RemoveApp deletes config app name from the config file and reloads. Its
// containers keep running (the networks and volumes show as orphans). confirm must be the name;
// previews and drafts are refused with a hint to discard them instead.
func (c *Controller) RemoveApp(name, confirm string) error {
	if c.cfgPath == "" {
		return model.ErrNoConfigFile
	}
	if confirm != name {
		return draft.Invalid("type the app name to remove it")
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	c.mu.Lock()
	isCfg, isDraft := c.cfgApp(name) != nil, c.draftNames[name]
	c.mu.Unlock()
	switch {
	case isCfg:
	case c.isPreview(name):
		return draft.Invalid("%s is a preview: discard it instead", name)
	case isDraft:
		return draft.Invalid("%s is a draft: discard it instead", name)
	default:
		return draft.Invalid("%s is not a config app", name)
	}
	if err := config.RemoveApp(c.cfgPath, name); err != nil {
		return err
	}
	c.cfgReload()
	c.mu.Lock()
	still := c.cfgApp(name) != nil
	c.mu.Unlock()
	if still {
		return fmt.Errorf("app %s was removed from %s but the reload did not apply it: %s", name, c.cfgPath, c.reloadError())
	}
	return nil
}

// SetApp changes the autoSync and interval of config app name in the config
// file and reloads, so the change is live at once. A nil field is left as it
// is. A draft's autoSync is set in the draft's view and a preview is not in
// the config: both are refused.
func (c *Controller) SetApp(name string, s model.AppSettings) error {
	if c.cfgPath == "" {
		return model.ErrNoConfigFile
	}
	var interval *config.Duration
	if s.Interval != nil {
		d, err := parseInterval(*s.Interval)
		if err != nil {
			return err
		}
		interval = &d
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	c.mu.Lock()
	var old config.App
	cur := c.cfgApp(name)
	isCfg, isDraft := cur != nil, c.draftNames[name]
	if cur != nil {
		old = *cur
	}
	c.mu.Unlock()
	switch {
	case isCfg:
	case c.isPreview(name):
		return draft.Invalid("%s is a preview: it is not a config app", name)
	case isDraft:
		return draft.Invalid("%s is a draft: set its autoSync in the draft's view", name)
	default:
		return draft.Invalid("%s is not a config app", name)
	}
	wantAuto, wantInterval := old.AutoSync, time.Duration(old.Interval)
	if s.AutoSync != nil {
		wantAuto = *s.AutoSync
	}
	if interval != nil {
		wantInterval = time.Duration(*interval)
	}
	if err := config.SetAppSettings(c.cfgPath, name, s.AutoSync, interval); err != nil {
		return err
	}
	c.cfgReload()
	a, ok := c.appFor(name)
	if !ok || a.AutoSync != wantAuto || a.Interval != wantInterval {
		return fmt.Errorf("app %s was changed in %s but the reload did not apply it: %s", name, c.cfgPath, c.reloadError())
	}
	return nil
}

// SetSettings changes the config's own settings (the git interval) in the
// config file and reloads, so the change is live at once. A nil field is left
// as it is.
func (c *Controller) SetSettings(s model.Settings) error {
	if c.cfgPath == "" {
		return model.ErrNoConfigFile
	}
	if s.Interval == nil {
		return nil
	}
	d, err := parseInterval(*s.Interval)
	if err != nil {
		return err
	}
	c.appEditMu.Lock()
	defer c.appEditMu.Unlock()
	if err := config.SetInterval(c.cfgPath, d); err != nil {
		return err
	}
	c.cfgReload()
	c.mu.Lock()
	got := c.interval
	c.mu.Unlock()
	if got != time.Duration(d) {
		return fmt.Errorf("the interval was changed in %s but the reload did not apply it: %s", c.cfgPath, c.reloadError())
	}
	return nil
}

// GitInterval is the git interval of an app that sets none: the config's, else
// the default.
func (c *Controller) GitInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gitIntervalLocked(model.App{})
}

// parseInterval reads a git interval: a Go duration of at least 5s, or "0" or
// "" for the default.
func parseInterval(s string) (config.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, draft.Invalid("interval %q: want a duration like 30m, or 0 for the default", s)
	}
	if d != 0 && d < config.MinInterval {
		return 0, draft.Invalid("interval %s: at least %s, or 0 for the default", s, config.MinInterval)
	}
	return config.Duration(d), nil
}

// reloadError is the last failed reload, "" after a good one.
func (c *Controller) reloadError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reloadErr
}
