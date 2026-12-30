package tui

import (
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// Several daemons (client/multi): the snapshot's names are client.Key(daemon,
// name), so two daemons may each have an app "web". These helpers turn a key
// into what the screen shows and into the daemon it belongs to. With one
// daemon nothing changes: keys are the bare names and multi() is false.

// multi reports whether the snapshot comes from several daemons.
func (m Model) multi() bool { return len(m.snap.Daemons) > 1 }

// nested is the sidebar with daemon headers over the host headers: several
// daemons on the Overview screen. A daemon with one host is one row (soleHost). A
// scoped screen lists its rows flat.
func (m Model) nested() bool { return m.multi() && m.screen == "" }

// label is what a key shows as: its name, without the daemon when several
// daemons are attached.
func (m Model) label(key string) string {
	if !m.multi() {
		return key
	}
	_, name := client.Split(key)
	return name
}

// daemonOf is the daemon a key belongs to ("" with one daemon).
func (m Model) daemonOf(key string) string {
	if !m.multi() {
		return ""
	}
	d, _ := client.Split(key)
	return d
}

// scopeOf is the screen a host's rows show on: its daemon when several are
// attached (the top-bar chips are daemons then), else the host itself.
func (m Model) scopeOf(host string) string {
	if m.multi() {
		return m.daemonOf(host)
	}
	return host
}

// hostName is a host key as the Overview shows it, telling apart the hosts of
// several daemons that have the same name: the daemon's name when that is its
// only host, else daemon/host.
func (m Model) hostName(key string) string {
	if m.soleHost(key) {
		return m.daemonOf(key)
	}
	return key
}

// soleHost reports whether several daemons are attached and the one of a host key
// has exactly one host: the sidebar then shows the two as one row.
func (m Model) soleHost(key string) bool {
	if !m.multi() {
		return false
	}
	daemon, n := m.daemonOf(key), 0
	for _, p := range m.snap.Hosts {
		if m.daemonOf(p.Name) == daemon {
			n++
		}
	}
	return n == 1
}

// daemonStatus is the status of the named daemon.
func (m Model) daemonStatus(name string) (client.DaemonStatus, bool) {
	for _, d := range m.snap.Daemons {
		if d.Name == name {
			return d, true
		}
	}
	return client.DaemonStatus{}, false
}

// allDown is whether several daemons are attached and none answered its last
// read: the top bar then shows the backend as disconnected, while the chips
// keep each daemon's state.
func allDown(ds []client.DaemonStatus) bool {
	if len(ds) < 2 {
		return false
	}
	for _, d := range ds {
		if d.State == client.DaemonConnected {
			return false
		}
	}
	return true
}

// daemonDown is whether a daemon did not answer its last read.
func (m Model) daemonDown(name string) bool {
	d, ok := m.daemonStatus(name)
	return ok && d.State != client.DaemonConnected
}

// hostDown is whether a host cannot be reached, or its daemon did not answer its
// last read: what the snapshot says of it is the last state known.
func (m Model) hostDown(p model.HostPill) bool {
	if !m.multi() && m.disconnected {
		return true
	}
	return p.Unreachable || m.daemonDown(m.daemonOf(p.Name))
}

// hostKeyDown is hostDown by the host's key; false for a host that the snapshot
// does not have.
func (m Model) hostKeyDown(host string) bool {
	i := m.hostIndex(host)
	return i >= 0 && m.hostDown(m.snap.Hosts[i])
}

// staleText is how old a daemon's last good snapshot is: " · 2m" for a
// daemon that is down, "" for one that answers or never answered.
func (m Model) staleText(d client.DaemonStatus) string {
	if d.State == client.DaemonConnected || d.Since.IsZero() {
		return ""
	}
	return " " + ago(m.now().Sub(d.Since))
}

// daemonState is a daemon's state as the chips and rows show it: ● when it
// answers, else ○ with the state and how long it has been silent.
func (m Model) daemonState(d client.DaemonStatus) string {
	switch d.State {
	case client.DaemonConnected:
		return "●"
	case client.DaemonReconnecting:
		return "○ reconnecting"
	}
	return "○ unreachable" + m.staleText(d)
}

// daemonChipLabel is a daemon's top-bar chip: name, its transport from 100
// columns on (as the host chips), and its state.
func (m Model) daemonChipLabel(d client.DaemonStatus) string {
	label := d.Name
	if d.Transport != "" && m.width >= 100 {
		label += "·" + d.Transport
	}
	return label + " " + m.daemonState(d)
}

// daemonTag names the daemon a key runs on, for a title or a message: " · lakeside"
// with several daemons, "" with one.
func (m Model) daemonTag(key string) string {
	if d := m.daemonOf(key); d != "" {
		return " · " + d
	}
	return ""
}

// titled is a key as a title shows it: its name, then the daemon it runs on
// with several daemons attached.
func (m Model) titled(key string) string {
	return m.label(key) + m.daemonTag(key)
}
