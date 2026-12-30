// Package fake is a deterministic in-memory client.Backend for TUI tests
// and golden screens: fixed data, a fixed clock effect (events keep the
// times they are given), and call recording.
package fake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	stdsync "sync"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	dr "github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/runtime"
)

// Backend is the fake. Set Err to make every command fail; adjust Apps and
// Events between renders to simulate drift.
type Backend struct {
	mu    stdsync.Mutex
	Hosts []model.HostPill
	Apps  []model.AppStatus
	// Daemons is the multi-daemon view's daemon list, as a multi client
	// reports it (nil for a single daemon).
	Daemons           []client.DaemonStatus
	EventLog          []model.Event // newest first
	OrphanItems       []model.Orphan
	OrphansIncomplete bool
	Unreconciled      int
	// Notify is the notify channels the snapshot names (see client.Snapshot).
	Notify []string
	// ConfigApps is the count the snapshot reports (see client.Snapshot); nil
	// stands for an older server.
	ConfigApps *int
	// GitInterval is the snapshot's global git interval; "" stands for an older
	// server.
	GitInterval string
	// At and Version are the snapshot's: a zero At is the time of the read, and ""
	// stands for an older server.
	At      time.Time
	Version string
	Paused  map[string]bool
	Err     error
	// SnapshotCalls counts Snapshot reads, so a test can see a path that
	// should not need the whole snapshot.
	SnapshotCalls int

	Syncs, Refreshes int
	LifecycleCalls   []string // "app:action" in call order
	UpdateChecks     int      // CheckUpdates calls
	// LogLines is each container's log, by container name (oldest first).
	// LogReads records each read as "app/container", in call order.
	LogLines map[string][]model.LogLine
	LogReads []string
	// ComposeViews is each app's compose file view, by app name.
	ComposeViews map[string]model.ComposeView
	ComposeReads int
	// Images is each container's image metadata, by container name; nil
	// answers model.ErrImageUnsupported. ImageErr fails every read.
	Images     map[string]model.ImageInfo
	ImageErr   error
	ImageReads int
	// Inventories is each host's inventory, by host name; a host not in it is
	// model.ErrNoHost. InventoryErr fails every inventory read.
	Inventories  map[string]model.HostInventory
	InventoryErr error
	// HostLogs is each container's log by container ID or name, of any project
	// (the Docker view); a container not in it is model.ErrNoContainer.
	// HostStats is its stats sample; one without a sample is model.ErrNotRunning.
	// HostContainerErr fails every read. HostContainerCalls records each read
	// as "logs:<id>" or "stats:<id>", in call order.
	HostLogs           map[string][]model.LogLine
	HostStats          map[string]model.ContainerStats
	HostContainerErr   error
	HostContainerCalls []string

	// Drafts are listed as given; DraftDetails and DraftFiles answer by name
	// (a missing detail is an empty one). Preview is the seal preview of
	// every draft. Each draft call is recorded in DraftCalls.
	Drafts       []model.DraftInfo
	Previews     []model.PreviewInfo
	DraftDetails map[string]model.DraftDetail
	DraftFiles   map[string]model.DraftFile
	Preview      model.SealPreview
	// CreateClashes is what CreateDraft answers as the draft's clashes.
	CreateClashes []model.DraftClash
	// CreateClashNote is what CreateDraft answers when its clash check did not run.
	CreateClashNote string
	DraftCalls      []string
	// PreviewCalls records each preview command (create, expiry, discard).
	PreviewCalls []string
	// AppCheck is what CheckApp and AddApp answer (nil: OK, nothing else).
	// AddApp of an OK check appends the app to Apps; RemoveApp drops it. Each
	// call is recorded in AppCalls ("check NAME", "add NAME", "rm NAME",
	// "set NAME" with its settings).
	AppCheck *model.AppCheck
	AppCalls []string
	// Creds are the listed credentials. CredCheck is what CheckCredential
	// and SaveCredential answer (nil: OK). A save of an OK check adds or
	// replaces the host's entry; a remove drops it. Each call is recorded
	// in CredCalls ("check HOST", "save HOST", "rm HOST").
	Creds     []model.Credential
	CredCheck *model.CredCheck
	CredCalls []string

	watchers []chan struct{} // Watch subscribers, woken by signal
}

func New(hosts []model.HostPill, apps []model.AppStatus) *Backend {
	return &Backend{Hosts: hosts, Apps: apps, Paused: map[string]bool{}}
}

func (b *Backend) Snapshot(_ context.Context) (client.Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.SnapshotCalls++
	apps := make([]model.AppStatus, len(b.Apps))
	for i := range b.Apps {
		apps[i] = b.Apps[i]
		// Deep-copy the mutable nested state so held snapshots never see
		// retroactive lifecycle mutations.
		apps[i].Live = append([]model.Container(nil), b.Apps[i].Live...)
		if d := b.Apps[i].Diff; d != nil {
			cp := *d
			cp.Items = append([]model.DiffItem(nil), d.Items...)
			apps[i].Diff = &cp
		}
		// A lifecycle stop/pause pauses reconciliation for the app, mirroring
		// the real controller's drift policy.
		if b.Paused[b.Apps[i].App] {
			apps[i].Paused = true
		}
	}
	hosts := append([]model.HostPill(nil), b.Hosts...)
	at := b.At
	if at.IsZero() {
		at = time.Now()
	}
	return client.Snapshot{
		Hosts:             hosts,
		Daemons:           append([]client.DaemonStatus(nil), b.Daemons...),
		Apps:              apps,
		Drafts:            append([]model.DraftInfo(nil), b.Drafts...),
		Previews:          append([]model.PreviewInfo(nil), b.Previews...),
		EventTotal:        len(b.EventLog),
		Unreconciled:      b.Unreconciled,
		OrphansIncomplete: b.OrphansIncomplete,
		Notify:            append([]string(nil), b.Notify...),
		ConfigApps:        b.ConfigApps,
		GitInterval:       b.GitInterval,
		At:                at,
		Version:           b.Version,
	}, b.Err
}

func (b *Backend) Events(_ context.Context, q client.EventQuery) ([]model.Event, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []model.Event
	for _, ev := range b.EventLog {
		if q.App != "" && ev.App != q.App {
			continue
		}
		if q.Host != "" {
			host := ""
			for i := range b.Apps {
				if b.Apps[i].App == ev.App {
					host = b.Apps[i].Host
					break
				}
			}
			if host != q.Host {
				continue
			}
		}
		out = append(out, ev)
	}
	total := len(out)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, total, b.Err
}

func (b *Backend) Orphans(_ context.Context) ([]model.Orphan, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.OrphanItems, b.OrphansIncomplete, b.Err
}

func (b *Backend) Sync(_ context.Context, appName string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Syncs++
	if b.Err != nil {
		return b.Err
	}
	// A preview with a blocking clash is refused, as the controller refuses it.
	for _, p := range b.Previews {
		if p.Name != appName {
			continue
		}
		var msgs []string
		for _, c := range p.Clashes {
			if c.Blocking {
				msgs = append(msgs, c.Message)
			}
		}
		if len(msgs) > 0 {
			msg := fmt.Sprintf("sync refused: %d clash(es) block the sync: %s", len(msgs), strings.Join(msgs, "; "))
			for i := range b.Apps {
				if b.Apps[i].App == appName {
					b.Apps[i].Sync = model.SyncError
					b.Apps[i].Error = msg
				}
			}
			b.signal()
			return errors.New(msg)
		}
	}
	for i := range b.Apps {
		if b.Apps[i].App == appName {
			b.Apps[i].Sync = model.SyncSynced
			b.Apps[i].Diff = nil
		}
	}
	b.signal()
	return nil
}

func (b *Backend) Refresh(_ context.Context, appName string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Refreshes++
	b.signal()
	return b.Err
}

func (b *Backend) Lifecycle(_ context.Context, appName, action string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.LifecycleCalls = append(b.LifecycleCalls, appName+":"+action)
	if b.Err != nil {
		return b.Err
	}
	switch action {
	case "stop", "pause":
		b.Paused[appName] = true
	case "start", "unpause":
		delete(b.Paused, appName)
	}
	for i := range b.Apps {
		if b.Apps[i].App != appName {
			continue
		}
		switch action {
		case "stop":
			b.Apps[i].Health = model.HealthDegraded
			for j := range b.Apps[i].Live {
				b.Apps[i].Live[j].State = "exited"
			}
		case "pause":
			for j := range b.Apps[i].Live {
				b.Apps[i].Live[j].State = "paused"
			}
		case "start", "unpause", "restart":
			b.Apps[i].Health = model.HealthHealthy
			for j := range b.Apps[i].Live {
				b.Apps[i].Live[j].State = "running"
			}
		}
	}
	b.signal()
	return nil
}

// HasApp answers from Apps, without counting as a Snapshot read.
func (b *Backend) HasApp(_ context.Context, name string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Err != nil {
		return false, b.Err
	}
	for i := range b.Apps {
		if b.Apps[i].App == name {
			return true, nil
		}
	}
	return false, nil
}

func (b *Backend) Logs(_ context.Context, app, container string, tail int) ([]model.LogLine, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.LogReads = append(b.LogReads, app+"/"+container)
	if b.Err != nil {
		return nil, b.Err
	}
	lines := b.LogLines[container]
	if n := runtime.LogTail(tail); len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return append([]model.LogLine(nil), lines...), nil
}

func (b *Backend) HostContainerLogs(_ context.Context, _ string, id string, tail int) ([]model.LogLine, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.HostContainerCalls = append(b.HostContainerCalls, "logs:"+id)
	switch {
	case b.Err != nil:
		return nil, b.Err
	case b.HostContainerErr != nil:
		return nil, b.HostContainerErr
	}
	lines, ok := b.HostLogs[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
	}
	if n := runtime.LogTail(tail); len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return append([]model.LogLine(nil), lines...), nil
}

func (b *Backend) HostContainerStats(_ context.Context, _ string, id string) (model.ContainerStats, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.HostContainerCalls = append(b.HostContainerCalls, "stats:"+id)
	switch {
	case b.Err != nil:
		return model.ContainerStats{}, b.Err
	case b.HostContainerErr != nil:
		return model.ContainerStats{}, b.HostContainerErr
	}
	if _, ok := b.HostLogs[id]; !ok {
		return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
	}
	st, ok := b.HostStats[id]
	if !ok {
		return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNotRunning, id)
	}
	return st, nil
}

func (b *Backend) Image(_ context.Context, _, container string) (model.ImageInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ImageReads++
	switch {
	case b.Err != nil:
		return model.ImageInfo{}, b.Err
	case b.ImageErr != nil:
		return model.ImageInfo{}, b.ImageErr
	case b.Images == nil:
		return model.ImageInfo{}, model.ErrImageUnsupported
	}
	info, ok := b.Images[container]
	if !ok {
		return model.ImageInfo{}, fmt.Errorf("no image for container %q", container)
	}
	return info, nil
}

func (b *Backend) Inventory(_ context.Context, host string) (model.HostInventory, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.Err != nil:
		return model.HostInventory{}, b.Err
	case b.InventoryErr != nil:
		return model.HostInventory{}, b.InventoryErr
	}
	inv, ok := b.Inventories[host]
	if !ok {
		return model.HostInventory{}, model.ErrNoHost
	}
	return inv, nil
}

func (b *Backend) Compose(_ context.Context, app string) (model.ComposeView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ComposeReads++
	if b.Err != nil {
		return model.ComposeView{}, b.Err
	}
	v, ok := b.ComposeViews[app]
	if !ok {
		return model.ComposeView{}, fmt.Errorf("unknown app %q", app)
	}
	v.Marks = append([]model.ComposeMark(nil), v.Marks...)
	return v, nil
}

func (b *Backend) SetPaused(_ context.Context, appName string, paused bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if paused {
		b.Paused[appName] = true
	} else {
		delete(b.Paused, appName)
	}
	for i := range b.Apps {
		if b.Apps[i].App == appName {
			b.Apps[i].Paused = paused
		}
	}
	b.signal()
	return nil
}

// CheckUpdates counts the call; the fake has no registry to ask.
func (b *Backend) CheckUpdates(_ context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.UpdateChecks++
	return b.Err
}

// Watch returns a channel that receives a value on each signal (the command
// methods signal, and so does Changed). The channel closes when ctx is done.
func (b *Backend) Watch(ctx context.Context) (<-chan struct{}, error) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.watchers = append(b.watchers, ch)
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, w := range b.watchers {
			if w == ch {
				b.watchers = append(b.watchers[:i], b.watchers[i+1:]...)
				break
			}
		}
		close(ch)
	}()
	return ch, nil
}

// Changed signals the Watch subscribers, as if the backend had changed. Tests
// edit Apps first, then call it.
func (b *Backend) Changed() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.signal()
}

// signal wakes every watcher without blocking (one pending value covers any
// number of changes). Callers hold b.mu.
func (b *Backend) signal() {
	for _, ch := range b.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// AddEvent appends an event (newest first) — test helper.
func (b *Backend) AddEvent(ev model.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.EventLog = append([]model.Event{ev}, b.EventLog...)
	b.signal()
}

var _ client.Backend = (*Backend)(nil)

// draftCall records one draft command and returns the configured error.
func (b *Backend) draftCall(call string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.DraftCalls = append(b.DraftCalls, call)
	return b.Err
}

// CreateDraft adds the draft to Drafts.
func (b *Backend) CreateDraft(_ context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	if err := b.draftCall("create " + spec.Name); err != nil {
		return model.DraftInfo{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	info := model.DraftInfo{Name: spec.Name, Host: spec.Host, Path: "compose.yaml", SecretEnv: spec.SecretEnv,
		Clashes: b.CreateClashes, ClashNote: b.CreateClashNote}
	if spec.From != "" {
		info.From = &model.DraftFrom{App: spec.From}
	}
	b.Drafts = append(b.Drafts, info)
	b.signal()
	return info, nil
}

// CreatePreview adds the preview to Previews (nothing deploys).
func (b *Backend) CreatePreview(_ context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	name := spec.Name
	if name == "" {
		name = preview.DefaultName(spec.App, spec.Branch)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.PreviewCalls = append(b.PreviewCalls, "create "+name)
	if b.Err != nil {
		return model.PreviewInfo{}, b.Err
	}
	info := model.PreviewInfo{Name: name, App: spec.App, Branch: spec.Branch, Host: spec.Host, Project: name,
		AppSecret: spec.AppSecret, Clashes: b.CreateClashes}
	b.Previews = append(b.Previews, info)
	b.signal()
	return info, nil
}

// CheckApp answers AppCheck.
func (b *Backend) CheckApp(_ context.Context, spec model.AppSpec) (model.AppCheck, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.AppCalls = append(b.AppCalls, "check "+spec.Name)
	if b.Err != nil {
		return model.AppCheck{}, b.Err
	}
	return b.appCheck(), nil
}

func (b *Backend) appCheck() model.AppCheck {
	if b.AppCheck == nil {
		return model.AppCheck{OK: true}
	}
	return *b.AppCheck
}

// AddApp adds the app to Apps when AppCheck is OK.
func (b *Backend) AddApp(_ context.Context, spec model.AppSpec) (model.AppCheck, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.AppCalls = append(b.AppCalls, "add "+spec.Name)
	if b.Err != nil {
		return model.AppCheck{}, b.Err
	}
	chk := b.appCheck()
	if !chk.OK {
		return chk, fmt.Errorf("%w: %s", model.ErrAppRefused, strings.Join(chk.Problems, "; "))
	}
	b.Apps = append(b.Apps, model.AppStatus{App: spec.Name, Host: spec.Host, Sync: model.SyncUnknown})
	b.signal()
	return chk, nil
}

// Credentials answers Creds.
func (b *Backend) Credentials(_ context.Context) ([]model.Credential, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Err != nil {
		return nil, b.Err
	}
	return append([]model.Credential(nil), b.Creds...), nil
}

func (b *Backend) credCheck(host string) model.CredCheck {
	chk := model.CredCheck{OK: true}
	if b.CredCheck != nil {
		chk = *b.CredCheck
	}
	for _, c := range b.Creds {
		if strings.EqualFold(c.Host, host) {
			chk.Replaces = true
		}
	}
	return chk
}

// CheckCredential answers CredCheck.
func (b *Backend) CheckCredential(_ context.Context, spec model.CredSpec) (model.CredCheck, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.CredCalls = append(b.CredCalls, "check "+spec.Host)
	if b.Err != nil {
		return model.CredCheck{}, b.Err
	}
	return b.credCheck(spec.Host), nil
}

// SaveCredential adds or replaces the host's entry when CredCheck is OK.
func (b *Backend) SaveCredential(_ context.Context, spec model.CredSpec) (model.CredCheck, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.CredCalls = append(b.CredCalls, "save "+spec.Host)
	if b.Err != nil {
		return model.CredCheck{}, b.Err
	}
	chk := b.credCheck(spec.Host)
	if !chk.OK {
		return chk, fmt.Errorf("%w: %s", model.ErrCredRefused, strings.Join(chk.Problems, "; "))
	}
	for i := range b.Creds {
		if strings.EqualFold(b.Creds[i].Host, spec.Host) {
			b.Creds[i].Username = spec.Username
			return chk, nil
		}
	}
	b.Creds = append(b.Creds, model.Credential{Host: spec.Host, Username: spec.Username, TokenFile: "/fake/secrets/" + spec.Host + ".token"})
	return chk, nil
}

// RemoveCredential drops the host's entry; confirm must be the host.
func (b *Backend) RemoveCredential(_ context.Context, host, confirm string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.CredCalls = append(b.CredCalls, "rm "+host)
	if b.Err != nil {
		return b.Err
	}
	if confirm != host {
		return dr.Invalid("type the host to remove its credential")
	}
	for i := range b.Creds {
		if strings.EqualFold(b.Creds[i].Host, host) {
			b.Creds = append(b.Creds[:i:i], b.Creds[i+1:]...)
			return nil
		}
	}
	return dr.Invalid("no credential for %s", host)
}

// RemoveApp drops the app from Apps; confirm must be its name.
func (b *Backend) RemoveApp(_ context.Context, name, confirm string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.AppCalls = append(b.AppCalls, "rm "+name)
	if b.Err != nil {
		return b.Err
	}
	if confirm != name {
		return dr.Invalid("type the app name to remove it")
	}
	for i := range b.Apps {
		if b.Apps[i].App == name {
			b.Apps = append(b.Apps[:i:i], b.Apps[i+1:]...)
			b.signal()
			return nil
		}
	}
	return dr.Invalid("%s is not a config app", name)
}

// SetApp sets the app's autoSync and interval in Apps. Each
// call is recorded in AppCalls as "set NAME" with the settings it names.
func (b *Backend) SetApp(_ context.Context, name string, s model.AppSettings) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := "set " + name
	if s.AutoSync != nil {
		call += fmt.Sprintf(" autosync=%t", *s.AutoSync)
	}
	if s.Interval != nil {
		call += " interval=" + *s.Interval
	}
	b.AppCalls = append(b.AppCalls, call)
	if b.Err != nil {
		return b.Err
	}
	for i := range b.Apps {
		if b.Apps[i].App == name {
			if s.AutoSync != nil {
				b.Apps[i].AutoSync = *s.AutoSync
			}
			if s.Interval != nil {
				b.Apps[i].Interval = *s.Interval
				if *s.Interval == "0" {
					b.Apps[i].Interval = ""
				}
			}
			b.signal()
			return nil
		}
	}
	return dr.Invalid("%s is not a config app", name)
}

// SetSettings sets GitInterval. Each call is recorded in AppCalls as
// "settings APP" with the settings it names.
func (b *Backend) SetSettings(_ context.Context, app string, s model.Settings) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := "settings " + app
	if s.Interval != nil {
		call += " interval=" + *s.Interval
	}
	b.AppCalls = append(b.AppCalls, call)
	if b.Err != nil {
		return b.Err
	}
	if s.Interval != nil {
		b.GitInterval = *s.Interval
		b.signal()
	}
	return nil
}

// SetPreviewExpiry sets a preview's expiry: a set expiry is an hour away here.
func (b *Backend) SetPreviewExpiry(_ context.Context, preview, expire string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.PreviewCalls = append(b.PreviewCalls, "expiry "+preview+" "+expire)
	if b.Err != nil {
		return b.Err
	}
	for i := range b.Previews {
		if b.Previews[i].Name == preview {
			b.Previews[i].ExpiresAt = time.Time{}
			if expire != "" {
				b.Previews[i].ExpiresAt = time.Now().Add(time.Hour)
			}
		}
	}
	b.signal()
	return nil
}

// DiscardPreview removes the preview from Previews when confirm names it.
func (b *Backend) DiscardPreview(_ context.Context, preview, confirm string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.PreviewCalls = append(b.PreviewCalls, "discard "+preview)
	if b.Err != nil {
		return b.Err
	}
	if confirm != preview {
		return dr.Invalid("type the preview name to discard it")
	}
	for i := range b.Previews {
		if b.Previews[i].Name == preview {
			b.Previews = append(b.Previews[:i:i], b.Previews[i+1:]...)
			break
		}
	}
	b.signal()
	return nil
}

// DraftDetail answers the configured detail of a draft.
func (b *Backend) DraftDetail(_ context.Context, draft string) (model.DraftDetail, error) {
	if err := b.draftCall("detail " + draft); err != nil {
		return model.DraftDetail{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.DraftDetails[draft], nil
}

// DraftRead answers the configured file of a draft.
func (b *Backend) DraftRead(_ context.Context, draft, path string) (model.DraftFile, error) {
	if err := b.draftCall("read " + draft + " " + path); err != nil {
		return model.DraftFile{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.DraftFiles[draft+" "+path]
	if !ok {
		return model.DraftFile{}, fmt.Errorf("no such file %s in %s", path, draft)
	}
	return f, nil
}

// DraftWrite stores the content as the file's new configured content.
func (b *Backend) DraftWrite(_ context.Context, draft, path, content, version string) (string, error) {
	if err := b.draftCall("write " + draft + " " + path); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.DraftFiles == nil {
		b.DraftFiles = map[string]model.DraftFile{}
	}
	cur, exists := b.DraftFiles[draft+" "+path]
	if exists && cur.Version != version || !exists && version != "" {
		return "", errors.New("file changed, reopen")
	}
	next := model.DraftFile{Path: path, Content: content, Version: "v" + fmt.Sprint(len(content))}
	b.DraftFiles[draft+" "+path] = next
	return next.Version, nil
}

// DraftRemove forgets the file.
func (b *Backend) DraftRemove(_ context.Context, draft, path string) error {
	if err := b.draftCall("remove " + draft + " " + path); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.DraftFiles, draft+" "+path)
	return nil
}

// DraftMkdir records the call.
func (b *Backend) DraftMkdir(_ context.Context, draft, path string) error {
	return b.draftCall("mkdir " + draft + " " + path)
}

// SealPreview answers Preview.
func (b *Backend) SealPreview(_ context.Context, draft string) (model.SealPreview, error) {
	if err := b.draftCall("preview " + draft); err != nil {
		return model.SealPreview{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Preview, nil
}

// SealDraft records the seal and bumps the draft's seal count.
func (b *Backend) SealDraft(_ context.Context, draft, token, message string) (model.DraftSeal, error) {
	if err := b.draftCall("seal " + draft + " " + message); err != nil {
		return model.DraftSeal{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.Drafts {
		if b.Drafts[i].Name == draft {
			b.Drafts[i].Seals++
			b.Drafts[i].LastMessage = message
		}
	}
	return model.DraftSeal{Hash: "fakeseal", Message: message}, nil
}

// RollbackDraft records the call; a confirm that is not the draft's name is
// refused, as the controller refuses it.
func (b *Backend) RollbackDraft(_ context.Context, draft, seal, confirm string) error {
	if err := b.draftCall("rollback " + draft + " " + seal); err != nil {
		return err
	}
	if confirm != draft {
		return dr.Invalid("type the draft name to roll back")
	}
	return nil
}

// SetDraftAutoSync records the call and sets the draft's autoSync.
func (b *Backend) SetDraftAutoSync(_ context.Context, draft string, on bool) error {
	if err := b.draftCall(fmt.Sprintf("autosync %s %t", draft, on)); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.Drafts {
		if b.Drafts[i].Name == draft {
			b.Drafts[i].AutoSync = on
		}
	}
	return nil
}

// PublishDraft records the publish on the draft (its commit is "fakecommit")
// when confirm names it, and answers a snippet naming the draft.
func (b *Backend) PublishDraft(_ context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error) {
	if err := b.draftCall("publish " + draft); err != nil {
		return model.PublishResult{}, err
	}
	if spec.Confirm != draft {
		return model.PublishResult{}, dr.Invalid("type the draft name to publish it")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.Drafts {
		if b.Drafts[i].Name == draft {
			b.Drafts[i].Published = &model.DraftPublished{URL: spec.URL, Branch: spec.Branch, Path: spec.Path, Commit: "fakecommit"}
		}
	}
	b.signal()
	snippet := "apps:\n  - name: " + draft + "\n    repo: " + spec.URL + "\n    ref: " + spec.Branch + "\n    path: compose.yaml\n    autoSync: false\n"
	return model.PublishResult{Commit: "fakecommit", Snippet: snippet}, nil
}

// DiscardDraft removes the draft from Drafts when confirm names it.
func (b *Backend) DiscardDraft(_ context.Context, draft, confirm string) error {
	if err := b.draftCall("discard " + draft); err != nil {
		return err
	}
	if confirm != draft {
		return dr.Invalid("type the draft name to discard it")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.Drafts {
		if b.Drafts[i].Name == draft {
			b.Drafts = append(b.Drafts[:i:i], b.Drafts[i+1:]...)
			break
		}
	}
	b.signal()
	return nil
}
