// Package sync implements the GitOps reconciliation core: diff desired vs
// live state, apply when allowed, and report status + health. It is runtime-
// and source-agnostic, so the same logic serves the mock and real backends.
package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// Source produces the desired state for an app (git in production, static
// content in tests).
type Source interface {
	// Load returns the parsed compose project and the compose file path on
	// disk (empty for sources with no file).
	Load(ctx context.Context, app model.App) (*model.ComposeProject, string, error)
}

// NotAppliedGitDown is the warning of a sync pass that applied nothing because git
// is unreachable: it showed the last checkout, as a check does.
const NotAppliedGitDown = "not applied: git is unreachable; sync again once it is back"

type Reconciler struct {
	Source  Source
	Runtime runtime.Runtime
	// BindState, when set, enables bind-mounted file content detection:
	// relative bind sources are hashed and a changed file becomes an Update
	// diff item that recreates the service on sync (compose alone cannot see
	// file edits).
	BindState BindStateStore
	// Applied, when set, records the config each sync applied to each service,
	// so a later change to any compose key is drift (applied.go). Nil turns
	// that off. A desired project without Specs is checked against nothing.
	Applied AppliedStore
	// StateDir is the seagull state dir. Bind sources under it are reported
	// as AppStatus.Warnings (empty: no check).
	StateDir string
	// Vet, when set, checks the desired project of a sync pass before anything
	// is observed or applied; an error refuses the sync and is the status error.
	Vet func(ctx context.Context, proj *model.ComposeProject) error
	// Hold is the key (Key) that a previous apply left unchanged. While the
	// key is the same, a sync pass does not apply it again, so an apply that
	// never converges is not repeated on every poll.
	Hold string
	// Key is set by Reconcile to the hold key of this pass: the pending set and
	// the desired project. "" when the pass had no desired project.
	Key string
	// NotConverged is set by Reconcile to the Key of a sync pass whose apply
	// left the pending set unchanged, or that failed to verify containers with
	// nothing pending ("" otherwise).
	NotConverged string
	// Wait, when set, is asked in every pass that observed the app: with what is
	// pending, which holds the live state, and with what is desired, the project
	// and the watched files' content. True: the pass applies nothing.
	Wait func(pending, desired string) bool
	// ApplyFailed is set by Reconcile when it began an apply that did not end
	// well. A failure before the apply (load, observe, a missing external
	// network) does not set it.
	ApplyFailed bool
	// Fallback, when set, is asked after Load fails: it may return the
	// desired state from the checkout already on disk plus a warning, so
	// status and health stay visible while git is unreachable. ok=false
	// keeps the load error. A fallback pass never applies: it would deploy a
	// checkout git did not refresh.
	Fallback func(ctx context.Context, app model.App, loadErr error) (proj *model.ComposeProject, path, warning string, ok bool)
}

// Reconcile runs one reconcile pass. When sync is true, pending changes are
// applied before reporting status.
func (r *Reconciler) Reconcile(ctx context.Context, app model.App, sync bool) (*model.AppStatus, error) {
	r.Key, r.NotConverged, r.ApplyFailed = "", "", false
	status := &model.AppStatus{App: app.Name, Host: app.Host, Sync: model.SyncUnknown, Health: model.HealthUnknown}

	proj, path, err := r.Source.Load(ctx, app)
	var fallbackWarnings []string
	if err != nil {
		var (
			warning string
			ok      bool
		)
		if r.Fallback != nil {
			var fp *model.ComposeProject
			var fpath string
			fp, fpath, warning, ok = r.Fallback(ctx, app, err)
			if ok {
				proj, path = fp, fpath
			}
		}
		if !ok {
			status.Sync = model.SyncError
			status.Error = fmt.Sprintf("load desired state: %v", err)
			return status, nil
		}
		fallbackWarnings = append(fallbackWarnings, warning)
		if sync {
			fallbackWarnings = append(fallbackWarnings, NotAppliedGitDown)
		}
		sync = false
	}
	status.Desired = proj
	project := effectiveProject(app, proj)
	composeDir := filepath.Dir(path)
	status.Warnings = append(fallbackWarnings, stateDirBinds(proj, composeDir, checkoutRoot(composeDir, app.Path), r.StateDir)...)
	status.Warnings = append(status.Warnings, uncomparedWarnings(proj)...)

	// A remote daemon cannot see the checkout: refuse before observing or
	// applying, so a bind never mounts an empty or stale file on the host.
	if rt, ok := r.Runtime.(runtime.Remote); ok && rt.Remote() {
		if refused := remoteBindRefusals(proj, composeDir, checkoutRoot(composeDir, app.Path)); len(refused) > 0 {
			status.Sync = model.SyncError
			status.Error = fmt.Sprintf("host %q is a remote docker endpoint and cannot see the files of the checkout (%s); use an absolute path that exists on that host, such as /srv/seagull/%s/...",
				app.Host, strings.Join(refused, "; "), app.Name)
			return status, nil
		}
	}

	if sync && r.Vet != nil {
		if err := r.Vet(ctx, proj); err != nil {
			status.Sync = model.SyncError
			status.Error = err.Error()
			return status, nil
		}
	}

	// Bind-mounted file tracking (optional).
	var curHashes, prevHashes map[string]string
	gitRead := true // the bound folders' tracked files could be read
	if r.BindState != nil {
		owner := bindFileOwner(proj)
		var files []string
		for f := range owner {
			files = append(files, f)
		}
		sort.Strings(files)
		var folders, unwatched map[string]string
		folders, unwatched, gitRead = trackedFolders(ctx, r.Source, app, composeDir, files)
		files = slices.DeleteFunc(files, func(f string) bool { _, ok := folders[f]; return ok })
		var unhashed map[string]string
		curHashes, unhashed = hashBindFiles(ctx, composeDir, files)
		maps.Copy(curHashes, folders)
		for f, why := range unhashed {
			if inCheckout(filepath.Join(composeDir, f), composeDir, app) {
				unwatched[f] = why
			}
		}
		if w := unwatchedWarning(unwatched); w != "" {
			status.Warnings = append(status.Warnings, w)
		}
		prev, err := r.BindState.LoadBindHashes(app.Name)
		if err != nil {
			// Corrupt/unreadable state must not be silently re-baselined:
			// that would swallow a real bind-file edit.
			status.Sync = model.SyncError
			status.Error = fmt.Sprintf("read bind-file state: %v", err)
			return status, nil
		}
		// Saved now, not with the pass: a later pass must see what changed since.
		updated := replaceTreeHashes(prev, folders)
		if updated != nil {
			prev = updated
		}
		prevHashes = prev
		// Tracked files edited in the checkout were just reset by the source
		// (new inode, git content), so their hash matches again while the
		// container still holds the edited copy. Mark them and persist now:
		// the next pass sees a clean checkout and no LocalEdits.
		if marked := markLocalEdits(prevHashes, owner, composeDir, proj.LocalEdits); marked != nil {
			updated = marked
		}
		if updated != nil {
			if err := r.BindState.SaveBindHashes(app.Name, updated); err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("record bind-file state: %v", err)
				return status, nil
			}
			prevHashes = updated
		}
	}

	specsOn := r.Applied != nil && proj != nil && proj.Specs != nil
	var records map[string]AppliedService
	if specsOn {
		records, err = r.Applied.LoadApplied(app.Name)
		if err != nil {
			// As for bind state: an unreadable record is never re-baselined.
			status.Sync = model.SyncError
			status.Error = fmt.Sprintf("read applied-config state: %v", err)
			return status, nil
		}
	}

	live, err := r.observe(ctx, project, proj, records)
	if err != nil {
		status.Sync = model.SyncError
		status.Error = fmt.Sprintf("observe live state: %v", err)
		status.ObserveFailed = true
		return status, nil
	}
	// Live state is known from here on: every return reports its health.
	status.Health = health(proj, live)

	containerDiff := Diff(project, proj, live, composeDir)
	var drift specDrift
	if specsOn {
		drift = checkSpecs(proj, live, records)
		containerDiff = withSpecItems(containerDiff, drift)
	}
	bindItems := bindDriftItems(prevHashes, curHashes, bindFileOwner(proj))
	status.Diff = withBindItems(containerDiff, bindItems)

	// A held set is reported, not applied again: the apply before left it
	// unchanged and nothing has moved since.
	// The key also covers the desired project: a changed value under the same
	// pending items is a new desired state, and it applies.
	before := PendingKey(status.Diff)
	r.Key = holdKey(before, proj)
	held := r.Hold != "" && r.Key == r.Hold
	if held && !status.Diff.Empty() {
		status.Warnings = append(status.Warnings, notAppliedWarning(status.Diff))
	}

	waits := r.Wait != nil && r.Wait(before, holdKey(contentDigest(curHashes), proj))

	apply := sync && !held && !waits && !status.Diff.Empty()

	// Nothing pending, but some containers have no record: compose compares
	// their whole config with the file and keeps those that match. Without a
	// pull, so a moved tag is not deployed. Failing is not drift nor an error
	// of the running app: it is warned about, and held.
	verifyWarning := ""
	if len(drift.unverified) > 0 && status.Diff.Empty() {
		up, ok := r.Runtime.(runtime.Verifier)
		if held {
			verifyWarning = verifyFailedWarning(drift.unverified, "the last try failed (its error is in the app's history)")
		} else if sync && ok {
			// A record that cannot be written would leave them unverified after
			// every up, so that is checked first.
			if err := r.Applied.SaveApplied(app.Name, records); err != nil {
				status.Error = fmt.Sprintf("record applied config: %v", err)
			} else if live, err = r.verify(ctx, up, app, proj, path, live, records); err != nil {
				r.NotConverged = r.Key
				verifyWarning = verifyFailedWarning(drift.unverified, err.Error())
				drift = checkSpecs(proj, live, records)
				status.Diff = withSpecItems(Diff(project, proj, live, composeDir), drift)
			} else {
				status.Diff = Diff(project, proj, live, composeDir)
				if err := r.Applied.SaveApplied(app.Name, appliedRecords(proj, live, records)); err != nil {
					r.NotConverged = r.Key
					status.Error = fmt.Sprintf("record applied config: %v", err)
				} else {
					drift.unverified = nil
				}
			}
		}
	}

	// What the live containers give to warn about. A failed apply says it too, so
	// that its warnings are those of the checks that follow it.
	liveWarnings := func() []string {
		out := otherToolWarnings(live, composeDir)
		if verifyWarning != "" {
			return append(out, verifyWarning)
		}
		if len(drift.unverified) > 0 {
			out = append(out, unverifiedWarning(drift.unverified))
		}
		return out
	}

	if apply {
		// Preflight: external networks are created outside compose; applying
		// without them fails confusingly, so fail closed with a clear error.
		if err := r.checkExternalNetworks(ctx, app, proj); err != nil {
			status.Sync = model.SyncError
			status.Error = err.Error()
			return status, nil
		}

		r.ApplyFailed = true // until it ends without an error
		applied := false
		pending := appliedChanges(status.Diff)
		recreate := bindServices(bindItems)
		if !containerDiff.Empty() || len(drift.unverified) > 0 {
			up := r.Runtime.Up
			if v, ok := r.Runtime.(runtime.Verifier); ok && containerDiff.Empty() {
				// Only bind files changed: this up just verifies the unrecorded
				// services, so it does not pull (a moved tag is not deployed).
				up = v.UpNoPull
			}
			err := r.unpause(ctx, app, proj, path, pausedServices(containerDiff, live))
			if err == nil {
				err = up(ctx, app, proj, path)
			}
			if err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("apply: %v", err)
				status.Live = live
				status.Warnings = append(status.Warnings, liveWarnings()...)
				return status, nil
			}
			applied = true
			old := live
			if live, err = r.observe(ctx, project, proj, records); err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("re-observe after apply: %v", err)
				status.ObserveFailed = true
				return status, nil
			}
			// A container the up made has the new files already.
			recreate = slices.DeleteFunc(recreate, func(svc string) bool { return replaced(svc, old, live) })
			recreate = append(recreate, keptWithOldDefs(drift, old, live)...)
			containerDiff = Diff(project, proj, live, composeDir)
			status.Diff = withBindItems(containerDiff, bindItems)
		}

		// Bind-mounted file changes and top-level configs/secrets: compose
		// cannot see them; force-recreate the affected services.
		if len(recreate) > 0 {
			rec, ok := r.Runtime.(runtime.Recreator)
			if !ok {
				status.Sync = model.SyncError
				status.Error = "watched files, configs or secrets changed but runtime cannot force-recreate services"
				status.Live = live
				return status, nil
			}
			sort.Strings(recreate)
			services := slices.Compact(recreate)
			if err := rec.Recreate(ctx, app, proj, path, services); err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("recreate %s: %v", strings.Join(services, ","), err)
				status.Live = live
				status.Warnings = append(status.Warnings, liveWarnings()...)
				return status, nil
			}
			applied = true
			if live, err = r.observe(ctx, project, proj, records); err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("re-observe after recreate: %v", err)
				status.ObserveFailed = true
				return status, nil
			}
			containerDiff = Diff(project, proj, live, composeDir)
			status.Diff = withBindItems(containerDiff, bindItems)
		}

		if applied && r.BindState != nil {
			// Record only known hashes: bindUnknown entries stay unrecorded
			// so the next pass re-baselines them instead of masking drift.
			known := map[string]string{}
			for f, h := range curHashes {
				if h != bindUnknown {
					known[f] = h
				} else if old, ok := prevHashes[f]; ok && !gitRead {
					// A git call that failed says nothing about the folder: a
					// change it hid is still drift for the next pass.
					known[f] = old
				}
			}
			if err := r.BindState.SaveBindHashes(app.Name, known); err != nil {
				status.Error = fmt.Sprintf("record bind-file state: %v", err)
				status.Sync = model.SyncError
			} else {
				// State now matches the running containers: drop the bind
				// items so the final status is Synced.
				prevHashes = known
				bindItems = nil
				status.Diff = containerDiff
			}
		}
		// The applied records now match the containers the apply left running.
		// Its spec items are gone (containerDiff was re-derived), and so is the
		// unverified set. A failed save keeps the error and is retried next pass.
		if applied && specsOn {
			if err := r.Applied.SaveApplied(app.Name, appliedRecords(proj, live, records)); err != nil {
				status.Sync = model.SyncError
				status.Error = fmt.Sprintf("record applied config: %v", err)
			} else {
				drift.unverified = nil
			}
		}
		if applied {
			status.Applied = pending
		}
		r.ApplyFailed = status.Error != ""
		// The same set still pending after an apply: it does not converge, so
		// the caller holds it instead of applying it on every poll.
		// An errored pass is not one that did not converge: a failed save is
		// retried by the next pass, not held.
		if after := PendingKey(status.Diff); applied && status.Error == "" && after != "" && after == before {
			r.NotConverged = r.Key
			status.Warnings = append(status.Warnings, notAppliedWarning(status.Diff))
		}
	} else if r.BindState != nil {
		// Nothing was applied (check pass, or a sync pass with an empty
		// diff): baseline files seen for the first time so later edits count
		// as drift; existing records stay untouched. Unknown hashes (transient
		// read failures) are not baselined — the next pass retries.
		merged := map[string]string{}
		for f, h := range prevHashes {
			merged[f] = h
		}
		for f, h := range curHashes {
			if _, ok := merged[f]; !ok && h != bindUnknown {
				merged[f] = h
			}
		}
		// Most checks find nothing new: they write nothing.
		if !maps.Equal(merged, prevHashes) {
			if err := r.BindState.SaveBindHashes(app.Name, merged); err != nil {
				status.Error = fmt.Sprintf("record bind-file state: %v", err)
			}
		}
	}

	// Observed last, so a sync that re-created the containers from seagull's
	// checkout clears the warning in the same pass.
	status.Live = live
	status.Warnings = append(status.Warnings, liveWarnings()...)
	status.LastSync = time.Now()
	status.Health = health(proj, live)
	if status.Error != "" {
		// Non-fatal bookkeeping failures (e.g. bind-state persistence) must
		// not report a green Synced.
		status.Sync = model.SyncError
	} else if !status.Diff.Empty() {
		status.Sync = model.SyncOutOfSync
	} else {
		status.Sync = model.SyncSynced
	}
	return status, nil
}

// observe lists the project's containers, the finished ones marked.
func (r *Reconciler) observe(ctx context.Context, project string, proj *model.ComposeProject, records map[string]AppliedService) ([]model.Container, error) {
	live, err := r.Runtime.ListContainers(ctx, project)
	if err != nil {
		return nil, err
	}
	MarkFinished(proj, live, records)
	return live, nil
}

// pausedServices lists, sorted, the services in d to start or update whose
// container is paused. Compose refuses to start a paused one, and an update may
// keep the container: compose does not compare every field.
func pausedServices(d *model.Diff, live []model.Container) []string {
	paused := map[string]bool{}
	for _, c := range live {
		if c.State == "paused" {
			paused[c.Name] = true
		}
	}
	var out []string
	for _, it := range d.Items {
		if paused[it.Container] && it.Type != model.DiffRemove {
			out = append(out, it.Service)
		}
	}
	sort.Strings(out)
	return out
}

// unpause resumes the services before an apply. A runtime without lifecycle
// actions is left to its up.
func (r *Reconciler) unpause(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	lc, ok := r.Runtime.(runtime.Lifecycle)
	if !ok || len(services) == 0 {
		return nil
	}
	if err := lc.Unpause(ctx, app, proj, path, services); err != nil {
		return fmt.Errorf("unpause %s: %w", strings.Join(services, ","), err)
	}
	return nil
}

// checkExternalNetworks fails when a network the project expects to find on the
// host is missing. A runtime that cannot tell passes.
func (r *Reconciler) checkExternalNetworks(ctx context.Context, app model.App, proj *model.ComposeProject) error {
	nc, ok := r.Runtime.(runtime.NetworkChecker)
	if !ok {
		return nil
	}
	for _, net := range proj.ExternalNetworksUsed() {
		exists, err := nc.HasNetwork(ctx, net)
		if err != nil {
			return fmt.Errorf("check external network %q: %w", net, err)
		}
		if !exists {
			return fmt.Errorf("external network %q does not exist on host %q; create it before applying", net, app.Host)
		}
	}
	return nil
}

// PendingKey is the pending set of a diff as one string: its items, sorted.
// Two passes with the same key see the same pending changes. "" when none.
func PendingKey(d *model.Diff) string {
	var items []string
	if d != nil {
		for _, it := range d.Items {
			items = append(items, fmt.Sprintf("%s|%s|%s|%+v", it.Service, it.Type, it.Reason, it.Changes))
		}
	}
	sort.Strings(items)
	return strings.Join(items, "\n")
}

// holdKey is what a hold compares: the pending set and a digest of the desired
// project it was computed from. Only the digest is kept, never the values
// (env, labels and secrets are in the project). json sorts map keys, so the
// digest is stable.
func holdKey(pending string, proj *model.ComposeProject) string {
	// Plain data: json.Marshal cannot fail on it. Specs is not serialized with
	// the project, so its digests are added on their own.
	b, _ := json.Marshal(proj)
	if proj != nil {
		specs, _ := json.Marshal(proj.Specs)
		b = append(b, specs...)
	}
	sum := sha256.Sum256(b)
	return pending + "\x00" + hex.EncodeToString(sum[:])
}

// contentDigest is one digest of the watched files' hashes. The pending set
// names a changed file, not what is in it.
func contentDigest(hashes map[string]string) string {
	b, _ := json.Marshal(hashes) // sorts the keys; strings cannot fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// maxNotAppliedItems caps the pending items the warning names.
const maxNotAppliedItems = 3

// notAppliedWarning says that the pending set is left as it is: it is what a
// sync did not converge to, or what a held pass reports. Both name the same
// text, so the status does not change between the two.
func notAppliedWarning(d *model.Diff) string {
	var names []string
	for i, it := range d.Items {
		if i == maxNotAppliedItems {
			names = append(names, fmt.Sprintf("%d more", len(d.Items)-i))
			break
		}
		names = append(names, it.Service+" · "+it.Reason)
	}
	return "compose did not apply: " + strings.Join(names, ", ") + "; not applied again until they change (sync by hand to retry)"
}

// lifecycleFields names what a pending item without field changes does to
// its service: a create, a remove or a start. Those rows carry no values.
var lifecycleFields = map[model.DiffType]string{
	model.DiffCreate: "created",
	model.DiffRemove: "removed",
	model.DiffStart:  "started",
}

// appliedChanges is what a sync pass applies, in the diff's order: one entry
// per field change of an update, and one per create, remove or start.
func appliedChanges(d *model.Diff) []model.EventChange {
	if d == nil {
		return nil
	}
	var out []model.EventChange
	for _, it := range d.Items {
		if len(it.Changes) == 0 {
			if f := lifecycleFields[it.Type]; f != "" {
				out = append(out, model.EventChange{Service: it.Service, FieldChange: model.FieldChange{Field: f}})
			}
			continue
		}
		for _, ch := range it.Changes {
			out = append(out, model.EventChange{Service: it.Service, FieldChange: ch})
		}
	}
	return out
}

// withBindItems returns a new Diff with the bind items appended, leaving d
// untouched (status.Diff and the container diff must not alias).
func withBindItems(d *model.Diff, items []model.DiffItem) *model.Diff {
	if len(items) == 0 {
		return d
	}
	merged := &model.Diff{App: d.App, Items: append(append([]model.DiffItem{}, d.Items...), items...)}
	sortDiff(merged.Items)
	return merged
}

// replaced reports whether svc runs now and none of its containers is an old one.
func replaced(svc string, before, after []model.Container) bool {
	old := map[string]bool{}
	for _, c := range before {
		old[c.ID] = true
	}
	found := false
	for _, c := range after {
		if c.Service != svc {
			continue
		}
		if old[c.ID] {
			return false
		}
		found = true
	}
	return found
}

// bindServices extracts the unique service names from bind diff items.
func bindServices(items []model.DiffItem) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		if !seen[it.Service] {
			seen[it.Service] = true
			out = append(out, it.Service)
		}
	}
	sort.Strings(out)
	return out
}

// EffectiveProject resolves the compose project name (exported wrapper for
// callers outside the sync package).
func EffectiveProject(app model.App, proj *model.ComposeProject) string {
	return effectiveProject(app, proj)
}

// HealthOf exposes the health computation for post-lifecycle status refresh.
// As for Diff, live has its finished containers marked (MarkFinished).
func HealthOf(proj *model.ComposeProject, live []model.Container) model.Health {
	return health(proj, live)
}

// effectiveProject resolves the compose project name: the file's top-level
// `name:` wins, otherwise the app name. Observe, apply and destroy must all
// use the same value or the controller deploys one project and watches
// another.
func effectiveProject(app model.App, proj *model.ComposeProject) string {
	return model.ProjectOf(app, proj)
}

// Diff compares desired services against live containers. project is the
// effective compose project name and composeDir the directory of the compose
// file (both feed volume/network normalization). A container marked Finished
// (MarkFinished) is not started again, but its config is compared. A nil proj
// yields an empty diff.
func Diff(project string, proj *model.ComposeProject, live []model.Container, composeDir string) *model.Diff {
	if proj == nil {
		return &model.Diff{App: project}
	}
	d := &model.Diff{App: project}
	byService := map[string][]model.Container{}
	for _, c := range live {
		byService[c.Service] = append(byService[c.Service], c)
	}
	for k := range byService {
		sort.Slice(byService[k], func(i, j int) bool { return byService[k][i].Name < byService[k][j].Name })
	}

	for _, name := range sortedServices(proj) {
		svc := NormalizeService(project, composeDir, proj, proj.Services[name])
		containers := byService[name]
		if len(containers) == 0 {
			d.Items = append(d.Items, model.DiffItem{Service: name, Type: model.DiffCreate,
				Reason: "no containers yet", Image: imageRef(svc.Image)})
			continue
		}
		c := containers[0]
		cmp := svc
		if c.State != "running" {
			// Port bindings vanish while a container is stopped; comparing
			// them would misreport a stopped container as config drift.
			cmp.Ports = nil
		}
		if changes := ConfigChanges(&cmp, &c); len(changes) > 0 {
			d.Items = append(d.Items, model.DiffItem{Service: name, Container: c.Name,
				Type: model.DiffUpdate, Reason: reasonFrom(changes, deployedElsewhere(&c, composeDir)), Changes: changes})
		} else if c.State != "running" && !c.Finished {
			d.Items = append(d.Items, model.DiffItem{Service: name, Container: c.Name,
				Type: model.DiffStart, Reason: fmt.Sprintf("container is %s, want running", c.State)})
		}
		// Extra replicas are reported regardless of the primary's state:
		// compose keeps one container per service without --scale.
		for _, extra := range containers[1:] {
			d.Items = append(d.Items, model.DiffItem{Service: name, Container: extra.Name,
				Type: model.DiffRemove, Reason: "extra replica"})
		}
	}

	// Orphans: live containers whose service is not in the compose file. One of
	// a service whose profiles are inactive (it has only Specs) is none: compose
	// leaves it alone.
	for _, c := range live {
		_, wanted := proj.Services[c.Service]
		if _, inFile := proj.Specs[c.Service]; !wanted && !inFile {
			d.Items = append(d.Items, model.DiffItem{Service: c.Service, Container: c.Name,
				Type: model.DiffRemove, Reason: "container is not in the compose file"})
		}
	}
	sortDiff(d.Items)
	return d
}

// ConfigDiff returns "" when the live container matches the desired service
// config, or a human-readable reason string when it differs. It is the
// summary of ConfigChanges. Exported so the mock runtime and the diff engine
// share one definition.
func ConfigDiff(svc *model.Service, c *model.Container) string {
	return reasonOf(ConfigChanges(svc, c))
}

// ConfigChanges returns the fields where the live container differs from the
// desired service config, in a fixed order; nil when they match. Only fields
// the compose file specifies are compared: whatever the image itself injects
// (default CMD/ENTRYPOINT, PATH, extra labels, ...) is the container's
// correct state, not drift. Volumes and networks must already be normalized
// (NormalizeService) on both sides. Env and label values are never returned,
// only their changed keys.
func ConfigChanges(svc *model.Service, c *model.Container) []model.FieldChange {
	var out []model.FieldChange
	if svc.Image != c.Image {
		out = append(out, model.FieldChange{Field: "image", Old: c.Image, New: svc.Image})
	}
	if len(svc.Command) > 0 && !equalStr(svc.Command, c.Command) {
		out = append(out, argvChange("command", c.Command, svc.Command))
	}
	if len(svc.Entrypoint) > 0 && !equalStr(svc.Entrypoint, c.Entrypoint) {
		out = append(out, argvChange("entrypoint", c.Entrypoint, svc.Entrypoint))
	}
	if keys, added := changedKeys(svc.Env, c.Env); len(keys) > 0 {
		out = append(out, model.FieldChange{Field: "env", Keys: keys, Added: added})
	}
	if keys, added := changedKeys(svc.Labels, c.Labels); len(keys) > 0 {
		out = append(out, model.FieldChange{Field: "labels", Keys: keys, Added: added})
	}
	if live := NormalizeLivePorts(c.Ports); len(svc.Ports) > 0 && !equalPorts(svc.Ports, live) {
		out = append(out, model.FieldChange{Field: "ports",
			Old: formatPorts(live), New: formatPorts(svc.Ports)})
	}
	if svc.ContainerName != "" && svc.ContainerName != c.Name {
		out = append(out, model.FieldChange{Field: "container name", Old: c.Name, New: svc.ContainerName})
	}
	if svc.Restart != "" && svc.Restart != c.RestartPolicy {
		out = append(out, model.FieldChange{Field: "restart policy", Old: c.RestartPolicy, New: svc.Restart})
	}
	if live := withoutFileMounts(c.Volumes, svc); len(svc.Volumes) > 0 && !equalStr(svc.Volumes, live) {
		out = append(out, model.FieldChange{Field: "volumes",
			Old: strings.Join(live, ", "), New: strings.Join(svc.Volumes, ", ")})
	}
	if len(svc.Networks) > 0 && !equalStr(svc.Networks, c.Networks) {
		out = append(out, model.FieldChange{Field: "networks",
			Old: strings.Join(c.Networks, ", "), New: strings.Join(svc.Networks, ", ")})
	}
	return out
}

// withoutFileMounts drops from a container's mounts those of the service's
// configs and secrets (FileMounts), which its volumes do not list. A change to
// one is drift through the service's digest and the watched files.
func withoutFileMounts(live []string, svc *model.Service) []string {
	if len(svc.FileMounts) == 0 {
		return live
	}
	target := func(mount string) string {
		mount = strings.TrimSuffix(mount, ":ro")
		return mount[strings.LastIndex(mount, ":")+1:]
	}
	out := make([]string, 0, len(live))
	for _, v := range live {
		isFile := slices.ContainsFunc(svc.FileMounts, func(m string) bool { return target(m) == target(v) })
		if !isFile || slices.Contains(svc.Volumes, v) {
			out = append(out, v)
		}
	}
	return out
}

// reasonOf joins the changes into the one-line reason ("" for none).
func reasonOf(changes []model.FieldChange) string {
	return reasonFrom(changes, "")
}

// reasonFrom is reasonOf for a container deployed from another dir (from,
// "" when deployed from the compose dir): its volumes change is the bind
// move to the checkout, not an edit, so say so.
func reasonFrom(changes []model.FieldChange, from string) string {
	reasons := make([]string, 0, len(changes))
	for _, ch := range changes {
		switch {
		case ch.Field == "image":
			reasons = append(reasons, fmt.Sprintf("image %s != %s", ch.Old, ch.New))
		case ch.Field == "volumes" && from != "":
			reasons = append(reasons, fmt.Sprintf("bind sources move to seagull's checkout (deployed from %s)", from))
		default:
			reasons = append(reasons, ch.Field+" changed")
		}
	}
	return strings.Join(reasons, "; ")
}

// workingDirLabel is the label compose puts on every container: the dir the
// stack was deployed from.
const workingDirLabel = "com.docker.compose.project.working_dir"

// deployedElsewhere is the working dir label of c when it is set and is not
// composeDir, "" otherwise. Such a container was created by another tool
// from another checkout (an old script's dir).
func deployedElsewhere(c *model.Container, composeDir string) string {
	wd := c.Labels[workingDirLabel]
	if wd == "" || samePath(wd, composeDir) {
		return ""
	}
	return wd
}

// samePath compares two dirs as written and with symlinks resolved.
func samePath(a, b string) bool {
	x, errA := locate(a)
	y, errB := locate(b)
	return errA == nil && errB == nil && (x.lex == y.lex || x.res == y.res)
}

// otherToolWarnings is one advisory per distinct foreign working dir among
// the live containers. It never changes the diff or the sync status: the
// other tool may still sync the stack.
func otherToolWarnings(live []model.Container, composeDir string) []string {
	seen := map[string]bool{}
	var dirs []string
	for i := range live {
		if wd := deployedElsewhere(&live[i], composeDir); wd != "" && !seen[wd] {
			seen[wd] = true
			dirs = append(dirs, wd)
		}
	}
	sort.Strings(dirs)
	out := make([]string, 0, len(dirs))
	for _, wd := range dirs {
		out = append(out, fmt.Sprintf("deployed from %s, outside seagull's checkout: another tool may still sync this stack; retire it before syncing here", wd))
	}
	return out
}

// changedKeys lists, sorted, the keys of want that got lacks or holds with
// another value; added are the ones that it lacks. Keys only in got are
// injected by the image, not drift.
func changedKeys(want, got map[string]string) (keys, added []string) {
	for k, v := range want {
		gv, ok := got[k]
		if !ok {
			added = append(added, k)
		}
		if !ok || gv != v {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	sort.Strings(added)
	return keys, added
}

// imageRef is an image reference without the user:password@ that one may
// carry before its registry. The @ of a digest has no / after it.
func imageRef(image string) string {
	if slash := strings.LastIndex(image, "/"); slash >= 0 {
		if at := strings.LastIndex(image[:slash], "@"); at >= 0 {
			return maskedValue + image[at:]
		}
	}
	return image
}

// argvChange is the command or entrypoint change. Drift is decided on the raw
// argv, so when only a secret differs the masked displays are equal; the
// desired side is then marked, or the change would show nothing.
func argvChange(field string, live, desired []string) model.FieldChange {
	old, want := displayArgv(live), displayArgv(desired)
	if old == want {
		want += " (secret changed)"
	}
	return model.FieldChange{Field: field, Old: old, New: want}
}

// formatPorts renders port mappings the way compose writes them, sorted:
// 127.0.0.1:8080->80/tcp, 443/tcp for container-only ports.
func formatPorts(ports []model.Port) string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		ctl := fmt.Sprintf("%d/%s", p.Ctl, p.Proto)
		host := p.HostIP
		if p.Host != 0 {
			if host != "" {
				host += ":"
			}
			host += fmt.Sprint(p.Host)
			if p.HostHi > 0 {
				host += fmt.Sprintf("-%d", p.HostHi)
			}
		}
		if host == "" {
			out = append(out, ctl)
		} else {
			out = append(out, host+"->"+ctl)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func health(proj *model.ComposeProject, live []model.Container) model.Health {
	if len(live) == 0 {
		return model.HealthMissing
	}
	running := map[string]int{}
	for _, c := range live {
		// A finished job did what it is there for, whatever its last healthcheck said.
		if c.Finished || c.State == "running" && c.Health != "unhealthy" {
			// "starting" counts as running: it is transitional, and flagging
			// it would flap the health of freshly (re)created containers.
			running[c.Service]++
		}
	}
	for name := range proj.Services {
		if running[name] == 0 {
			return model.HealthDegraded
		}
	}
	return model.HealthHealthy
}

func sortedServices(proj *model.ComposeProject) []string {
	names := make([]string, 0, len(proj.Services))
	for n := range proj.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func sortDiff(items []model.DiffItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Service != items[j].Service {
			return items[i].Service < items[j].Service
		}
		if items[i].Type != items[j].Type {
			return items[i].Type < items[j].Type
		}
		return items[i].Container < items[j].Container
	})
}

func equalStr(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// equalPorts compares desired ports a with normalized live ports b
// (NormalizeLivePorts): equal when every desired port can have a live binding
// of its own and none is left over. A live binding on all interfaces can also
// stand for two desired ports, an explicit 0.0.0.0 and an explicit :: one.
//
// Only ports of one container port compete for a binding, so each container
// port is paired on its own: that keeps the search for splits tiny.
func equalPorts(a, b []model.Port) bool {
	type key struct {
		ctl   int
		proto string
	}
	want, live := map[key][]model.Port{}, map[key][]livePort{}
	for _, p := range a {
		want[key{p.Ctl, p.Proto}] = append(want[key{p.Ctl, p.Proto}], p)
	}
	for _, p := range b {
		k := key{p.Ctl, p.Proto}
		if want[k] == nil {
			return false
		}
		live[k] = append(live[k], livePort{Port: p})
	}
	for k, w := range want {
		if !pairPorts(w, live[k], 0) {
			return false
		}
	}
	return true
}

// maxSplitPorts bounds the search for splits, which is exponential in the
// bindings of one container port. Past it they are compared unsplit.
const maxSplitPorts = 12

// livePort is a live binding, or with half set one address family of a
// binding on all interfaces.
type livePort struct {
	model.Port
	half bool
}

// pairPorts is equalPorts with the live bindings before from left whole. Each
// desired port over len(live) needs one live binding split into its families.
func pairPorts(want []model.Port, live []livePort, from int) bool {
	if len(want) <= len(live) || len(want) > 2*maxSplitPorts {
		return canPairPorts(want, live)
	}
	for j := from; j < len(live); j++ {
		if live[j].HostIP != "" {
			continue
		}
		v4, v6 := live[j], live[j]
		v4.HostIP, v4.half = "0.0.0.0", true
		v6.HostIP, v6.half = "::", true
		wanted := func(l livePort) bool {
			return slices.ContainsFunc(want, func(w model.Port) bool { return acceptsPort(w, l) })
		}
		if !wanted(v4) || !wanted(v6) {
			continue
		}
		split := append(slices.Clone(live), v6)
		split[j] = v4
		if pairPorts(want, split, j+1) {
			return true
		}
	}
	return false
}

// acceptsPort reports whether live can be the binding of want. A desired Host of
// 0 (compose's "- 80" form) accepts any live host port. A desired HostIP must
// match the live IP exactly when set (a container republished on all
// interfaces is drift); an empty one accepts any all-interfaces binding
// (0.0.0.0, :: or both), but not half of one.
func acceptsPort(want model.Port, live livePort) bool {
	if want.Ctl != live.Ctl || want.Proto != live.Proto {
		return false
	}
	if want.HostHi > 0 {
		if live.Host < want.Host || live.Host > want.HostHi {
			return false
		}
	} else if want.Host != 0 && live.Host != 0 && want.Host != live.Host {
		return false
	}
	if want.HostIP == "" {
		return isWildcardIP(live.HostIP) && !live.half
	}
	return plainIP(want.HostIP) == live.HostIP
}

// canPairPorts reports whether want and live pair up one to one. Several
// desired ports can accept the same binding (ranges, ephemeral ports), so a
// port that finds its bindings taken makes their holders move to another one
// (augmenting paths); taking the first fit would report false drift.
func canPairPorts(want []model.Port, live []livePort) bool {
	if len(want) != len(live) {
		return false
	}
	holder := make([]int, len(live)) // index into want, -1 while free
	for j := range holder {
		holder[j] = -1
	}
	var place func(i int, tried []bool) bool
	place = func(i int, tried []bool) bool {
		for j, l := range live {
			if tried[j] || !acceptsPort(want[i], l) {
				continue
			}
			tried[j] = true
			if holder[j] < 0 || place(holder[j], tried) {
				holder[j] = i
				return true
			}
		}
		return false
	}
	for i := range want {
		if !place(i, make([]bool, len(live))) {
			return false
		}
	}
	return true
}
