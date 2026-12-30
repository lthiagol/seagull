package tui

import (
	"reflect"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/plaintext"
)

// The backend may be a separate process (seagull serve), so every string it
// hands over is untrusted text: names, errors, diffs, events, op messages.
// They pass wireText on the way in, like log lines pass logText.

// wireText is s as it may be drawn: like logText (no escape sequences,
// control or format characters, a tab is a space), but line breaks stay
// (as \n): multi-line errors and summaries wrap where they did. Rows that
// hold one line flatten them (oneLineText).
func wireText(s string) string { return plaintext.Text(s) }

// wireClean reports whether wireText returns s unchanged.
func wireClean(s string) bool { return plaintext.Clean(s) }

// logText is a log line as it may be drawn: no escape sequences, control or
// format characters, and a tab is a space.
func logText(s string) string { return plaintext.Line(s) }

// wireErr is an error's text as it may be drawn.
func wireErr(err error) string {
	return wireText(err.Error())
}

// scrubbed returns a deep copy of v with every string passed through
// wireText. Structs with unexported fields (time.Time) are copied as is.
func scrubbed[T any](v T) T {
	return scrub(reflect.ValueOf(&v).Elem()).Interface().(T)
}

func scrub(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.String:
		out.SetString(wireText(v.String()))
	case reflect.Struct:
		t := v.Type()
		for i := range t.NumField() {
			if !t.Field(i).IsExported() {
				out.Set(v)
				return out
			}
		}
		for i := range t.NumField() {
			out.Field(i).Set(scrub(v.Field(i)))
		}
	case reflect.Slice:
		if v.IsNil() {
			return out
		}
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(scrub(v.Index(i)))
		}
	case reflect.Map:
		if v.IsNil() {
			return out
		}
		out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
		it := v.MapRange()
		for it.Next() {
			out.SetMapIndex(scrub(it.Key()), scrub(it.Value()))
		}
	case reflect.Pointer:
		if v.IsNil() {
			return out
		}
		p := reflect.New(v.Type().Elem())
		p.Elem().Set(scrub(v.Elem()))
		out.Set(p)
	default:
		out.Set(v)
	}
	return out
}

// Typed entry points (the reflection walk is generic).
func scrubOrphans(o []model.Orphan) []model.Orphan { return scrubbed(o) }

// scrubSnapshot is scrubbed for client.Snapshot written out by hand: every
// refresh that changes the snapshot walks all of it, and the reflective walk
// made about 35k allocations at 100 apps. The input is the backend's value,
// which a remote client caches and hands back on a 304, so it is never
// written. Strings and the string lists and maps that hold only clean
// strings are shared with the input (the TUI never writes into a snapshot);
// structs are copied by value, and slices of structs and pointers are new.
// TestScrubSnapshotMatchesReflection pins this to scrubbed.
func scrubSnapshot(s client.Snapshot) client.Snapshot {
	out := s
	out.Hosts = scrubList(s.Hosts, scrubHost)
	out.Apps = scrubList(s.Apps, scrubApp)
	out.Drafts = scrubList(s.Drafts, scrubDraft)
	out.Previews = scrubList(s.Previews, scrubPreview)
	out.Notify = wireStrings(s.Notify)
	if s.ConfigApps != nil {
		n := *s.ConfigApps
		out.ConfigApps = &n
	}
	out.GitInterval = wireText(s.GitInterval)
	out.Version = wireText(s.Version)
	out.Daemons = scrubList(s.Daemons, scrubDaemon)
	out.Tag = wireText(s.Tag)
	return out
}

// wireStrings is ss with every string scrubbed: ss itself when they are all
// clean, a new slice otherwise.
func wireStrings(ss []string) []string {
	for i, s := range ss {
		if !wireClean(s) {
			out := make([]string, len(ss))
			copy(out, ss[:i])
			for j := i; j < len(ss); j++ {
				out[j] = wireText(ss[j])
			}
			return out
		}
	}
	return ss
}

// wireStringMap is m with every key and value scrubbed: m itself when they
// are all clean, a new map otherwise.
func wireStringMap(m map[string]string) map[string]string {
	for k, v := range m {
		if !wireClean(k) || !wireClean(v) {
			out := make(map[string]string, len(m))
			for k, v := range m {
				out[wireText(k)] = wireText(v)
			}
			return out
		}
	}
	return m
}

// scrubList is a new slice of xs with f applied to each element (nil stays nil).
func scrubList[T any](xs []T, f func(T) T) []T {
	if xs == nil {
		return nil
	}
	out := make([]T, len(xs))
	for i, x := range xs {
		out[i] = f(x)
	}
	return out
}

// scrubMapOf is a new map of m with its keys scrubbed and f applied to each
// value (nil stays nil).
func scrubMapOf[V any](m map[string]V, f func(V) V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[wireText(k)] = f(v)
	}
	return out
}

func scrubHost(h model.HostPill) model.HostPill {
	h.Name = wireText(h.Name)
	h.Transport = wireText(h.Transport)
	return h
}

func scrubApp(a model.AppStatus) model.AppStatus {
	a.App = wireText(a.App)
	a.Host = wireText(a.Host)
	a.Interval = wireText(a.Interval)
	a.Repo = wireText(a.Repo)
	a.Ref = wireText(a.Ref)
	a.Sync = model.SyncStatus(wireText(string(a.Sync)))
	a.Health = model.Health(wireText(string(a.Health)))
	a.Diff = scrubDiff(a.Diff)
	a.Desired = scrubProject(a.Desired)
	a.Live = scrubList(a.Live, scrubContainer)
	a.Revision = wireText(a.Revision)
	a.InFlightAction = wireText(a.InFlightAction)
	a.Error = wireText(a.Error)
	a.Warnings = wireStrings(a.Warnings)
	a.Applied = scrubEventChanges(a.Applied)
	a.Updates = scrubList(a.Updates, scrubServiceUpdate)
	return a
}

func scrubDiff(d *model.Diff) *model.Diff {
	if d == nil {
		return nil
	}
	out := *d
	out.App = wireText(d.App)
	out.Items = scrubList(d.Items, scrubDiffItem)
	return &out
}

func scrubDiffItem(it model.DiffItem) model.DiffItem {
	it.Service = wireText(it.Service)
	it.Container = wireText(it.Container)
	it.Type = model.DiffType(wireText(string(it.Type)))
	it.Reason = wireText(it.Reason)
	it.Image = wireText(it.Image)
	it.Changes = scrubList(it.Changes, scrubFieldChange)
	return it
}

func scrubFieldChange(c model.FieldChange) model.FieldChange {
	c.Field = wireText(c.Field)
	c.Old = wireText(c.Old)
	c.New = wireText(c.New)
	c.Keys = wireStrings(c.Keys)
	c.Added = wireStrings(c.Added)
	return c
}

func scrubProject(p *model.ComposeProject) *model.ComposeProject {
	if p == nil {
		return nil
	}
	out := *p
	out.Name = wireText(p.Name)
	out.Services = scrubMapOf(p.Services, scrubService)
	out.Networks = scrubMapOf(p.Networks, scrubNetwork)
	out.Volumes = scrubMapOf(p.Volumes, scrubVolume)
	out.Specs = scrubMapOf(p.Specs, wireStringMap)
	out.LocalEdits = wireStrings(p.LocalEdits)
	return &out
}

func scrubService(s model.Service) model.Service {
	s.Image = wireText(s.Image)
	s.Command = wireStrings(s.Command)
	s.Entrypoint = wireStrings(s.Entrypoint)
	s.Env = wireStringMap(s.Env)
	s.Ports = scrubList(s.Ports, scrubPort)
	s.Volumes = wireStrings(s.Volumes)
	s.Networks = wireStrings(s.Networks)
	s.DependsOn = wireStrings(s.DependsOn)
	s.Restart = wireText(s.Restart)
	s.Labels = wireStringMap(s.Labels)
	s.ContainerName = wireText(s.ContainerName)
	s.Files = wireStrings(s.Files)
	s.FileMounts = wireStrings(s.FileMounts)
	return s
}

func scrubPort(p model.Port) model.Port {
	p.HostIP = wireText(p.HostIP)
	p.Proto = wireText(p.Proto)
	return p
}

func scrubNetwork(n model.NetworkSpec) model.NetworkSpec {
	n.RealName = wireText(n.RealName)
	return n
}

func scrubVolume(v model.VolumeSpec) model.VolumeSpec {
	v.RealName = wireText(v.RealName)
	return v
}

func scrubContainer(c model.Container) model.Container {
	c.ID = wireText(c.ID)
	c.Name = wireText(c.Name)
	c.Project = wireText(c.Project)
	c.Service = wireText(c.Service)
	c.Image = wireText(c.Image)
	c.State = wireText(c.State)
	c.Command = wireStrings(c.Command)
	c.Env = wireStringMap(c.Env)
	c.Ports = scrubList(c.Ports, scrubPort)
	c.Labels = wireStringMap(c.Labels)
	c.Health = wireText(c.Health)
	c.Entrypoint = wireStrings(c.Entrypoint)
	c.RestartPolicy = wireText(c.RestartPolicy)
	c.Volumes = wireStrings(c.Volumes)
	c.Networks = wireStrings(c.Networks)
	return c
}

func scrubServiceUpdate(u model.ServiceUpdate) model.ServiceUpdate {
	u.Service = wireText(u.Service)
	u.Image = wireText(u.Image)
	u.Kind = wireText(u.Kind)
	u.Current = wireText(u.Current)
	u.Latest = wireText(u.Latest)
	u.Major = wireText(u.Major)
	return u
}

func scrubDraft(d model.DraftInfo) model.DraftInfo {
	d.Name = wireText(d.Name)
	d.Host = wireText(d.Host)
	d.Folder = wireText(d.Folder)
	d.Path = wireText(d.Path)
	d.LastMessage = wireText(d.LastMessage)
	if p := d.Published; p != nil {
		out := *p
		out.URL = wireText(p.URL)
		out.Branch = wireText(p.Branch)
		out.Path = wireText(p.Path)
		out.Commit = wireText(p.Commit)
		d.Published = &out
	}
	if f := d.From; f != nil {
		out := *f
		out.App = wireText(f.App)
		out.Revision = wireText(f.Revision)
		d.From = &out
	}
	d.Clashes = scrubList(d.Clashes, scrubDraftClash)
	d.ClashNote = wireText(d.ClashNote)
	d.SecretEnv = wireText(d.SecretEnv)
	return d
}

func scrubDraftClash(c model.DraftClash) model.DraftClash {
	c.Kind = wireText(c.Kind)
	c.Message = wireText(c.Message)
	c.Subject = wireText(c.Subject)
	c.UsedBy = wireText(c.UsedBy)
	c.Fix = wireText(c.Fix)
	return c
}

func scrubPreview(p model.PreviewInfo) model.PreviewInfo {
	p.Name = wireText(p.Name)
	p.App = wireText(p.App)
	p.Branch = wireText(p.Branch)
	p.Host = wireText(p.Host)
	p.Project = wireText(p.Project)
	p.Synced = wireText(p.Synced)
	p.Clashes = scrubList(p.Clashes, scrubDraftClash)
	return p
}

func scrubDaemon(d client.DaemonStatus) client.DaemonStatus {
	d.Name = wireText(d.Name)
	d.Transport = wireText(d.Transport)
	d.State = wireText(d.State)
	d.Version = wireText(d.Version)
	d.Warning = wireText(d.Warning)
	d.Err = wireText(d.Err)
	d.GitInterval = wireText(d.GitInterval)
	d.Notify = wireStrings(d.Notify)
	return d
}

// scrubEvents is scrubbed for model.Event written out by hand: the reflective
// walk made each refresh allocate ~2 MB over the 500-event history. It must
// match scrubbed on every field; TestScrubEventsMatchesReflection fails when
// a field is added to Event or EventChange and not handled here.
func scrubEvents(e []model.Event) []model.Event {
	if e == nil {
		return nil
	}
	out := make([]model.Event, len(e))
	for i, ev := range e {
		ev.App = wireText(ev.App)
		ev.Action = wireText(ev.Action)
		ev.Result = wireText(ev.Result)
		ev.Summary = wireText(ev.Summary)
		ev.Revision = wireText(ev.Revision)
		ev.By = wireText(ev.By)
		ev.Changes = scrubEventChanges(ev.Changes)
		out[i] = ev
	}
	return out
}

func scrubEventChanges(cs []model.EventChange) []model.EventChange {
	if cs == nil {
		return nil
	}
	out := make([]model.EventChange, len(cs))
	for i, c := range cs {
		c.Service = wireText(c.Service)
		c.Field = wireText(c.Field)
		c.Old = wireText(c.Old)
		c.New = wireText(c.New)
		c.Keys = wireStrings(c.Keys)
		c.Added = wireStrings(c.Added)
		out[i] = c
	}
	return out
}
