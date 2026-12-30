package sync

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// AppliedService is the config a sync last applied to one service: the
// container it left running and the digests (model.ComposeProject.Specs) of
// the compose keys that container was made from.
type AppliedService struct {
	Container string            `json:"container"`
	Keys      map[string]string `json:"keys"`
	// Stopped is the start time of the run that seagull stopped: ended with
	// code 0 or not, that run did not finish on purpose. A later run has
	// another start time, so the mark ends by itself. A record made only for
	// the mark has no Keys.
	Stopped time.Time `json:"stopped,omitzero"`
}

// AppliedStore persists, per app, the applied config of each service between
// reconcile passes. Load returns (nil, nil) when no record exists yet; an error
// means the record is unreadable and must NOT be silently re-baselined.
type AppliedStore interface {
	LoadApplied(app string) (map[string]AppliedService, error)
	SaveApplied(app string, m map[string]AppliedService) error
}

// FileAppliedState is the file-backed AppliedStore: one JSON file per app in
// a state directory, beside the bind-file state.
type FileAppliedState struct {
	Dir string
}

func (f FileAppliedState) file(app string) string {
	return stateFile(f.Dir, app, ".applied.json")
}

func (f FileAppliedState) LoadApplied(app string) (map[string]AppliedService, error) {
	var m map[string]AppliedService
	if err := loadStateJSON(f.file(app), "applied state", &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (f FileAppliedState) SaveApplied(app string, m map[string]AppliedService) error {
	return saveStateJSON(f.Dir, f.file(app), m)
}

// specChange is the keys of one service that differ from its applied record,
// and the live container they were checked on.
type specChange struct {
	Container string
	Keys      []string
}

// specDrift is what the applied records say about the desired services.
type specDrift struct {
	changes    map[string]specChange // service → keys that changed in git
	unverified []string              // services whose live container has no record, sorted
}

// checkSpecs compares each desired service with its primary live container
// (the first by name, as Diff does) against the applied record. A service
// with no live container is a create, not drift, and is left to Diff.
func checkSpecs(proj *model.ComposeProject, live []model.Container, applied map[string]AppliedService) specDrift {
	var d specDrift
	primary := primaryContainers(live)
	for _, name := range sortedServices(proj) {
		c, ok := primary[name]
		if !ok {
			continue
		}
		rec, ok := applied[name]
		if !ok || rec.Container != c.ID || rec.Keys == nil && !rec.Stopped.IsZero() {
			d.unverified = append(d.unverified, name)
			continue
		}
		if keys := changedSpecKeys(rec.Keys, proj.Specs[name]); len(keys) > 0 {
			if d.changes == nil {
				d.changes = map[string]specChange{}
			}
			d.changes[name] = specChange{Container: c.Name, Keys: keys}
		}
	}
	return d
}

// MarkStopped records that seagull is about to stop what runs now. Many servers
// end with code 0 when they are told to stop, and would read as finished: the
// next sync has to start them. A container that ended before is not marked. It
// is called before the stop, which may be cut short after it stopped some.
func MarkStopped(store AppliedStore, app string, live []model.Container) error {
	records, err := store.LoadApplied(app)
	if err != nil {
		return err
	}
	if records == nil {
		records = map[string]AppliedService{}
	}
	for name, c := range primaryContainers(live) {
		if c.State != "running" && c.State != "paused" && c.State != "restarting" {
			continue
		}
		rec := records[name]
		if rec.Container != c.ID {
			rec = AppliedService{Container: c.ID}
		}
		rec.Stopped = c.StartedAt
		records[name] = rec
	}
	return store.SaveApplied(app, records)
}

// MarkFinished sets Finished on the containers of live that ended on purpose:
// exit code 0, under a restart policy that leaves such a container ended, and
// not stopped by seagull (records, see MarkStopped). Diff and the
// health read it. The live policy counts too: deploy.restart_policy sets one
// that svc does not show.
func MarkFinished(proj *model.ComposeProject, live []model.Container, records map[string]AppliedService) {
	if proj == nil {
		return
	}
	for i := range live {
		c := &live[i]
		svc, ok := proj.Services[c.Service]
		if !ok || c.State != "exited" || c.ExitCode != 0 || !endsOnSuccess(svc.Restart) || !endsOnSuccess(c.RestartPolicy) {
			continue
		}
		rec := records[c.Service]
		c.Finished = rec.Container != c.ID || rec.Stopped.IsZero() || !rec.Stopped.Equal(c.StartedAt)
	}
}

// endsOnSuccess reports whether docker leaves a container of this restart
// policy ended after exit code 0.
func endsOnSuccess(policy string) bool {
	name, _, _ := strings.Cut(NormalizeRestart(policy), ":")
	return name == "" || name == "no" || name == "on-failure"
}

// primaryContainers maps each service to the container Diff compares: the
// first of its live containers by name.
func primaryContainers(live []model.Container) map[string]model.Container {
	out := map[string]model.Container{}
	for _, c := range live {
		if cur, ok := out[c.Service]; !ok || c.Name < cur.Name {
			out[c.Service] = c
		}
	}
	return out
}

// changedSpecKeys lists, sorted, the keys whose digest differs from the record:
// changed, added or removed.
func changedSpecKeys(recorded, want map[string]string) []string {
	var keys []string
	for k, v := range want {
		if old, ok := recorded[k]; !ok || old != v {
			keys = append(keys, k)
		}
	}
	for k := range recorded {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// specField is the FieldChange name ConfigChanges uses for a compose key, when
// it compares that key under another name.
var specField = map[string]string{
	"environment":    "env",
	"container_name": "container name",
	"restart":        "restart policy",
}

// withSpecItems merges the spec drift into the container diff, returning a new
// Diff. A key that ConfigChanges already reports for its service is left to
// that item. The rest join the service's Update, or make one: a service never
// gets two Updates. A stopped service's Start becomes an Update.
func withSpecItems(d *model.Diff, drift specDrift) *model.Diff {
	if len(drift.changes) == 0 {
		return d
	}
	out := &model.Diff{App: d.App, Items: append([]model.DiffItem{}, d.Items...)}
	services := make([]string, 0, len(drift.changes))
	for svc := range drift.changes {
		services = append(services, svc)
	}
	sort.Strings(services)
	for _, svc := range services {
		ch := drift.changes[svc]
		idx := -1
		reported := map[string]bool{}
		for i, it := range out.Items {
			if it.Service == svc && (it.Type == model.DiffUpdate || it.Type == model.DiffStart) {
				idx = i
				for _, fc := range it.Changes {
					reported[fc.Field] = true
				}
			}
		}
		var fields []model.FieldChange
		var reasons []string
		for _, k := range ch.Keys {
			field := k
			if f, ok := specField[k]; ok {
				field = f
			}
			if reported[field] {
				continue
			}
			fields = append(fields, model.FieldChange{Field: k})
			reasons = append(reasons, k+" changed in git")
		}
		if len(fields) == 0 {
			continue
		}
		if idx < 0 {
			out.Items = append(out.Items, model.DiffItem{Service: svc, Container: ch.Container,
				Type: model.DiffUpdate, Reason: strings.Join(reasons, "; "), Changes: fields})
			continue
		}
		it := out.Items[idx]
		it.Type = model.DiffUpdate
		it.Changes = append(append([]model.FieldChange{}, it.Changes...), fields...)
		it.Reason = strings.Join(append(nonEmpty(it.Reason), reasons...), "; ")
		out.Items[idx] = it
	}
	sortDiff(out.Items)
	return out
}

// nonEmpty is s as a one-element slice, or none when s is "".
func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// appliedRecords is the record a successful apply leaves: each desired service
// that has a live container, with the container id live now and the digests of
// the desired project. The mark of a stop (records, see MarkStopped) stays while
// the same run goes on: docker may still be stopping it.
func appliedRecords(proj *model.ComposeProject, live []model.Container, records map[string]AppliedService) map[string]AppliedService {
	out := map[string]AppliedService{}
	for name, c := range primaryContainers(live) {
		if _, ok := proj.Services[name]; !ok {
			continue
		}
		rec := AppliedService{Container: c.ID, Keys: proj.Specs[name]}
		if old := records[name]; old.Container == c.ID && old.Stopped.Equal(c.StartedAt) {
			rec.Stopped = old.Stopped
		}
		out[name] = rec
	}
	return out
}

// keptWithOldDefs lists, sorted, the services whose top-level configs or
// secrets changed but whose container the up kept: compose does not compare
// those definitions, so only a forced recreate applies them.
func keptWithOldDefs(drift specDrift, before, after []model.Container) []string {
	old, cur := primaryContainers(before), primaryContainers(after)
	var out []string
	for svc, ch := range drift.changes {
		if !slices.Contains(ch.Keys, model.SpecConfigDefs) && !slices.Contains(ch.Keys, model.SpecSecretDefs) {
			continue
		}
		if c, ok := cur[svc]; ok && c.ID == old[svc].ID {
			out = append(out, svc)
		}
	}
	sort.Strings(out)
	return out
}

// verify runs compose up once, without a pull, for containers no record covers.
// It returns the containers live afterwards, or live itself when they cannot be
// listed.
func (r *Reconciler) verify(ctx context.Context, up runtime.Verifier, app model.App, proj *model.ComposeProject, path string, live []model.Container, records map[string]AppliedService) ([]model.Container, error) {
	if err := r.checkExternalNetworks(ctx, app, proj); err != nil {
		return live, err
	}
	upErr := up.UpNoPull(ctx, app, proj, path)
	// Listed after a failure too: it may have replaced some containers.
	after, err := r.observe(ctx, effectiveProject(app, proj), proj, records)
	if err != nil {
		after = live
		err = fmt.Errorf("re-observe: %w", err)
	}
	if upErr != nil {
		err = upErr
	}
	return after, err
}

// verifyFailedWarning says that the services stay unverified because of why.
// The pass that failed names the error; the held passes after it do not have it.
func verifyFailedWarning(services []string, why string) string {
	return fmt.Sprintf("%s not verified against git: %s; not tried again until the compose file changes (sync by hand to retry)",
		strings.Join(services, ", "), why)
}

// unverifiedWarning says which services run containers that git has not been
// checked against yet.
func unverifiedWarning(services []string) string {
	return fmt.Sprintf("%s not verified against git: limits, healthcheck and similar settings are checked from the first sync",
		strings.Join(services, ", "))
}
