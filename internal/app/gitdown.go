package app

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/source"
)

// fallback is the Reconciler.Fallback of a pass: when the clone/fetch failed
// because the remote is unreachable (FetchError.Unreachable; not an auth or ref
// error the user must fix) and the app has a checkout, the desired state comes
// from that checkout, so status and health stay visible during a git outage.
// The warning is stable across polls (errorKey, first line), so a repeated
// outage pass records no new history event. *warned gets the warning, and
// *unreachable whether the load failed because git was unreachable (with or
// without a checkout to fall back to).
func (c *Controller) fallback(warned *string, unreachable *bool) func(context.Context, model.App, error) (*model.ComposeProject, string, string, bool) {
	el, ok := c.source.(existingLoader)
	if !ok {
		return nil
	}
	return func(ctx context.Context, app model.App, loadErr error) (*model.ComposeProject, string, string, bool) {
		var fe *source.FetchError
		if !errors.As(loadErr, &fe) || !fe.Unreachable {
			return nil, "", "", false
		}
		*unreachable = true
		proj, path, err := el.LoadExisting(ctx, app)
		if err != nil {
			return nil, "", "", false
		}
		msg, _, _ := strings.Cut(strings.TrimSpace(errorKey(fe.Err.Error())), "\n")
		*warned = "git fetch failed, showing the last checkout: " + msg
		return proj, path, *warned, true
	}
}

// noteGit sends one notification when a repo host becomes unreachable and
// one when it is back, per host, not per app. The state is one flag per app:
// set by a pass whose load found git unreachable, cleared by any other pass of
// it that fetched (git answered, whatever else went wrong), and dropped with the repo it
// was for (see appState.newSource). A host is down while any app that still exists is
// flagged on it; apps that are gone (removed, a preview expired, a draft discarded)
// are dropped first and never count as recovery.
func (c *Controller) noteGit(a model.App, unreachable bool, warning string) {
	host := repoHost(a.Repo)
	var ev *notify.Event
	c.mu.Lock()
	for name, s := range c.states {
		if !s.gitDown {
			continue
		}
		if _, ok := c.appLocked(name); !ok {
			s.gitDown, s.gitDownHost = false, ""
		}
	}
	before := c.downCountLocked(host)
	s := c.stateLocked(a.Name)
	s.gitDown, s.gitDownHost = unreachable, ""
	if unreachable {
		s.gitDownHost = host
	}
	after := c.downCountLocked(host)
	switch {
	case before == 0 && after > 0:
		if warning == "" {
			warning = "git fetch failed: the repo host is unreachable"
		}
		ev = &notify.Event{Kind: notify.GitDown, Host: host, Summary: warning}
	case before > 0 && after == 0:
		ev = &notify.Event{Kind: notify.GitBack, Host: host, Summary: "git fetch works again"}
	}
	// Sent under the lock that decided it, so two passes cannot deliver
	// their transitions in the opposite order (Notify never blocks).
	if ev != nil && c.notifier != nil {
		c.notifier.Notify(*ev)
	}
	c.mu.Unlock()
}

// downCountLocked is how many apps are flagged unreachable on host.
func (c *Controller) downCountLocked(host string) int {
	n := 0
	for _, s := range c.states {
		if s.gitDown && s.gitDownHost == host {
			n++
		}
	}
	return n
}

// repoHost is the host of a repo URL (https://, ssh://, scp-like
// user@host:path); local paths and file:// URLs are "local".
func repoHost(repo string) string {
	if u, err := url.Parse(repo); err == nil && u.Scheme != "" && u.Scheme != "file" && u.Host != "" {
		return u.Hostname()
	}
	if !strings.Contains(repo, "://") {
		if before, _, ok := strings.Cut(repo, ":"); ok && !strings.ContainsAny(before, "/") {
			if _, h, ok := strings.Cut(before, "@"); ok {
				return h
			}
			return before
		}
	}
	return "local"
}
