package app

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	stdsync "sync"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// deployed reports whether ev is a sync that LastDeploy counts: it applied changes
// or was asked for by hand, and did not fail. A pass that could not sync (a draft
// with no seal, git unreachable) deployed nothing. The first status after a start
// is recorded as a sync too: seagull's own, with nothing applied.
func deployed(ev model.Event) bool {
	if ev.Action != "sync" || ev.Result != string(model.SyncSynced) && ev.Result != string(model.SyncOutOfSync) {
		return false
	}
	return len(ev.Changes) > 0 || ev.ChangesMore > 0 ||
		ev.By == model.ByRequest && !strings.Contains(ev.Summary, orc.NotAppliedGitDown)
}

// lastDeployIn is LastDeploy as an app's history tells it (newest first), zero when
// it does not. What ran under the name before a draft or a preview was made,
// removed or handed over was another app.
func lastDeployIn(evs []model.Event) time.Time {
	for _, ev := range evs {
		switch ev.Action {
		case "draft-create", "handover", "preview-create", "preview-discard":
			return time.Time{}
		case "discard":
			// The app that took the draft over goes on.
			if !strings.HasPrefix(ev.Summary, discardedOwned) {
				return time.Time{}
			}
		case "preview-expire":
			if ev.Result == "ok" {
				return time.Time{}
			}
		}
		if deployed(ev) {
			return ev.Time
		}
	}
	return time.Time{}
}

// maxEventChanges caps the field changes one event carries.
const maxEventChanges = 50

// capChanges is the applied changes an event keeps, and how many it dropped.
func capChanges(applied []model.EventChange) ([]model.EventChange, int) {
	if len(applied) <= maxEventChanges {
		return applied, 0
	}
	return applied[:maxEventChanges], len(applied) - maxEventChanges
}

// passChanged reports whether a poll pass found something new to record: the
// first status after start, an applied change, a Sync or Health change, a
// different error (recovery included), or a different set of pending changes
// and warnings than the previous pass. An identical repeat records nothing.
func passChanged(prev *model.AppStatus, seen bool, stat *model.AppStatus) bool {
	if !seen || prev == nil || len(stat.Applied) > 0 {
		return true
	}
	if prev.Sync != stat.Sync || prev.Health != stat.Health || errorKey(prev.Error) != errorKey(stat.Error) {
		return true
	}
	return findingsKey(prev) != findingsKey(stat)
}

// Error texts that differ only in per-attempt data (container endpoint ids,
// registry IPs and ports, durations, timestamps) are the same failure. The
// key masks that data; the event keeps the raw text. Of compose's output the
// key has the first line, what failed, and the last, the cause: between them is
// progress, in another order and with other build times at every try. In other
// errors, git's say, the cause may be any line, so all of them count.
var (
	timeRe = stdsync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?|\d{2}:\d{2}:\d{2}(\.\d+)?`)
	})
	durRe = stdsync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`\b\d+(\.\d+)? ?(milliseconds?|seconds?|secs?|ns|µs|us|ms|s|m|h)(\d+(\.\d+)?(ns|µs|us|ms|s|m|h))*\b`)
	})
	ip6Brack = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\[[0-9a-fA-F:.]+\](:\d+)?`) })
	ip4Re    = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`) })
	ip6Re    = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\b(?:[0-9a-fA-F]{1,4}:){2,7}[0-9a-fA-F]{0,4}\b`) })
	hexIDRe  = stdsync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\b[0-9a-fA-F]{12,}\b`) })
)

// errorKey is an error text with its per-attempt data masked; of a failed
// compose command only the first and the last line that are not blank.
func errorKey(s string) string {
	s = strings.TrimSpace(s)
	if first, rest, ok := strings.Cut(s, "\n"); ok && strings.Contains(first, "compose ") { // "apply: compose up: …"
		s = strings.TrimSpace(first) + "\n" + strings.TrimSpace(rest[strings.LastIndexByte(rest, '\n')+1:])
	}
	s = timeRe().ReplaceAllString(s, "<time>")
	s = durRe().ReplaceAllString(s, "<dur>")
	s = ip6Brack().ReplaceAllString(s, "<ip>")
	s = ip4Re().ReplaceAllString(s, "<ip>")
	s = ip6Re().ReplaceAllString(s, "<ip>")
	return hexIDRe().ReplaceAllString(s, "<id>")
}

// findingsKey identifies what a pass found: its pending diff items and its
// warnings, each sorted. Passes with the same key found the same things.
func findingsKey(st *model.AppStatus) string {
	warnings := append([]string(nil), st.Warnings...)
	sort.Strings(warnings)
	return pendingKey(st) + "\x00" + strings.Join(warnings, "\n")
}

// pendingKey is the sorted pending diff items of a pass, as one string.
func pendingKey(st *model.AppStatus) string {
	return orc.PendingKey(st.Diff)
}

// eventSummary renders the one-line history entry for a finished pass. rev is
// the git revision the pass read ("" when unknown). Warnings are appended:
// they are findings, not changes.
func eventSummary(stat *model.AppStatus, rev string) string {
	summary := "no changes"
	pending := 0
	if stat.Diff != nil {
		pending = len(stat.Diff.Items)
	}
	switch applied := len(stat.Applied); {
	case stat.Error != "":
		summary = stat.Error
	case applied > 0:
		summary = fmt.Sprintf("applied %d change(s)", applied)
		if rev != "" {
			summary += " at " + shortRev(rev)
		}
		summary += nameBrief(changeServices(stat.Applied))
		if pending > 0 {
			summary += fmt.Sprintf("; %d pending change(s)", pending) + pendingBrief(stat)
		}
	case pending > 0:
		summary = fmt.Sprintf("%d pending change(s)", pending) + pendingBrief(stat)
	}
	for _, w := range stat.Warnings {
		summary += "; " + w
	}
	return summary
}

// maxBriefNames caps the names a summary lists.
const maxBriefNames = 3

// pendingBrief is nameBrief of the pending changes (pendingNames), so the
// history, the log and a notification say why an app is OutOfSync.
func pendingBrief(stat *model.AppStatus) string {
	return nameBrief(pendingNames(stat))
}

// nameBrief is ": " and the first names, the rest counted ("a, b, c, 2 more"),
// or "" for none.
func nameBrief(names []string) string {
	if len(names) == 0 {
		return ""
	}
	if len(names) > maxBriefNames {
		names = append(names[:maxBriefNames:maxBriefNames], fmt.Sprintf("%d more", len(names)-maxBriefNames))
	}
	return ": " + strings.Join(names, ", ")
}

// changeServices is the unique service names of the changes, sorted.
func changeServices(changes []model.EventChange) []string {
	seen := map[string]bool{}
	var out []string
	for _, ch := range changes {
		if !seen[ch.Service] {
			seen[ch.Service] = true
			out = append(out, ch.Service)
		}
	}
	sort.Strings(out)
	return out
}

// shortRev is the seven-character form of a commit, as git prints it.
func shortRev(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}
