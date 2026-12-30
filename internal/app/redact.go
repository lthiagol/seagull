package app

import (
	"github.com/lthiagol/seagull/internal/model"
)

// redacted stands in for a secret where text reaches a client: scrubSecrets
// and the credential errors replace the token with it.
const redacted = "***"

// snapshotProject is the desired project a snapshot carries: its name, which
// the TUI draws as the app's project. The services, networks and volumes are
// left out: no client reads them, and their env, labels, commands and
// entrypoints are the bulk of a snapshot. The store's project is not touched.
func snapshotProject(proj *model.ComposeProject) *model.ComposeProject {
	if proj == nil {
		return nil
	}
	return &model.ComposeProject{Name: proj.Name}
}

// snapshotLive returns the containers a snapshot carries: the fields the TUI
// draws (name, service, image, state, health, start time, restart policy,
// ports, volumes, networks, finished) and whether proj, nil when unknown, lacks
// their service, as the snapshot's own project has no services. Env, labels, commands, entrypoints, the id and
// the project are left out: no client reads them. The slice is shared with
// the store, so it is copied.
func snapshotLive(live []model.Container, proj *model.ComposeProject) []model.Container {
	if live == nil {
		return nil
	}
	out := make([]model.Container, len(live))
	for i, ct := range live {
		desired := proj == nil
		if !desired {
			_, desired = proj.Services[ct.Service]
		}
		out[i] = model.Container{
			Name:          ct.Name,
			Service:       ct.Service,
			Image:         ct.Image,
			State:         ct.State,
			Health:        ct.Health,
			StartedAt:     ct.StartedAt,
			RestartPolicy: ct.RestartPolicy,
			Ports:         ct.Ports,
			Volumes:       ct.Volumes,
			Networks:      ct.Networks,
			Finished:      ct.Finished,
			Undesired:     !desired,
		}
	}
	return out
}

// redactedView is an app's Desired and Live as a snapshot carries them. It is
// built when the status is written and then handed out as it is: the copies
// are never changed, so readers may share them. The source fields are kept to
// tell whether the view still belongs to the status it was built from (a write
// that bypasses the controller leaves an old view behind).
type redactedView struct {
	desired    *model.ComposeProject // the status's Desired when the view was built
	live       []model.Container     // the status's Live when the view was built
	outDesired *model.ComposeProject
	outLive    []model.Container
}

func newRedactedView(st *model.AppStatus) redactedView {
	return redactedView{desired: st.Desired, live: st.Live,
		outDesired: snapshotProject(st.Desired), outLive: snapshotLive(st.Live, st.Desired)}
}

// matches reports whether v was built from st's current Desired and Live.
func (v redactedView) matches(st *model.AppStatus) bool {
	return v.desired == st.Desired && sameContainers(v.live, st.Live)
}

// sameContainers reports whether a and b are the same slice: same length and
// nil-ness, and the same first element when there is one.
func sameContainers(a, b []model.Container) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}
