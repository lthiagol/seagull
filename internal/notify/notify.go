// Package notify sends the controller's events out. The one channel is ntfy
// (ntfy.sh or a self-hosted server), over the standard library's HTTP client.
package notify

// Kind is the kind of an event.
type Kind string

const (
	Drift  Kind = "drift"  // live state diverged from git
	Failed Kind = "failed" // sync error, or unhealthy containers
	Healed Kind = "healed" // a sync fixed live drift
	Update Kind = "update" // a newer image is available (report only)
	// GitDown and GitBack are sent once per repo host when git becomes
	// unreachable and when it is back. They ride the "failed" events filter
	// (filterKind), so no config change is needed.
	GitDown Kind = "git-down"
	GitBack Kind = "git-back"
)

// filterKind is the events: name that enables k.
func filterKind(k Kind) Kind {
	if k == GitDown || k == GitBack {
		return Failed
	}
	return k
}

// Event is one notifiable outcome of a reconcile pass. Summary is the pass
// summary as the event history records it (already redacted). Changes name
// fields as "service · field", never their values.
type Event struct {
	Kind    Kind
	App     string
	Host    string
	Summary string
	// Warnings are those of a pass that failed, apart from its error in Summary:
	// a channel with little room cuts them first.
	Warnings []string
	Changes  []string
	// Degraded marks a failed event whose containers are unhealthy while the
	// sync itself did not error.
	Degraded bool
}
