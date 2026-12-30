package app

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"
	stdsync "sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
)

// A published draft is handed over to a config app of the same name, on the
// same host, that runs the published repo, ref and path. The handover is
// recorded in the registry (draft.Handover) and holds from then on: the app
// owns the project whatever its repo, ref or path become, and the draft is
// read-only until it is discarded. A config app of a draft's name that does
// not hand over is blocked: its error status says so, nothing is reconciled
// under that name, and the draft's containers are left alone. Placement
// (placeDrafts) runs on every config load, on publish and on discard.
//
// Ownership of a compose project is checked at every load (claimProject): the
// first app or draft that loads a project on a host owns it until it is
// removed or discarded, so two apps never reconcile one project.

// handedOverErr refuses a change to a draft that an app now owns.
func handedOverErr(name string) error {
	return draft.Invalid("draft %s is now app %s: read-only, the app owns its containers", name, name)
}

// handedOver reports whether an app owns draft name now.
func (c *Controller) handedOver(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.owned[name]
}

// writable refuses a change to a draft an app owns now.
func (c *Controller) writable(name string) error {
	if c.handedOver(name) {
		return handedOverErr(name)
	}
	return nil
}

// blockedText is the error status of a config app that takes a draft's name
// without a handover.
func blockedText(name string) string {
	return fmt.Sprintf("project owned by draft %s: publish the draft and point the app at its repo, ref and path; the draft keeps its containers", name)
}

// publishedInfo is a draft's publish record as the API shows it.
func publishedInfo(p *draft.Published) *model.DraftPublished {
	if p == nil {
		return nil
	}
	return &model.DraftPublished{URL: p.URL, Branch: p.Branch, Path: p.Path, Commit: p.Commit, At: p.At}
}

// handedTo reports whether config app a matches draft e's publish: same host,
// and the repo, ref and compose path the draft was published to. The first
// config load that matches records the handover (recordHandovers).
func handedTo(e draft.Entry, a config.App) bool {
	p := e.Published
	if p == nil || a.Host != e.Host {
		return false
	}
	return a.Repo == p.URL && a.Ref == p.Branch && path.Clean(a.Path) == path.Clean(path.Join(p.Path, e.Path))
}

// recordHandovers stores the handover of every draft a config app matches and
// that is not handed over yet. The caller holds draftMu (not c.mu: the
// registry write and the event come first). by is the events' By.
func (c *Controller) recordHandovers(apps []config.App, by string) error {
	for _, a := range apps {
		e, ok := c.drafts.Get(a.Name)
		if !ok || e.HandedOver != nil || !handedTo(e, a) {
			continue
		}
		e.HandedOver = &draft.Handover{App: a.Name, At: time.Now().UTC().Truncate(time.Second)}
		if err := c.drafts.Put(e); err != nil {
			return err
		}
		c.appendEvent(model.Event{Time: time.Now(), App: a.Name, Action: "handover", Result: "ok",
			Summary: "app " + a.Name + " runs the published project: the draft is read-only until it is discarded", By: by})
	}
	return nil
}

// cfgApp is the config app of the name, nil when there is none. Callers hold c.mu.
func (c *Controller) cfgApp(name string) *config.App {
	for i := range c.cfgApps {
		if c.cfgApps[i].Name == name {
			return &c.cfgApps[i]
		}
	}
	return nil
}

// placeDrafts sets c.apps and the draft owners from the config apps (c.cfgApps)
// and the registry. A config app that is not a draft's name is an app of its
// own. A draft is an app of its own, unless a recorded handover makes its app
// the config app of its name (owned), or a config app of its name does not
// hand over (blocked: the draft's app is kept, its status is the error).
// Each draft claims its own project on its host before any app loads (see
// claimProject). Callers hold c.mu.
func (c *Controller) placeDrafts() {
	wasBlocked := c.blocked
	c.owned, c.blocked = map[string]bool{}, map[string]string{}
	// By the registry and not by draftNames, which a discard clears a moment after
	// the entry is gone: the config app of the name takes it up at once, and is never
	// missing from the list.
	drafts := c.drafts.List()
	isDraft := map[string]bool{}
	for _, e := range drafts {
		isDraft[e.Name] = true
	}
	var apps []model.App
	for _, a := range c.cfgApps {
		if !isDraft[a.Name] && !c.isPreview(a.Name) {
			apps = append(apps, a.ToModel())
		}
	}
	blockedHost := map[string]string{}
	for _, e := range drafts {
		// A draft deploys as its own project (seal enforces it), so it claims
		// that project before any app loads, unless another owner holds it. A
		// handed-over draft's app has the same name, so its claim is the app's too:
		// what that app loaded since may be another project, and that claim stays
		// until the app leaves the config, as for any app.
		cfg := c.cfgApp(e.Name)
		if e.HandedOver != nil && cfg == nil {
			c.releaseClaimLocked(e.Name)
		}
		if _, holds := c.claimOf[e.Name]; e.HandedOver == nil || !holds {
			c.claimFreeLocked(e.Host, e.Name, e.Name)
		}
		switch {
		case e.HandedOver != nil:
			c.owned[e.Name] = true
			if cfg != nil {
				apps = append(apps, cfg.ToModel())
				break
			}
			apps = append(apps, c.draftApp(e))
			c.blocked[e.Name] = fmt.Sprintf("handed over to app %s, which is no longer in the config: add it back, or discard the draft", e.HandedOver.App)
			blockedHost[e.Name] = e.Host
		case cfg == nil:
			apps = append(apps, c.draftApp(e))
		default:
			apps = append(apps, c.draftApp(e))
			c.blocked[e.Name] = blockedText(e.Name)
			blockedHost[e.Name] = e.Host
		}
	}
	// A preview claims its project, then runs as an app of its own (see
	// previews.go). Its blocked reason, if any, is its error status.
	for _, e := range c.previews.List() {
		c.claimFreeLocked(e.Host, e.Project, e.Name)
		app, msg := c.previewApp(e)
		apps = append(apps, app)
		if msg != "" {
			c.blocked[e.Name] = msg
			blockedHost[e.Name] = e.Host
		}
	}
	for name, msg := range c.blocked {
		c.putStatus(&model.AppStatus{App: name, Host: blockedHost[name], Sync: model.SyncError,
			Error: msg, LastSync: time.Now()})
	}
	for name := range wasBlocked {
		if _, ok := c.blocked[name]; !ok {
			c.dropStatus(name)
		}
	}
	// A name that now deploys from elsewhere (a handover, a preview whose
	// source app moved) fetches at once: its clock was for the old repo. Nothing was
	// deployed from there yet either, so an error names no revision, and a paused app
	// gets one more look. A name that left is its remover's to forget (forgetAppLocked).
	placed := map[string]model.App{}
	for _, a := range apps {
		placed[a.Name] = a
	}
	for _, old := range c.apps {
		if a, ok := placed[old.Name]; ok && !sameSource(a, old) {
			c.states[old.Name].newSource(a.Repo != old.Repo)
		}
	}
	c.apps = apps
}

// claimProject gives app the compose project it loaded on its host, or refuses
// when another app or draft owns that project. It runs on every load. A load
// that finishes after its app left the config claims nothing: the release on
// removal already ran, and a claim now would never be released.
func (c *Controller) claimProject(app model.App, project string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.appLocked(app.Name); !ok || a.Host != app.Host {
		return fmt.Errorf("app %s is no longer in the config", app.Name)
	}
	if owner, ok := c.claims[app.Host+"\x00"+project]; ok && owner != app.Name {
		return fmt.Errorf("project %s owned by %s", project, owner)
	}
	c.claimLocked(app.Host, project, app.Name)
	return nil
}

// claimedBy is the owner of project on host; held reports whether one holds it.
func (c *Controller) claimedBy(host, project string) (owner string, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner, held = c.claims[host+"\x00"+project]
	return owner, held
}

// reserveName claims the project name on host for a new draft or preview of that
// name, before it is placed as an app. It refuses a name that an app, or another
// draft or preview being made, has. releaseClaimLocked gives it back.
func (c *Controller) reserveName(host, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, taken := c.appLocked(name)
	_, claims := c.claimOf[name]
	if taken || claims {
		return draft.Invalid("name %q is already an app, draft or preview", name)
	}
	if owner, held := c.claims[host+"\x00"+name]; held {
		return draft.Invalid("project %s owned by %s on host %s", name, owner, host)
	}
	c.claimLocked(host, name, name)
	return nil
}

// takeProject claims project on host for a draft or preview that is about to
// take it down, and returns "", or the app that owns the project instead: its
// containers must stay. The claim keeps other apps off the project meanwhile.
func (c *Controller) takeProject(host, project, name string) (otherOwner string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claimFreeLocked(host, project, name)
	if owner := c.claims[host+"\x00"+project]; owner != name {
		return owner
	}
	return ""
}

// claimFreeLocked claims project on host for owner unless another owner holds
// it: a claim is never taken over. Callers hold c.mu.
func (c *Controller) claimFreeLocked(host, project, owner string) {
	if cur, held := c.claims[host+"\x00"+project]; held && cur != owner {
		return
	}
	c.claimLocked(host, project, owner)
}

// orphaned is a handed-over draft whose config app has left the config: its
// containers have no owner but the draft.
func (c *Controller) orphaned(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.owned[name] && c.cfgApp(name) == nil
}

// claimLocked makes owner the owner of project on host, moving its claim off
// any project it held before. Callers hold c.mu.
func (c *Controller) claimLocked(host, project, owner string) {
	key := host + "\x00" + project
	if old, ok := c.claimOf[owner]; ok && old != key && c.claims[old] == owner {
		delete(c.claims, old)
	}
	c.claims[key] = owner
	c.claimOf[owner] = key
}

// releaseClaimLocked drops the project owner holds, when it still holds it.
// Callers hold c.mu.
func (c *Controller) releaseClaimLocked(owner string) {
	if key, ok := c.claimOf[owner]; ok {
		if c.claims[key] == owner {
			delete(c.claims, key)
		}
		delete(c.claimOf, owner)
	}
}

// publishLock is the lock that keeps one publish of a draft at a time. It is
// not draftMu: a push takes as long as the remote needs.
func (c *Controller) publishLock(name string) *stdsync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pubLocks[name] == nil {
		c.pubLocks[name] = &stdsync.Mutex{}
	}
	return c.pubLocks[name]
}

// checkPublishURL refuses a repo URL that git would read as an option, that
// carries a password or a token, or that has a query string or fragment. A
// user name is not a credential (ssh://git@host/x.git is fine). The error
// never echoes the URL.
func checkPublishURL(repo string) error {
	const cred = "repo: a credential in the URL is refused; use an ssh key or a git credential helper"
	switch {
	case repo == "":
		return draft.Invalid("repo: type the repo URL")
	case strings.HasPrefix(repo, "-"), strings.ContainsAny(repo, "\n\r\x00"):
		return draft.Invalid("repo: not a URL")
	case strings.Contains(repo, "://"):
		u, err := url.Parse(repo)
		if err != nil || source.CredentialAfterAuthority(repo) {
			return draft.Invalid("%s", cred)
		}
		if u.User != nil {
			_, hasPassword := u.User.Password()
			if hasPassword || u.Scheme == "http" || u.Scheme == "https" {
				return draft.Invalid("%s", cred)
			}
		}
		if u.RawQuery != "" || u.ForceQuery {
			return draft.Invalid("repo: a query string is refused, it carries tokens; use an ssh key or a git credential helper")
		}
		if u.Scheme == "" || (u.Host == "" && u.Scheme != "file") || u.Fragment != "" {
			return draft.Invalid("repo: want scheme://host/path, user@host:path or a local path")
		}
	default:
		// user:password@host:path, the scp form with a password.
		if user, _, found := strings.Cut(repo, "@"); found && strings.Contains(user, ":") {
			return draft.Invalid("%s", cred)
		}
	}
	return nil
}

// publishSnippet is the apps: entry that hands the draft over. Its name is the
// draft's, so the compose project stays the same.
func publishSnippet(e draft.Entry, p draft.Published) string {
	type entry struct {
		Name      string `yaml:"name"`
		Repo      string `yaml:"repo"`
		Ref       string `yaml:"ref"`
		Path      string `yaml:"path"`
		Host      string `yaml:"host"`
		SecretEnv string `yaml:"secretEnv,omitempty"`
		AutoSync  bool   `yaml:"autoSync"`
	}
	app := entry{Name: e.Name, Repo: p.URL, Ref: p.Branch, Path: path.Join(p.Path, e.Path), Host: e.Host, SecretEnv: e.SecretEnv}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string][]entry{"apps": {app}}); err != nil {
		return ""
	}
	enc.Close()
	return buf.String()
}

// publishRequest checks a publish request against the draft as it is now and
// returns the push options and a copy of the registry entry. The checks hold
// draftMu only for the read.
func (c *Controller) publishRequest(name string, spec model.PublishSpec) (draft.PublishOpts, draft.Entry, error) {
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	e, err := c.draftEntry(name)
	if err != nil {
		return draft.PublishOpts{}, draft.Entry{}, err
	}
	if spec.Confirm != name {
		return draft.PublishOpts{}, draft.Entry{}, draft.Invalid("type the draft name %q to publish it", name)
	}
	if err := c.writable(name); err != nil {
		return draft.PublishOpts{}, draft.Entry{}, err
	}
	if e.Seals == 0 {
		return draft.PublishOpts{}, draft.Entry{}, draft.Invalid("not sealed yet: seal the draft to publish it")
	}
	url := strings.TrimSpace(spec.URL)
	if err := checkPublishURL(url); err != nil {
		return draft.PublishOpts{}, draft.Entry{}, err
	}
	branch := strings.TrimSpace(spec.Branch)
	if branch == "" {
		branch = draft.Branch
	}
	if err := draft.CheckBranch(branch); err != nil {
		return draft.PublishOpts{}, draft.Entry{}, err
	}
	opts := draft.PublishOpts{URL: url, Branch: branch, Path: path.Clean(strings.TrimSpace(spec.Path))}
	if opts.Path == "." {
		opts.Path = ""
	}
	switch spec.History {
	case "", "full":
	case "squash":
		opts.Squash = true
		opts.Message = strings.TrimSpace(spec.Message)
	default:
		return draft.PublishOpts{}, draft.Entry{}, draft.Invalid("history %q: want full or squash", spec.History)
	}
	return opts, e, nil
}

// PublishDraft pushes the sealed history of a draft to a repo (see
// draft.Store.Publish) and records where it went. spec.Confirm must be the
// draft's name. Nothing unsealed is pushed: the result lists the changes that
// were left out, and carries the apps: entry that hands the draft over. The
// push holds no draft lock; the record is written after it, from a fresh read
// of the entry. A config app that matches the record takes the draft over at
// once.
func (c *Controller) PublishDraft(ctx context.Context, name string, spec model.PublishSpec) (model.PublishResult, error) {
	lock := c.publishLock(name)
	lock.Lock()
	defer lock.Unlock()
	start := c.clock()

	opts, snap, err := c.publishRequest(name, spec)
	if err != nil {
		return model.PublishResult{}, err
	}
	store := c.draftStore(name)
	prev := ""
	if snap.Published != nil {
		prev = snap.Published.Commit
	}
	// A private https remote authenticates as sync does: the git.credentials
	// entry of its host, through the askpass (the token stays in its file).
	env, gitArgs, cred, hasCred := c.git.CredFor(opts.URL)
	opts.Env, opts.GitArgs = env, gitArgs
	pushed, err := store.Publish(ctx, opts, prev)
	if err != nil {
		if hint, ok := source.AuthHint(opts.URL, cred, hasCred, err.Error()); ok {
			err = &publishErr{msg: hint, err: err}
		}
		return model.PublishResult{}, c.scrubPublish(err, spec.URL)
	}
	return c.recordPublish(name, store, opts, pushed, c.took(start))
}

// recordPublish writes the publish record from a fresh read of the draft, so a
// seal or an auto-sync change made during the push is kept, and places the
// draft again. took is how long the push took, for the event.
func (c *Controller) recordPublish(name string, store draft.Store, opts draft.PublishOpts, pushed draft.Pushed, took int64) (model.PublishResult, error) {
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	e, err := c.draftEntry(name)
	if err != nil {
		return model.PublishResult{}, err
	}
	e.Published = &draft.Published{URL: opts.URL, Branch: opts.Branch, Path: opts.Path, Commit: pushed.Commit,
		At: time.Now().UTC().Truncate(time.Second)}
	if err := c.drafts.Put(e); err != nil {
		return model.PublishResult{}, err
	}
	c.mu.Lock()
	cfg := append([]config.App(nil), c.cfgApps...)
	c.mu.Unlock()
	if err := c.recordHandovers(cfg, model.ByRequest); err != nil {
		return model.PublishResult{}, err
	}
	c.mu.Lock()
	c.placeDrafts()
	if c.owned[name] {
		c.stateLocked(name).pollClocks = pollClocks{} // the app checks at once
	}
	c.mu.Unlock()

	res := model.PublishResult{Commit: pushed.Commit, Unchanged: pushed.Unchanged, Snippet: publishSnippet(e, *e.Published)}
	if files, err := c.draftFolder(name).Snapshot(); err == nil {
		if changes, err := store.Pending(files); err == nil {
			res.Unsealed = toChanges(changes)
		}
	}
	kind := "full history"
	if opts.Squash {
		kind = "one squash commit"
	}
	summary := fmt.Sprintf("published to %s %s (%s) at %s", source.RedactURL(opts.URL), opts.Branch, kind, shortHash(pushed.Commit))
	if pushed.Unchanged {
		summary = fmt.Sprintf("published to %s %s: unchanged since %s", source.RedactURL(opts.URL), opts.Branch, shortHash(pushed.Commit))
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "publish", Result: "ok", Summary: summary, TookMs: took, By: model.ByRequest})
	return res, nil
}

// publishErr is a publish failure with the repo URL taken out of its text
// (git echoes the URL). It keeps the cause for errors.Is.
type publishErr struct {
	msg string
	err error
}

func (e *publishErr) Error() string { return e.msg }
func (e *publishErr) Unwrap() error { return e.err }

// scrubPublish removes the repo URL from an error text, git echoes it.
func (c *Controller) scrubPublish(err error, repo string) error {
	msg := source.ScrubURL(err.Error(), repo)
	if msg == err.Error() {
		return err
	}
	return &publishErr{msg: msg, err: err}
}
