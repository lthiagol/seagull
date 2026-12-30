package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/source"
)

// draftsFile is the registry under the state dir.
const draftsFile = "drafts.json"

// draftCompose is the compose file of every draft.
const draftCompose = "compose.yaml"

// minimalCompose is the "minimal" starter: no services, one commented example.
const minimalCompose = `# Compose file of this draft. Seal to deploy.
# services:
#   web:
#     image: nginx:1.27-alpine
#     ports: ["8080:80"]
services: {}
`

// loadDrafts reads the draft and the preview registry; startDrafts places them.
func (c *Controller) loadDrafts(cfg *config.Config) error {
	perm, err := draftPerm(cfg.Drafts.Group)
	if err != nil {
		return err
	}
	c.draftDir, c.draftPerm, c.draftGroup = cfg.Drafts.DirOrDefault(), perm, cfg.Drafts.Group
	reg, err := draft.LoadRegistry(filepath.Join(c.stateDir, draftsFile))
	if err != nil {
		return err
	}
	c.drafts = reg
	previews, err := preview.LoadRegistry(filepath.Join(c.stateDir, previewsFile))
	if err != nil {
		return err
	}
	c.previews = previews
	c.mu.Lock()
	for _, e := range reg.List() {
		c.draftNames[e.Name] = true
	}
	c.cfgApps = cfg.Apps
	c.mu.Unlock()
	return nil
}

// startNames are the names that apps run under once startDrafts has placed them.
func (c *Controller) startNames() map[string]bool {
	names := map[string]bool{}
	for _, a := range c.cfgApps {
		names[a.Name] = true
	}
	for _, e := range c.drafts.List() {
		names[e.Name] = true
	}
	for _, e := range c.previews.List() {
		names[e.Name] = true
	}
	return names
}

// startDrafts places every draft and preview as an app (see placeDrafts for a config
// app of the same name).
func (c *Controller) startDrafts() error {
	c.draftMu.Lock()
	err := c.recordHandovers(c.cfgApps, "") // the config changed while seagull was down
	c.draftMu.Unlock()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.placeDrafts()
	c.mu.Unlock()
	return nil
}

// draftPerm is the folder permission set for drafts.group ("" = owner only).
func draftPerm(group string) (draft.Perm, error) {
	if group == "" {
		return draft.DefaultPerm(), nil
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return draft.Perm{}, fmt.Errorf("drafts.group %q: %w", group, err)
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return draft.Perm{}, fmt.Errorf("drafts.group %q: gid %q: %w", group, g.Gid, err)
	}
	return draft.GroupPerm(gid), nil
}

// previewsFile is the branch preview registry under the state dir.
const previewsFile = "previews.json"

// draftFolder is a draft's working folder.
func (c *Controller) draftFolder(name string) draft.Folder {
	return draft.Folder{Root: filepath.Join(c.draftDir, name), Perm: c.draftPerm}
}

// draftStore is a draft's bare git store, under the state dir.
func (c *Controller) draftStore(name string) draft.Store {
	return draft.Store{Dir: filepath.Join(c.stateDir, "drafts", name+".git")}
}

// draftApp is the app a draft is to the rest of seagull: its repo is the
// bare store, branch main, autoSync as the person set it (off by default).
func (c *Controller) draftApp(e draft.Entry) model.App {
	return model.App{
		Name:      e.Name,
		Repo:      "file://" + c.draftStore(e.Name).Dir,
		Ref:       draft.Branch,
		Path:      e.Path,
		Host:      e.Host,
		SecretEnv: e.SecretEnv,
		AutoSync:  e.AutoSync,
	}
}

// draftInfo is a registry entry as the API shows it.
func (c *Controller) draftInfo(e draft.Entry) model.DraftInfo {
	info := model.DraftInfo{
		Name: e.Name, Host: e.Host, Folder: c.draftFolder(e.Name).Root, Path: e.Path,
		Seals: e.Seals, LastSeal: e.LastSeal, LastMessage: e.LastMessage, AutoSync: e.AutoSync,
		Published: publishedInfo(e.Published), SecretEnv: e.SecretEnv,
	}
	if e.From != nil {
		info.From = &model.DraftFrom{App: e.From.App, Revision: e.From.Revision}
	}
	info.HandedOver = c.handedOver(e.Name)
	info.Orphaned = c.orphaned(e.Name)
	return info
}

// Drafts lists the drafts, by name. It reads the registry only.
func (c *Controller) Drafts() []model.DraftInfo {
	var out []model.DraftInfo
	for _, e := range c.drafts.List() {
		out = append(out, c.draftInfo(e))
	}
	return out
}

// draftEntry is the registry entry of a draft.
func (c *Controller) draftEntry(name string) (draft.Entry, error) {
	e, ok := c.drafts.Get(name)
	if !ok {
		return draft.Entry{}, fmt.Errorf("%w %q", draft.ErrNoDraft, name)
	}
	return e, nil
}

// unsealed reports whether a draft has no seal yet, so it has no store to
// reconcile from. Its status says so instead of a clone error. An app that
// took the draft over has its own repo.
func (c *Controller) unsealed(name string) bool {
	e, ok := c.drafts.Get(name)
	return ok && e.Seals == 0 && !c.handedOver(name)
}

// unsealedStatus is the status of a draft with no seal yet.
func unsealedStatus(a model.App) *model.AppStatus {
	return &model.AppStatus{
		App: a.Name, Host: a.Host, AutoSync: a.AutoSync, Sync: model.SyncUnknown,
		Warnings: []string{"not sealed yet: seal the draft to deploy it"}, LastSync: time.Now(),
	}
}

// CreateDraft makes a draft: a working folder with the starter (or, with
// From, a copy of an app's folder), an empty bare store and a registry entry.
// It is not sealed, so nothing is deployed yet. The name must be free as an
// app or draft and as a compose project on the host (no containers of that
// project may run there). The result lists what the draft clashes with
// (Clashes); a blocking clash does not refuse the draft, it stops the seal.
func (c *Controller) CreateDraft(ctx context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	var from *fromCopy
	if spec.From != "" {
		if spec.Starter != "" {
			return model.DraftInfo{}, draft.Invalid("a draft from an app takes no starter")
		}
		if spec.Name == "" {
			spec.Name = spec.From + "-draft"
		}
		app, ok := c.appFor(spec.From)
		if !ok {
			return model.DraftInfo{}, draft.Invalid("app %q: no such app to copy", spec.From)
		}
		if spec.Host == "" {
			spec.Host = app.Host
		}
	}
	if err := draft.CheckName(spec.Name); err != nil {
		return model.DraftInfo{}, err
	}
	starter := spec.Starter
	switch starter {
	case "", "empty":
		starter = "empty"
	case "minimal":
	default:
		return model.DraftInfo{}, draft.Invalid("unknown starter %q (want empty or minimal)", starter)
	}
	if strings.ContainsAny(spec.SecretEnv, "\n\r\x00") {
		return model.DraftInfo{}, draft.Invalid("secretEnv: not a path")
	}
	if _, taken := c.appFor(spec.Name); taken {
		return model.DraftInfo{}, draft.Invalid("name %q is already an app or draft", spec.Name)
	}
	rt, ok := c.runtimeFor(spec.Host)
	if !ok {
		return model.DraftInfo{}, errUnknownHost(spec.Name, spec.Host)
	}
	live, err := c.listBounded(ctx, rt, spec.Name)
	if err != nil {
		return model.DraftInfo{}, fmt.Errorf("observe host %s: %w", spec.Host, err)
	}
	if len(live) > 0 {
		return model.DraftInfo{}, draft.Invalid("a compose project %q already runs on host %s", spec.Name, spec.Host)
	}
	if owner, held := c.claimedBy(spec.Host, spec.Name); held && owner != spec.Name {
		return model.DraftInfo{}, draft.Invalid("project %s owned by %s on host %s", spec.Name, owner, spec.Host)
	}
	if spec.From != "" {
		if from, err = c.readAppFolder(ctx, spec); err != nil {
			return model.DraftInfo{}, err
		}
	}

	e, err := c.addDraft(spec, starter, from)
	if err != nil {
		return model.DraftInfo{}, err
	}
	info := c.draftInfo(e)
	files, err := c.draftFolder(e.Name).Snapshot()
	if err != nil {
		info.ClashNote = clashNotRun(err)
		return info, nil
	}
	proj, err := c.draftProject(e, files)
	if err != nil {
		info.ClashNote = clashNotRun(err)
		return info, nil
	}
	if info.Clashes, err = c.draftClashes(ctx, e, proj); err != nil {
		return model.DraftInfo{}, fmt.Errorf("clash check: %w (the draft is kept)", err)
	}
	return info, nil
}

// addDraft makes the folder, store and registry entry of a new draft and places
// it as an app. It takes draftMu, so it reads nothing from docker.
func (c *Controller) addDraft(spec model.DraftSpec, starter string, from *fromCopy) (_ draft.Entry, err error) {
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	// Again, now with a claim: the reads before this took a while.
	if err := c.reserveName(spec.Host, spec.Name); err != nil {
		return draft.Entry{}, err
	}
	defer func() {
		if err != nil {
			c.mu.Lock()
			c.releaseClaimLocked(spec.Name)
			c.mu.Unlock()
		}
	}()
	folder := c.draftFolder(spec.Name)
	if _, err := os.Lstat(folder.Root); err == nil {
		return draft.Entry{}, draft.Invalid("folder %s already exists", folder.Root)
	}
	if err := os.MkdirAll(c.draftDir, 0o750); err != nil {
		return draft.Entry{}, fmt.Errorf("drafts dir: %w", draftsWriteErr(c.draftDir, err))
	}
	if err := folder.Init(); err != nil {
		return draft.Entry{}, fmt.Errorf("create folder: %w", draftsWriteErr(c.draftDir, err))
	}
	cleanup := func() {
		os.RemoveAll(folder.Root)
		c.draftStore(spec.Name).Remove()
	}
	e := draft.Entry{
		Name: spec.Name, Host: spec.Host, Project: spec.Name, Path: draftCompose,
		SecretEnv: spec.SecretEnv, Created: time.Now().UTC().Truncate(time.Second),
	}
	summary := "draft created on " + spec.Host + " (" + starter + " starter), not sealed"
	switch {
	case from != nil:
		if err := writeFromCopy(folder, from, spec.Name); err != nil {
			cleanup()
			return draft.Entry{}, err
		}
		e.Path = from.compose
		if from.secret != "" {
			e.SecretEnv = from.secret
		}
		e.From = &draft.From{App: from.app.Name, Revision: from.rev}
		summary = "draft created on " + spec.Host + " from app " + from.app.Name + " at " + shortHash(from.rev) + ", not sealed"
	case starter == "minimal":
		if _, err := folder.Write(draftCompose, []byte(minimalCompose), ""); err != nil {
			cleanup()
			return draft.Entry{}, err
		}
	}
	if _, err := draft.Init(c.draftStore(spec.Name).Dir); err != nil {
		cleanup()
		return draft.Entry{}, err
	}
	if err := c.drafts.Put(e); err != nil {
		cleanup()
		return draft.Entry{}, err
	}
	c.mu.Lock()
	c.draftNames[e.Name] = true
	c.placeDrafts()
	c.mu.Unlock()
	c.appendEvent(model.Event{Time: time.Now(), App: e.Name, Action: "draft-create", Result: "ok", Summary: summary, By: model.ByRequest})
	return e, nil
}

// draftsWriteErr says how to fix a write to the drafts dir that the system
// refused: a read-only mount or a permission error. Under systemd the dir is
// read-only unless the unit lists it in ReadWritePaths=. Other errors pass
// through unchanged.
func draftsWriteErr(dir string, err error) error {
	if errors.Is(err, syscall.EROFS) || errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("drafts dir %s is not writable by seagull (under systemd: ReadWritePaths=%s in the unit, see deploy/systemd/README.md): %w", dir, dir, err)
	}
	return err
}

// CheckDraftsDir reports whether seagull can create draft folders in the
// drafts dir of cfg. A dir that does not exist yet is fine: it is created on
// the first draft.
func CheckDraftsDir(cfg *config.Config) error {
	return draftsDirWritable(cfg.Drafts.DirOrDefault())
}

// draftsDirWritable makes and removes a probe file in dir.
func draftsDirWritable(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	f, err := os.CreateTemp(dir, ".seagull-probe-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// writeFromCopy writes the files of an app's folder copy into the draft's
// folder, with the draft's name as the compose file's name. Files come sorted
// by path, so each folder is made before the files in it.
func writeFromCopy(folder draft.Folder, cp *fromCopy, name string) error {
	made := map[string]bool{}
	for _, f := range cp.files {
		data := f.Data
		if f.Path == cp.compose {
			var err error
			if data, err = cp.composeOf(name); err != nil {
				return err
			}
		}
		parts := strings.Split(f.Path, "/")
		for i := 1; i < len(parts); i++ {
			dir := strings.Join(parts[:i], "/")
			if !made[dir] {
				if err := folder.Mkdir(dir); err != nil {
					return err
				}
				made[dir] = true
			}
		}
		if _, err := folder.Write(f.Path, data, ""); err != nil {
			return err
		}
	}
	return nil
}

// DraftDetail reads a draft: its files with their line counts, its seals and
// the changes since the last seal. Pending is empty when the folder cannot be read for sealing (the seal
// preview says why).
func (c *Controller) DraftDetail(name string) (model.DraftDetail, error) {
	e, err := c.draftEntry(name)
	if err != nil {
		return model.DraftDetail{}, err
	}
	folder, store := c.draftFolder(name), c.draftStore(name)
	infos, err := folder.List()
	if err != nil {
		return model.DraftDetail{}, err
	}
	det := model.DraftDetail{Info: c.draftInfo(e)}
	if e.Published != nil {
		det.Snippet = publishSnippet(e, *e.Published)
	}
	for _, in := range infos {
		det.Files = append(det.Files, model.DraftEntry{Path: in.Path, Dir: in.Dir, Size: in.Size})
	}
	seals, err := store.Seals()
	if err != nil {
		return model.DraftDetail{}, err
	}
	for _, s := range seals {
		det.Seals = append(det.Seals, model.DraftSeal{Hash: s.Hash, Time: s.Time, Message: s.Message})
	}
	if files, err := folder.Snapshot(); err == nil {
		changes, err := store.Pending(files)
		if err != nil {
			return model.DraftDetail{}, err
		}
		det.Pending = toChanges(changes)
		det.Lines = make(map[string]int, len(files))
		for _, f := range files {
			det.Lines[f.Path] = draft.LineCount(f.Content())
		}
	} else {
		det.Lines = folder.Lines(infos)
	}
	return det, nil
}

func toChanges(in []draft.Change) []model.DraftChange {
	out := make([]model.DraftChange, 0, len(in))
	for _, c := range in {
		out = append(out, model.DraftChange{Path: c.Path, Kind: c.Kind})
	}
	return out
}

// DraftRead reads one file of a draft, with its version.
func (c *Controller) DraftRead(name, rel string) (model.DraftFile, error) {
	if _, err := c.draftEntry(name); err != nil {
		return model.DraftFile{}, err
	}
	clean, err := draft.CleanPath(rel)
	if err != nil {
		return model.DraftFile{}, err
	}
	data, ver, err := c.draftFolder(name).Read(clean)
	if err != nil {
		return model.DraftFile{}, err
	}
	return model.DraftFile{Path: clean, Content: string(data), Version: ver}, nil
}

// DraftWrite replaces a file of a draft. version is the one the caller read
// ("" to create); a mismatch is draft.ErrConflict. It returns the new version.
func (c *Controller) DraftWrite(name, rel, content, version string) (string, error) {
	if _, err := c.draftEntry(name); err != nil {
		return "", err
	}
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if err := c.writable(name); err != nil {
		return "", err
	}
	return c.draftFolder(name).Write(rel, []byte(content), version)
}

// DraftRemove deletes a file, or an empty folder, of a draft.
func (c *Controller) DraftRemove(name, rel string) error {
	if _, err := c.draftEntry(name); err != nil {
		return err
	}
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if err := c.writable(name); err != nil {
		return err
	}
	return c.draftFolder(name).Remove(rel)
}

// DraftMkdir creates a folder in a draft.
func (c *Controller) DraftMkdir(name, rel string) error {
	if _, err := c.draftEntry(name); err != nil {
		return err
	}
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if err := c.writable(name); err != nil {
		return err
	}
	return c.draftFolder(name).Mkdir(rel)
}

// maxPreviewBytes caps the diff text a seal preview carries.
const maxPreviewBytes = 256 << 10

// SealPreview is the first step of a seal: the changes since the last seal,
// their text diffs and a token the seal must name. The token pins the folder
// and the branch head the diffs were made against. A folder that cannot be
// sealed (a .env file, a symlink), a compose file that does not check, or a
// blocking clash gives no token and says why in Error; the diffs are still
// shown, and the clashes in Clashes.
func (c *Controller) SealPreview(ctx context.Context, name string) (model.SealPreview, error) {
	e, err := c.draftEntry(name)
	if err != nil {
		return model.SealPreview{}, err
	}
	pv, files, head, err := c.sealChanges(name)
	if err != nil || pv.Error != "" {
		return pv, err
	}
	// The lock is free from here: the clash check reads docker. A folder that
	// changes meanwhile no longer has this token, so the seal refuses it.
	proj, err := c.draftProject(e, files)
	if err != nil {
		pv.Error = err.Error()
		return pv, nil
	}
	if pv.Clashes, err = c.draftClashes(ctx, e, proj); err != nil {
		return model.SealPreview{}, err
	}
	if n := blockingCount(pv.Clashes); n > 0 {
		pv.Error = fmt.Sprintf("%d clash(es) block the seal: see CLASHES", n)
		return pv, nil
	}
	pv.Token = draft.Token(files, head)
	return pv, nil
}

// sealChanges is the part of a seal preview read under the draft write lock:
// the changes since the last seal with their diffs, and the folder and branch
// head they were made from. A folder that cannot be sealed says why in Error.
func (c *Controller) sealChanges(name string) (pv model.SealPreview, files []draft.FileState, head string, err error) {
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if files, err = c.draftFolder(name).Snapshot(); err != nil {
		return model.SealPreview{Error: err.Error()}, nil, "", nil
	}
	store := c.draftStore(name)
	if head, err = store.Head(); err != nil {
		return model.SealPreview{}, nil, "", err
	}
	diffs, err := store.Diffs(files)
	if err != nil {
		return model.SealPreview{}, nil, "", err
	}
	pv.Changes = []model.DraftChange{}
	total := 0
	for _, d := range diffs {
		pv.Changes = append(pv.Changes, model.DraftChange{Path: d.Path, Kind: d.Kind})
		if pv.Truncated || total+len(d.Text) > maxPreviewBytes {
			pv.Truncated = true
			continue
		}
		total += len(d.Text)
		pv.Diffs = append(pv.Diffs, model.DraftDiff{Path: d.Path, Kind: d.Kind, Text: d.Text})
	}
	return pv, files, head, nil
}

// SealDraft commits the folder as it was when the preview gave token. A
// changed folder or branch, a compose file that does not check, or a blocking
// clash refuses. The draft's app is then checked (not synced: applying stays a
// human action, unless the draft has autoSync).
func (c *Controller) SealDraft(ctx context.Context, name, token, message string) (model.DraftSeal, error) {
	if _, err := c.draftEntry(name); err != nil {
		return model.DraftSeal{}, err
	}
	if token == "" {
		return model.DraftSeal{}, draft.Invalid("seal needs the token of a seal preview")
	}
	seal, err := c.seal(ctx, name, token, message)
	if err != nil {
		return model.DraftSeal{}, err
	}
	c.Reconcile(ctx, name, false)
	return model.DraftSeal{Hash: seal.Hash, Time: seal.Time, Message: seal.Message}, nil
}

// seal is the seal itself. The clash check reads docker, so it runs between two
// reads under the draft write lock, not under it. The second read refuses a
// draft that changed meanwhile, and its registry entry is the one written, so an
// autoSync change made meanwhile is kept.
func (c *Controller) seal(ctx context.Context, name, token, message string) (draft.Seal, error) {
	start := c.clock()
	c.draftMu.Lock()
	checked, files, err := c.sealInput(name, token)
	c.draftMu.Unlock()
	if err != nil {
		return draft.Seal{}, err
	}
	proj, err := c.draftProject(checked, files)
	if err != nil {
		return draft.Seal{}, fmt.Errorf("seal refused: %w", err)
	}
	cl, err := c.draftClashes(ctx, checked, proj)
	if err != nil {
		return draft.Seal{}, err
	}
	if msg := blockingClashes(cl, "seal"); msg != "" {
		return draft.Seal{}, fmt.Errorf("seal refused: %w", draft.Invalid("%s", msg))
	}

	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	e, files, err := c.sealInput(name, token)
	if err != nil {
		return draft.Seal{}, err
	}
	// Discarded and made again meanwhile, with the same files: the check was
	// not of this draft.
	if e.Host != checked.Host || e.Path != checked.Path || e.SecretEnv != checked.SecretEnv {
		return draft.Seal{}, errSealChanged()
	}
	store := c.draftStore(name)
	seal, err := store.Seal(files, message)
	if err != nil {
		return draft.Seal{}, err
	}
	e.Seals++
	e.LastSeal = seal.Time
	e.LastMessage = seal.Message
	if err := c.drafts.Put(e); err != nil {
		return draft.Seal{}, err
	}
	c.appendEvent(model.Event{Time: time.Now(), App: e.Name, Action: "seal", Result: "ok",
		Summary: "sealed " + shortHash(seal.Hash) + ": " + message, TookMs: c.took(start), By: model.ByRequest})
	return seal, nil
}

// sealInput reads the draft's registry entry and the files a seal with token
// commits. It refuses a draft an app owns now, and a folder or seal history that
// is not the one token names. Callers hold draftMu.
func (c *Controller) sealInput(name, token string) (draft.Entry, []draft.FileState, error) {
	e, err := c.draftEntry(name)
	if err != nil {
		return draft.Entry{}, nil, err
	}
	if err := c.writable(name); err != nil {
		return draft.Entry{}, nil, err
	}
	files, err := c.draftFolder(name).Snapshot()
	if err != nil {
		return draft.Entry{}, nil, fmt.Errorf("seal refused: %w", err)
	}
	head, err := c.draftStore(name).Head()
	if err != nil {
		return draft.Entry{}, nil, err
	}
	if draft.Token(files, head) != token {
		return draft.Entry{}, nil, errSealChanged()
	}
	return e, files, nil
}

func errSealChanged() error {
	return draft.Invalid("the folder or the seal history changed since the preview: preview the seal again")
}

// RollbackDraft restores the draft's folder to seal hash (files only). The
// human seals again to keep the history linear. confirm must be the draft's
// name: the restore overwrites unsealed edits.
func (c *Controller) RollbackDraft(name, hash, confirm string) error {
	if _, err := c.draftEntry(name); err != nil {
		return err
	}
	if confirm != name {
		return draft.Invalid("type the draft name %q to roll back", name)
	}
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if err := c.writable(name); err != nil {
		return err
	}
	store := c.draftStore(name)
	ok, err := store.HasSealHash(hash)
	if err != nil {
		return err
	}
	if !ok {
		return draft.Invalid("no seal %q in draft %s", hash, name)
	}
	if err := store.Restore(c.draftFolder(name), hash); err != nil {
		return err
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "rollback", Result: "ok",
		Summary: "folder restored to " + shortHash(hash) + "; seal again to keep it", By: model.ByRequest})
	return nil
}

// SetDraftAutoSync turns the draft's autoSync on or off. Its app then syncs
// on every reconcile pass, as a repo app with autoSync does. It takes effect
// from the next pass.
func (c *Controller) SetDraftAutoSync(name string, on bool) error {
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	e, err := c.draftEntry(name)
	if err != nil {
		return err
	}
	if err := c.writable(name); err != nil {
		return err
	}
	e.AutoSync = on
	if err := c.drafts.Put(e); err != nil {
		return err
	}
	c.mu.Lock()
	for i := range c.apps {
		if c.apps[i].Name == name {
			c.apps[i].AutoSync = on
		}
	}
	c.mu.Unlock()
	state := "off"
	if on {
		state = "on"
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "autosync", Result: "ok",
		Summary: "auto-sync " + state, By: model.ByRequest})
	return nil
}

// discardedOwned starts the summary of the discard of a handed-over draft: its app
// goes on, which lastDeployIn reads.
const discardedOwned = "draft discarded: folder and store removed; the app "

// DiscardDraft removes a draft: compose down (volumes kept), then its folder,
// store and registry entry. confirm must be the draft's name. A failed compose
// down keeps the draft. The compose project is the draft's own (its name is
// checked at seal), never a project the compose file names. When another app owns
// that project, it is not taken down.
func (c *Controller) DiscardDraft(ctx context.Context, name, confirm string) error {
	e, err := c.draftEntry(name)
	if err != nil {
		return err
	}
	if confirm != name {
		return draft.Invalid("type the draft name %q to discard it", name)
	}
	if !c.begin(name, "discard", false, true) {
		return fmt.Errorf("reconcile in progress for this draft — retry when it finishes")
	}
	defer c.end(name)
	ctx, cancel := c.withActionBound(ctx)
	defer cancel()

	// An app of the name that took the draft over owns the containers: they are
	// not touched. Once that app has left the config (an orphan), the draft
	// stops them, volumes kept, like an unowned draft.
	c.mu.Lock()
	owned := c.owned[name] && c.cfgApp(name) != nil
	c.mu.Unlock()
	left := "" // the other app that owns the project
	if !owned {
		app, _ := c.appFor(name)
		project := e.Project
		if project == "" {
			project = name
		}
		if left = c.takeProject(app.Host, project, name); left == "" {
			rt, ok := c.runtimeFor(app.Host)
			if !ok {
				return errUnknownHost(app.Name, app.Host)
			}
			if err := rt.Down(ctx, project); err != nil {
				return fmt.Errorf("compose down %s: %w (the draft is kept)", name, c.gaveUp(ctx, err))
			}
		}
	}

	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	if err := os.RemoveAll(c.draftFolder(name).Root); err != nil {
		return err
	}
	if err := c.draftStore(name).Remove(); err != nil {
		return err
	}
	if err := c.drafts.Delete(name); err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.draftNames, name)
	wasPaused := false
	if c.cfgApp(name) == nil {
		c.releaseClaimLocked(name)
		wasPaused = c.forgetAppLocked(name)
		c.dropStatus(name) // of an owner that left meanwhile, too
	} else {
		// A config app of the name (blocked by the draft, or the one that owns its
		// containers) takes the name up again, with the project, and checks at once.
		// The hold was set by a pass under this name: the app applies its set once
		// more rather than inheriting the hold.
		s := c.stateLocked(name)
		s.newSettings()
		if !owned {
			// The pause was the draft's. The app that owns the containers keeps its own.
			// Nothing known of the draft's source is true of the app that comes now.
			wasPaused = s.paused
			s.paused = false
			s.newSource(true)
		}
	}
	c.placeDrafts()
	c.mu.Unlock()
	if wasPaused {
		c.saveForgotten(name)
	}
	if !owned {
		c.dropStatus(name)
	}
	summary := "draft discarded: " + downText(left) + "; folder and store removed"
	switch {
	case owned:
		summary = discardedOwned + name + " keeps its containers"
	case e.Published != nil:
		summary += "; it was published to " + source.RedactURL(e.Published.URL) + ", which keeps its history"
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "discard", Result: "ok", Summary: summary,
		TookMs: c.slotTook(name), By: model.ByRequest})
	return nil
}

// shortHash is the first 12 characters of a commit id, for summaries.
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
