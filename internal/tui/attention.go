package tui

import (
	"fmt"
	"image/color"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The Overview's first two sections: NEEDS ATTENTION, every problem with its
// reason, and UPDATES, the newer images.

const (
	nameMaxW = 24 // the widest name and host columns of NEEDS ATTENTION

	// On a terminal under tallH, more than updMax updates show as the first updCut.
	updMax, updCut = 8, 5

	unreconciledID = "problem:unreconciled"
)

// Severities of the problems, worst first.
const (
	sevDown = iota
	sevError
	sevDegraded
	sevPending
	sevManual
	sevNote
	sevNone // nothing to list
)

// ovProblem is one item of NEEDS ATTENTION.
type ovProblem struct {
	row         ovRow
	sev         int
	icon        string
	c           color.Color // of the icon, and of the headline when there is something to do
	name, where string
	head        string
	detail      string // styled
	apply       string // added to head on the selected row
}

// oneSpaced is s on one line, each run of white space one space.
func oneSpaced(s string) string { return strings.Join(strings.Fields(s), " ") }

// plural is "1 thing" or "n things".
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// lastKnown says that a silent host's apps are still listed, "" for no apps.
func lastKnown(apps int) string {
	switch apps {
	case 0:
		return ""
	case 1:
		return "1 app, showing its last known state"
	}
	return fmt.Sprintf("%d apps, showing their last known state", apps)
}

// problems are the items of NEEDS ATTENTION, worst first, then in the snapshot's
// order: one per host that is down, whatever its apps say, and one per app, its
// worst.
func (m Model) problems(hosts []ovHost) []ovProblem {
	rl := r(m.opts.Theme)
	st := newOvStyles(rl)
	var out []ovProblem
	add := func(p ovProblem) {
		if m.inScope(p.row.host) {
			out = append(out, p)
		}
	}

	// An attached daemon that does not answer hides every host behind it.
	allSilent := !m.multi() && m.disconnected
	down := map[string]bool{}
	known := map[string]bool{} // the hosts, and the daemons that have one
	if allSilent {
		p := ovProblem{row: ovRow{id: "problem:daemon:"}, sev: sevDown, icon: m.icons.Err, c: rl.Danger, name: "seagull",
			where: "daemon", head: "daemon not answering"}
		if !m.snap.At.IsZero() {
			p.head += ", last reached " + m.timeOrDay(m.snap.At)
		}
		n := 0
		for _, h := range hosts {
			n += len(h.apps)
		}
		p.detail = st.soft.Render(lastKnown(n))
		add(p)
	}
	for _, h := range hosts {
		host := h.pill.Name
		known[host], known[m.daemonOf(host)] = true, true
		if !h.down {
			continue
		}
		down[host] = true
		if allSilent {
			continue
		}
		p := ovProblem{row: ovRow{id: "problem:host:" + host, host: host}, sev: sevDown, icon: m.icons.Err, c: rl.Danger,
			name: m.hostName(host), where: "host", head: "unreachable"}
		detail := lastKnown(len(h.apps))
		if d, ok := m.daemonStatus(m.daemonOf(host)); ok && d.State != client.DaemonConnected {
			p.head = m.silentText(d)
			if detail == "" {
				detail = firstLine(d.Err)
			}
		}
		p.detail = st.soft.Render(detail)
		add(p)
	}
	if m.multi() {
		// A daemon that never answered has sent no host.
		for _, d := range m.snap.Daemons {
			if d.State == client.DaemonConnected || known[d.Name] {
				continue
			}
			add(ovProblem{row: ovRow{id: "problem:daemon:" + d.Name, daemon: d.Name}, sev: sevDown, icon: m.icons.Err, c: rl.Danger,
				name: d.Name, where: "daemon", head: m.silentText(d), detail: st.soft.Render(firstLine(d.Err))})
		}
	}

	for i := range m.snap.Apps {
		a := &m.snap.Apps[i]
		if allSilent || down[a.Host] {
			continue
		}
		if p, ok := m.appProblem(a, rl, st); ok {
			p.row.id, p.row.app, p.row.host = "problem:app:"+a.App, a.App, a.Host
			p.name, p.where = m.label(a.App), a.Host
			if known[a.Host] {
				p.where = m.hostName(a.Host)
			}
			add(p)
		}
	}

	orphans := map[string]int{}
	var order []string
	for _, o := range m.orphans {
		if orphans[o.Host] == 0 {
			order = append(order, o.Host)
		}
		orphans[o.Host]++
	}
	note := ovProblem{sev: sevNote, icon: m.icons.Orphan, c: rl.Dim}
	for _, host := range order {
		p := note
		p.row = ovRow{id: "problem:orphans:" + host, host: host, tab: tabOrphans}
		p.name, p.where, p.head = m.hostName(host), "host", plural(orphans[host], "orphaned resource")
		add(p)
	}
	if m.snap.OrphansIncomplete {
		p := note
		p.row = ovRow{id: "problem:scan", tab: tabOrphans}
		p.name, p.head, p.detail = "orphans", "orphan scan incomplete", st.soft.Render("a host could not be scanned")
		add(p)
	}
	// An app whose first check failed counts as one, and is listed above by its name.
	n := m.snap.Unreconciled
	for i := range m.snap.Apps {
		if a := &m.snap.Apps[i]; !allSilent && !down[a.Host] && a.Sync == model.SyncError && liveUnknown(a) {
			n--
		}
	}
	if n > 0 {
		p := note
		p.row, p.icon = ovRow{id: unreconciledID}, m.icons.Miss
		p.name, p.head = "apps", plural(n, "app")+" not reconciled yet"
		add(p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].sev < out[j].sev })
	return out
}

// firstLine is the first line of s that has text.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return oneSpaced(line)
}

// silentText is the state of a daemon that does not answer, and for how long.
func (m Model) silentText(d client.DaemonStatus) string {
	switch {
	case d.State == client.DaemonReconnecting:
		return "reconnecting"
	case d.Since.IsZero():
		return "unreachable"
	}
	return "unreachable for " + ago(m.now().Sub(d.Since))
}

// appSeverity is the severity of the worst reason why an app needs attention,
// sevNone when there is none. Of a draft or a preview, whose changes are the
// user's own work, neither changes about to be applied nor warnings count.
func (m Model) appSeverity(a *model.AppStatus) int {
	own := m.isDraft(a.App) || m.isPreview(a.App)
	n := countPending(a)
	switch {
	case a.Sync == model.SyncError:
		return sevError
	case a.Health == model.HealthDegraded:
		return sevDegraded
	case n > 0 && (a.Paused || !a.AutoSync): // nothing applies them
		return sevManual
	case n > 0 && !own && !m.busy[a.App] && !a.InFlight:
		return sevPending
	case a.Paused, len(a.Warnings) > 0 && !own:
		return sevNote
	}
	return sevNone
}

// hasProblem reports whether NEEDS ATTENTION lists the app, or its host as down,
// for more than a note: the problems status of the APPS filter. An app whose
// changes are being applied stays until they are, so that its page does not go
// away under the user who pressed s.
func (m Model) hasProblem(a *model.AppStatus) bool {
	pending := countPending(a) > 0 && !m.isDraft(a.App) && !m.isPreview(a.App)
	return m.hostKeyDown(a.Host) || pending || m.appSeverity(a) < sevNote
}

// appProblem is the item of the reason that appSeverity found; false when there is
// none.
func (m Model) appProblem(a *model.AppStatus, rl roles, st ovStyles) (ovProblem, bool) {
	n := countPending(a)
	paused := "" // after the headline of a worse reason
	if a.Paused {
		paused = " · paused"
	}
	waits, it := " waits", "it"
	if n > 1 {
		waits, it = " wait", "them"
	}
	switch sev := m.appSeverity(a); sev {
	case sevError:
		return ovProblem{sev: sev, icon: m.icons.Err, c: rl.Danger, head: m.syncFailed(a) + paused, detail: st.soft.Render(oneSpaced(a.Error))}, true
	case sevDegraded:
		return ovProblem{sev: sev, icon: m.icons.Warn, c: rl.Danger, head: "degraded" + paused, detail: st.soft.Render(brokenContainers(a.Live))}, true
	case sevPending:
		return ovProblem{sev: sev, icon: m.icons.Sync, c: rl.Warn, row: ovRow{tab: tabDiff},
			head: toApply(n), detail: m.pendingText(a.Diff.Items, st)}, true
	case sevManual:
		if a.Paused {
			return ovProblem{sev: sev, icon: m.icons.Pause, c: rl.Wait, row: ovRow{tab: tabDiff},
				head: "paused · " + plural(n, "change") + waits, detail: st.soft.Render("P resumes it")}, true
		}
		p := ovProblem{sev: sev, icon: m.icons.Sync, c: rl.Warn, row: ovRow{tab: tabDiff}, detail: m.pendingText(a.Diff.Items, st)}
		p.head = waitsForYou(n) + " · auto-sync is off"
		if !m.busy[a.App] && !a.InFlight { // s is refused then
			p.apply = ", s applies " + it
		}
		return p, true
	case sevNote:
		if a.Paused {
			return ovProblem{sev: sev, icon: m.icons.Pause, c: rl.Wait, head: "paused", detail: st.soft.Render("P resumes it")}, true
		}
		return ovProblem{sev: sev, icon: m.icons.Warn, c: rl.Wait, head: plural(len(a.Warnings), "warning"),
			detail: st.soft.Render(oneSpaced(a.Warnings[0]))}, true
	}
	return ovProblem{}, false
}

// syncFailed says that an app's last pass failed, and when.
func (m Model) syncFailed(a *model.AppStatus) string {
	head := m.failWord(a)
	if a.LastSync.IsZero() {
		return head
	}
	return head + " " + m.atTimeOrDay(a.LastSync)
}

// failWord names what failed: a check, when the app's newest event is a failed one, else
// a sync. m.events is newest first.
func (m Model) failWord(a *model.AppStatus) string {
	for i := range m.events {
		if ev := &m.events[i]; ev.App == a.App {
			if (ev.Action == "check" || ev.Action == "refresh") && eventSync(ev.Result) == model.SyncError {
				return "check failed"
			}
			break
		}
	}
	return "sync failed"
}

// toApply is the count of the changes that auto-sync applies.
func toApply(n int) string { return plural(n, "change") + " to apply" }

// waitsForYou is the count of the changes that only the user applies.
func waitsForYou(n int) string {
	if n == 1 {
		return "1 change waits for you"
	}
	return plural(n, "change") + " wait for you"
}

// brokenContainers names the containers that do not run, or run unhealthy. One
// that finished is not broken.
func brokenContainers(live []model.Container) string {
	var out []string
	for _, c := range live {
		name := c.Service
		if name == "" {
			name = c.Name
		}
		switch {
		case c.Finished:
		case c.State != "running":
			out = append(out, name+" is "+c.State)
		case c.Health == "unhealthy":
			out = append(out, name+" is running but unhealthy")
		}
	}
	return strings.Join(out, ", ")
}

// pendingText is the first pending change, marked as the Detail tab marks it,
// and how many more there are.
func (m Model) pendingText(items []model.DiffItem, st ovStyles) string {
	it := items[0]
	icon, c := m.opStyle(it.Type)
	target := it.Service
	if target == "" {
		target = it.Container
	}
	text := lipgloss.NewStyle().Foreground(c).Render(oneSpaced(icon+" "+strings.ToLower(string(it.Type)))) +
		st.soft.Render(" "+strings.TrimRight(target+"  "+oneSpaced(it.Reason), " "))
	if n := len(items) - 1; n > 0 {
		text += st.dim.Render(fmt.Sprintf(" · %d more", n))
	}
	return text
}

// titleGap is the blank lines under the titles of NEEDS ATTENTION and UPDATES.
func (m Model) titleGap() int {
	if m.height >= tallH {
		return 1
	}
	return 0
}

// attentionSection is NEEDS ATTENTION. With no item it says how the apps are.
// On a tall terminal an item with a detail is two lines, and a blank line
// separates the items.
func (m Model) attentionSection(hosts []ovHost) ovSection {
	rl := r(m.opts.Theme)
	items := m.problems(hosts)
	s := ovSection{title: "NEEDS ATTENTION", n: len(items), c: rl.Warn, lead: m.titleGap()}
	if len(items) == 0 {
		s.c, s.tail = rl.Dim, 1
		s.draw = func(_ ovSection, st ovStyles, _ string, w int) block {
			return block{w: w, lines: []string{fit(m.allWellLine(hosts, st), w)}}
		}
		return s
	}
	tall := m.height >= tallH
	if tall {
		s.gap = 1
	}
	for _, p := range items {
		p.row.high = 1
		if tall && ansi.StringWidth(p.detail) > 0 {
			p.row.high = 2
		}
		s.rows = append(s.rows, p.row)
	}
	s.draw = func(s ovSection, st ovStyles, sel string, w int) block {
		return attentionBlock(items, s, st, rl, sel, w, tall)
	}
	return s
}

// allWellLine is what NEEDS ATTENTION shows with no item. An app can need
// nothing and yet not be synced and healthy, as while a sync runs.
func (m Model) allWellLine(hosts []ovHost, st ovStyles) string {
	n, well := 0, 0
	for _, h := range hosts {
		for _, a := range h.apps {
			n++
			if a.Sync == model.SyncSynced && a.Health == model.HealthHealthy && !m.busy[a.App] && !a.InFlight {
				well++
			}
		}
	}
	on := " on " + plural(len(hosts), "host")
	switch {
	case n == 0:
		return st.dim.Render("No apps yet")
	case well < n:
		return st.dim.Render(fmt.Sprintf("%d of %s%s synced and healthy", well, plural(n, "app"), on))
	case n == 1:
		return st.ok.Render(m.icons.Check + " 1 app" + on + " is synced and healthy")
	}
	return st.ok.Render(m.icons.Check + " All " + plural(n, "app") + on + " are synced and healthy")
}

// attentionBlock draws the items on the lines of the section's rows: with tall
// the detail is under the headline, else after it.
func attentionBlock(items []ovProblem, s ovSection, st ovStyles, rl roles, sel string, w int, tall bool) block {
	nameW, hostW := 0, 0
	for _, p := range items {
		nameW, hostW = max(nameW, ansi.StringWidth(p.name)), max(hostW, ansi.StringWidth(p.where))
	}
	// A narrow panel keeps room for the reason.
	most := min(nameMaxW, max(8, (w-24)/2))
	nameW, hostW = min(nameW, most), min(hostW, most)
	indent := strings.Repeat(" ", 2+nameW+2+hostW+2)
	picked := lipgloss.NewStyle().Background(rl.Panel)

	out := block{w: w, exact: true}
	for i, p := range items {
		row := s.rows[i]
		out = below(out, row.line-s.bodyLine())
		icon := lipgloss.NewStyle().Foreground(p.c)
		head := icon
		if p.sev == sevNote {
			head = st.soft
		}
		text := head.Render(p.head)
		if p.row.id == sel {
			text = head.Render(p.head + p.apply)
		}
		lines := []string{icon.Render(p.icon) + " " + col(st.bold.Render(p.name), nameW) + "  " + col(st.dim.Render(p.where), hostW) + "  " + text}
		switch {
		case row.high > 1:
			lines = append(lines, indent+p.detail)
		case !tall && ansi.StringWidth(p.detail) > 0:
			lines[0] += st.dim.Render(" · ") + p.detail
		}
		out.hits = append(out.hits, hit{id: "ov:" + p.row.id, x: 0, y: len(out.lines), w: w, h: len(lines)})
		for _, ln := range lines {
			ln = fit(ln, w)
			if p.row.id == sel {
				ln = oneLineBar(w, ln, "", picked).lines[0]
			}
			out.lines = append(out.lines, ln)
		}
	}
	return out
}

// updatesSection is UPDATES, a row per newer image; false when there is none.
func (m Model) updatesSection() (ovSection, bool) {
	type update struct {
		app *model.AppStatus
		u   model.ServiceUpdate
		row ovRow
	}
	var ups []update
	for i := range m.snap.Apps {
		a := &m.snap.Apps[i]
		if !m.inScope(a.Host) {
			continue
		}
		for _, u := range a.Updates {
			ups = append(ups, update{a, u, ovRow{id: "update:" + a.App + ":" + u.Service, app: a.App, host: a.Host}})
		}
	}
	total := len(ups)
	if total == 0 {
		return ovSection{}, false
	}
	s := ovSection{title: "UPDATES", n: total, c: r(m.opts.Theme).Soft, lead: m.titleGap()}
	if total > updMax && m.height < tallH {
		ups, s.tail = ups[:updCut], 1
	}
	for _, u := range ups {
		u.row.high = 1
		s.rows = append(s.rows, u.row)
	}
	s.draw = func(_ ovSection, st ovStyles, sel string, w int) block {
		rows := make([]tableRow, len(ups))
		for i, u := range ups {
			version := u.u.Latest
			if version == "" {
				version = u.u.Major + " (major)"
			}
			image := u.u.Image
			if u.u.Kind != "digest" {
				image = imageName(image) // the versions are in the next column
			}
			host := u.app.Host
			if m.hostIndex(host) >= 0 {
				host = m.hostName(host)
			}
			rows[i] = tableRow{hit: "ov:" + u.row.id, selected: u.row.id == sel, cells: []string{
				st.info.Render(m.icons.ImageUpdate) + " " + st.bold.Render(m.label(u.app.App)), st.dim.Render(host),
				st.soft.Render(image), st.info.Render(strings.TrimLeft(u.u.Current+" → "+version, " "))}}
		}
		most := min(nameMaxW, max(8, (w-24)/2))
		cols := []column{{max: most + 2}, {max: most}, {drop: 1}, {}}
		// The table without its heads and rule.
		out := blockWindow(m.tableBlock(cols, rows, 2, w), tableHead, w, len(rows))
		if s.tail > 0 {
			out.lines = append(out.lines, fit(st.dim.Render(fmt.Sprintf("+%d more", total-len(ups))), w))
		}
		return out
	}
	return s, true
}
