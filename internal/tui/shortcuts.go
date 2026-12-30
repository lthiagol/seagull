package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// shortcut is one key, defined once. The Keys dialog and the palette derive from
// this table, and a key bar hint shows only while its key reaches the entry it names
// (change-gate pattern): a key's behaviour lives in exactly one place.
type shortcut struct {
	id      string               // stable identifier (key bar hints, tests)
	keys    []string             // key names as msg.String() reports them
	desc    string               // what it does, in the Keys dialog: the keys of a group with one text share a line
	title   string               // palette command label ("" = not a palette command)
	group   string               // the Keys dialog's group (keyGroups)
	app     bool                 // it acts on the selected app: listed under it, and for no other one
	in      []focus              // scopes where it is read (nil = all)
	enabled func(Model) bool     // nil = always; a disabled key falls through
	works   func(Model) bool     // false where the key only says why it does nothing; nil = it always works
	appIdle bool                 // off while the selected app is busy (canAct): busyNotice says why
	run     func(*Model) tea.Cmd // nil: handleKey or the Docker view reads the key itself
}

// handles reports whether the shortcut is read in the given focus.
func (s shortcut) handles(f focus) bool {
	if s.in == nil {
		return true
	}
	for _, x := range s.in {
		if x == f {
			return true
		}
	}
	return false
}

// screenArrows: ←/→ cycle the screens from APPS and the Overview, and from any
// panel on a narrow screen (where the panel shown follows focus).
func screenArrows(m Model) bool {
	return m.focus == focusSidebar || m.narrow() || m.overviewFocused()
}

// sidebarBeside: a narrow screen shows one panel at a time, so APPS has no width to set.
func sidebarBeside(m Model) bool { return !m.narrow() }

// prioAlways marks footer hints that are never dropped to fit the width.
const prioAlways = 100

// The groups of the Keys dialog.
const (
	groupMove    = "MOVE"
	groupFind    = "FIND"
	groupApp     = "THIS APP"
	groupPage    = "ON ITS PAGE"
	groupNew     = "NEW"
	groupDraft   = "DRAFT OR PREVIEW"
	groupDocker  = "DOCKER VIEW"
	groupSeagull = "SEAGULL"
	groupScreen  = "SCREEN"
)

// The texts of the lines that several entries share.
const (
	descMove   = "up and down"
	descOpen   = "open the selected row"
	descPanel  = "next panel"
	descPage   = "a page up or down"
	descEnds   = "first, last line"
	descHost   = "previous, next host"
	descFold   = "fold, unfold a host"
	descFind   = "filter apps, search a file"
	descMatch  = "next, previous match"
	descFollow = "follow the log"
	descBelow  = "height of the panels below"
	descAuto   = "auto-sync on or off"
)

// does turns what a key does now, "" for nothing, into a test.
func does(what func(Model) string) func(Model) bool {
	return func(m Model) bool { return what(m) != "" }
}

// inDock reports whether the Docker view reads the keys (handleDockerKey).
func inDock(m Model) bool { return m.docker && m.focus != focusEvents }

// keymap is the full keyboard, in the order of the Keys dialog.
var keymap = []shortcut{
	{keys: []string{"up", "k"}, id: "events-up", group: groupMove, desc: descMove, in: []focus{focusEvents}, run: func(m *Model) tea.Cmd { m.moveEventsBy(-1); return nil }},
	{keys: []string{"up", "k"}, id: "move-up", group: groupMove, desc: descMove,
		works: does(Model.moveDoes),
		in:    []focus{focusSidebar, focusMain, focusActivity, focusLogs, focusFacts, focusImage},
		run:   func(m *Model) tea.Cmd { m.move(-1); return nil }},
	{keys: []string{"down", "j"}, id: "events-down", group: groupMove, desc: descMove, in: []focus{focusEvents}, run: func(m *Model) tea.Cmd { m.moveEventsBy(1); return nil }},
	{keys: []string{"down", "j"}, id: "move", group: groupMove, desc: descMove,
		works: does(Model.moveDoes), in: []focus{focusSidebar, focusMain, focusActivity, focusLogs, focusFacts, focusImage},
		run: func(m *Model) tea.Cmd { m.move(1); return nil }},
	{keys: []string{"enter"}, id: "open", group: groupMove, desc: descOpen,
		works: does(Model.enterDoes),
		run:   func(m *Model) tea.Cmd { return m.openSelection() }},
	{keys: []string{"esc"}, id: "back", group: groupMove, desc: "back", enabled: does(Model.escDoes)},
	{keys: []string{"tab"}, id: "focus", group: groupMove, desc: descPanel,
		run: func(m *Model) tea.Cmd { m.focus = m.cycleFocus(1); return nil }},
	{keys: []string{"shift+tab"}, id: "focus", group: groupMove, desc: descPanel,
		run: func(m *Model) tea.Cmd { m.focus = m.cycleFocus(-1); return nil }},
	{keys: []string{"left"}, id: "screen-prev", group: groupMove, desc: descHost,
		enabled: screenArrows,
		run:     func(m *Model) tea.Cmd { m.leaveOverviewRow(); m.cycleScreen(-1); return nil }},
	{keys: []string{"right"}, id: "screen-next", group: groupMove, desc: descHost,
		enabled: screenArrows,
		run:     func(m *Model) tea.Cmd { m.leaveOverviewRow(); m.cycleScreen(1); return nil }},
	{keys: []string{"0"}, id: "overview", group: groupMove, desc: "overview", title: "Go to the Overview",
		run: func(m *Model) tea.Cmd { m.setScreen(""); m.dash = true; return nil }},
	// d switches the screen between Apps and the Docker view (docker.go).
	{keys: []string{"d"}, id: "view-docker", group: groupMove, desc: "Docker page and back", title: "Switch between Apps and Docker",
		run: func(m *Model) tea.Cmd { return m.toggleDocker() }},
	{keys: []string{"pgup"}, id: "page-up", group: groupMove, desc: descPage,
		run: func(m *Model) tea.Cmd { m.page(-1); return nil }},
	{keys: []string{"pgdown"}, id: "page-down", group: groupMove, desc: descPage,
		run: func(m *Model) tea.Cmd { m.page(1); return nil }},
	{keys: []string{"g"}, id: "compose-top", group: groupMove, desc: descEnds,
		in: []focus{focusMain}, enabled: composeTab,
		run: func(m *Model) tea.Cmd { m.moveCompose(0); return nil }},
	{keys: []string{"g"}, id: "events-oldest", group: groupMove, desc: descEnds,
		in: []focus{focusEvents}, run: func(m *Model) tea.Cmd { m.eventsTop(); return nil }},
	{keys: []string{"G"}, id: "logs-newest", group: groupMove, desc: descEnds,
		// EVENTS has its own G.
		enabled: func(m Model) bool { return logKeys(m) && m.focus != focusEvents },
		run:     func(m *Model) tea.Cmd { return m.followLogs() }},
	{keys: []string{"G"}, id: "compose-end", group: groupMove, desc: descEnds,
		in: []focus{focusMain}, enabled: composeTab,
		run: func(m *Model) tea.Cmd { m.moveCompose(len(m.composeText()) - 1); return nil }},
	{keys: []string{"G"}, id: "events-newest", group: groupMove, desc: descEnds,
		in: []focus{focusEvents}, run: func(m *Model) tea.Cmd { m.eventsEnd(); return nil }},
	{keys: []string{"h"}, id: "collapse", group: groupMove, desc: descFold,
		enabled: func(m Model) bool { return m.hostRow() != nil },
		run:     func(m *Model) tea.Cmd { m.setCollapsed(true); return nil }},
	{keys: []string{"l"}, id: "expand", group: groupMove, desc: descFold,
		enabled: func(m Model) bool { return m.hostRow() != nil },
		run:     func(m *Model) tea.Cmd { m.setCollapsed(false); return nil }},
	{keys: []string{"ctrl+p", ":"}, id: "palette", group: groupFind, desc: "go to an app or run a command",
		run: func(m *Model) tea.Cmd { m.openPalette(); return nil }},
	{keys: []string{"/"}, id: "logs-search", group: groupFind, desc: descFind,
		enabled: logKeys,
		run:     func(m *Model) tea.Cmd { m.startLogSearch(); return nil }},
	{keys: []string{"/"}, id: "compose-search", group: groupFind, desc: descFind,
		in: []focus{focusMain}, enabled: inCompose,
		run: func(m *Model) tea.Cmd { m.startComposeSearch(); return nil }},
	{keys: []string{"/"}, id: "filter", group: groupFind, desc: descFind, title: "Filter apps",
		enabled: func(m Model) bool { return !(inCompose(m) && m.focus == focusMain) },
		run: func(m *Model) tea.Cmd {
			m.filter.Focus()
			return nil
		}},
	{keys: []string{"n"}, id: "logs-next", group: groupFind, desc: descMatch,
		enabled: func(m Model) bool { return logKeys(m) && m.ctrQuery != "" },
		run:     func(m *Model) tea.Cmd { m.searchLogs(1, false); return nil }},
	{keys: []string{"n"}, id: "compose-next", group: groupFind, desc: descMatch,
		in: []focus{focusMain}, enabled: func(m Model) bool { return inCompose(m) && m.cmpQuery != "" },
		run: func(m *Model) tea.Cmd { m.searchCompose(1, false); return nil }},
	{keys: []string{"N"}, id: "logs-prev", group: groupFind, desc: descMatch,
		enabled: func(m Model) bool { return logKeys(m) && m.ctrQuery != "" },
		run:     func(m *Model) tea.Cmd { m.searchLogs(-1, false); return nil }},
	{keys: []string{"N"}, id: "compose-prev", group: groupFind, desc: descMatch,
		in: []focus{focusMain}, enabled: func(m Model) bool { return inCompose(m) && m.cmpQuery != "" },
		run: func(m *Model) tea.Cmd { m.searchCompose(-1, false); return nil }},
	{keys: []string{"f"}, id: "status-filter", group: groupFind, desc: "only problems, updates, paused", title: "Show problems, updates or paused",
		run: func(m *Model) tea.Cmd { m.cycleStatus(1); return nil }},
	{keys: []string{"1"}, id: "tab-detail", group: groupPage, desc: "the top of the page", app: true, run: func(m *Model) tea.Cmd { m.tabKey(tabDetail); return nil }},
	{keys: []string{"2"}, id: "tab-activity", group: groupPage, desc: "activity", title: "Show its activity", app: true, run: func(m *Model) tea.Cmd { m.tabKey(tabActivity); return nil }},
	{keys: []string{"3"}, id: "tab-diff", group: groupPage, desc: "pending changes", title: "Show its pending changes", app: true, run: func(m *Model) tea.Cmd { m.tabKey(tabDiff); return nil }},
	{keys: []string{"4"}, id: "tab-host", group: groupPage, desc: "its host", run: func(m *Model) tea.Cmd { m.tabKey(tabHost); return nil }},
	// 5 is the app's log where an app is open; the list of every operation is no app's.
	// The container's page is that log already.
	{keys: []string{"5"}, id: "tab-logs", group: groupPage, desc: "log", title: "Show its log", app: true,
		enabled: func(m Model) bool {
			if m.hostShown() && m.focus != focusSidebar {
				return m.hostTabApp() != ""
			}
			return appOpen(m)
		},
		run: func(m *Model) tea.Cmd {
			if m.hostShown() {
				m.tabKey(tabLogs)
				return nil
			}
			if inContainer(*m) {
				m.focus = focusMain
				return nil
			}
			m.showTab(tabLogs)
			return nil
		}},
	{keys: []string{"6"}, id: "tab-compose", group: groupPage, desc: "compose file", title: "Show its compose file", app: true, run: func(m *Model) tea.Cmd { m.tabKey(tabCompose); return nil }},
	{keys: []string{"v"}, id: "compose-raw", group: groupPage, desc: "rendered or raw file", title: "Switch rendered or raw file", app: true,
		in: []focus{focusMain}, enabled: inCompose,
		run: func(m *Model) tea.Cmd { m.toggleComposeRaw(); return nil }},
	{keys: []string{"L"}, id: "logs-follow", group: groupPage, desc: descFollow,
		enabled: func(m Model) bool { return m.logsFocused() || logKeys(m) },
		run:     func(m *Model) tea.Cmd { return m.toggleLogs() }},
	{keys: []string{"s"}, id: "sync", group: groupApp, desc: "sync: apply the changes", title: "Sync: apply the changes", app: true,
		works:   does(unlessPaused("sync")),
		appIdle: true,
		enabled: func(m Model) bool { return m.canAct() },
		run:     func(m *Model) tea.Cmd { return m.syncSelected(true) }},
	{keys: []string{"r"}, id: "refresh", group: groupApp, desc: "check it now", title: "Check it now", app: true,
		works:   does(unlessPaused("refresh")),
		appIdle: true,
		enabled: func(m Model) bool { return m.canAct() },
		run:     func(m *Model) tea.Cmd { return m.syncSelected(false) }},
	{keys: []string{"a"}, id: "actions", group: groupApp, desc: "restart, stop, pause …", title: "Restart, stop or pause …", app: true,
		appIdle: true,
		enabled: func(m Model) bool { return m.canAct() },
		run:     func(m *Model) tea.Cmd { m.openActions(); return nil }},
	{keys: []string{"P"}, id: "pause", group: groupApp, desc: "hold or resume reconciling", title: "Pause or resume reconciling", app: true,
		appIdle: true,
		enabled: func(m Model) bool { return m.canAct() },
		run:     func(m *Model) tea.Cmd { return m.togglePause() }},
	{keys: []string{"U"}, id: "updates", group: groupSeagull, desc: "check for newer images", title: "Check for newer images",
		run: func(m *Model) tea.Cmd { return m.checkUpdates() }},
	{keys: []string{"o"}, id: "orphans", group: groupSeagull, desc: "scan for orphans", title: "Scan for orphans",
		run: func(m *Model) tea.Cmd { return m.openOrphans() }},
	{keys: []string{"5"}, id: "tab-ops", group: groupSeagull, desc: "all operations (no app open)", title: "Show all operations",
		run: func(m *Model) tea.Cmd { m.openOps(); return nil }},
	{keys: []string{"x"}, id: "toast-dismiss", group: groupSeagull, desc: "close the message",
		enabled: func(m Model) bool { return len(m.toasts) > 0 },
		run:     func(m *Model) tea.Cmd { m.dismissTop(); return nil }},
	// Draft keys act on the selected draft (drafts.go); they come before the
	// narrow-screen e below, which only applies with no draft selected.
	{keys: []string{"n"}, id: "draft-new", group: groupNew, desc: "new draft", title: "Start a new draft",
		in:  []focus{focusSidebar},
		run: func(m *Model) tea.Cmd { m.openDraftNew(); return nil }},
	{keys: []string{"F"}, id: "draft-from-app", group: groupNew, desc: "draft a copy of this app", title: "Draft a copy of this app", app: true,
		in: []focus{focusSidebar, focusMain}, enabled: inAppOnly,
		run: func(m *Model) tea.Cmd { m.openDraftFromApp(); return nil }},
	{keys: []string{"W"}, id: "preview-new", group: groupNew, desc: "preview a branch", title: "Preview a branch of this app", app: true,
		in: []focus{focusSidebar, focusMain}, enabled: inAppOnly,
		run: func(m *Model) tea.Cmd { m.openPreviewNew(); return nil }},
	{keys: []string{"E"}, id: "preview-expiry", group: groupDraft, desc: "change when it expires", title: "Change when it expires", app: true,
		in: []focus{focusSidebar, focusMain}, enabled: inPreview,
		run: func(m *Model) tea.Cmd { m.openPreviewExpiry(); return nil }},
	{keys: []string{"e"}, id: "draft-edit", group: groupDraft, desc: "edit a file", title: "Edit a file", app: true,
		works: does(draftDoes("edit", false)),
		in:    []focus{focusSidebar, focusMain}, enabled: inDraft,
		run: func(m *Model) tea.Cmd { return m.draftPickEdit() }},
	{keys: []string{"S"}, id: "draft-seal", group: groupDraft, desc: "seal: keep a version", title: "Seal: keep a version", app: true,
		works: does(draftDoes("seal", false)),
		in:    []focus{focusSidebar, focusMain}, enabled: inDraft,
		run: func(m *Model) tea.Cmd { return m.draftSealStart() }},
	{keys: []string{"B"}, id: "draft-publish", group: groupDraft, desc: "publish to a repo", title: "Publish to a repo", app: true,
		works: does(draftDoes("publish", true)),
		in:    []focus{focusSidebar, focusMain}, enabled: inDraft,
		run: func(m *Model) tea.Cmd { m.draftPublishStart(); return nil }},
	// A is on a draft or a config app's own row; a preview's row gets a message.
	// Only a draft's key bar lists it: elsewhere it is a rare toggle.
	{keys: []string{"A"}, id: "draft-autosync", group: groupApp, desc: descAuto, title: "Turn auto-sync on or off", app: true,
		works: does(draftDoes("auto-sync", false)),
		in:    []focus{focusSidebar, focusMain}, enabled: inDraft,
		run: func(m *Model) tea.Cmd { return m.autoSyncStart() }},
	{keys: []string{"A"}, id: "autosync", group: groupApp, desc: descAuto, title: "Turn auto-sync on or off", app: true,
		works: inAppOnly,
		in:    []focus{focusSidebar, focusMain}, enabled: func(m Model) bool { return onAppRow(m) && !inDraft(m) },
		run: func(m *Model) tea.Cmd { return m.autoSyncStart() }},
	// i shows and saves the git interval (intervalmodal.go).
	{keys: []string{"i"}, id: "git-interval", group: groupApp, desc: "git interval", title: "Git interval", app: true,
		works: inAppOnly,
		in:    []focus{focusSidebar, focusMain}, enabled: onAppRow,
		run: func(m *Model) tea.Cmd { m.openGitInterval(); return nil }},
	{keys: []string{"R"}, id: "draft-rollback", group: groupDraft, desc: "go back to a seal", title: "Go back to a seal", app: true,
		works: does(draftDoes("roll back", true)),
		in:    []focus{focusSidebar, focusMain}, enabled: inDraft,
		run: func(m *Model) tea.Cmd { m.draftRollbackStart(); return nil }},
	{keys: []string{"D"}, id: "draft-discard", group: groupDraft, desc: "discard", title: "Discard", app: true,
		in: []focus{focusSidebar, focusMain}, enabled: func(m Model) bool { return inDraft(m) || inPreview(m) },
		run: func(m *Model) tea.Cmd {
			if inPreview(*m) {
				m.openPreviewDiscard()
			} else {
				m.draftDiscardStart()
			}
			return nil
		}},
	// App keys: I checks and adds a config app (appmodal.go); X removes one.
	{keys: []string{"I"}, id: "app-add", group: groupNew, desc: "add an app from a repo", title: "Add an app from a repo",
		in:  []focus{focusSidebar, focusMain},
		run: func(m *Model) tea.Cmd { m.openAddApp(); return nil }},
	{keys: []string{"X"}, id: "app-remove", group: groupApp, desc: "remove from seagull", title: "Remove from seagull", app: true,
		works:   inAppOnly,
		in:      []focus{focusSidebar, focusMain},
		enabled: onAppRow,
		run:     func(m *Model) tea.Cmd { m.openRemoveApp(); return nil }},
	// C lists git credentials and adds, replaces or removes one (credmodal.go).
	{keys: []string{"C"}, id: "creds", group: groupSeagull, desc: "git credentials", title: "Git credentials",
		run: func(m *Model) tea.Cmd { return m.openCreds() }},
	// , is the setup checklist: what a new install still needs (setupmodal.go).
	{keys: []string{","}, id: "setup", group: groupSeagull, desc: "setup checklist", title: "Setup checklist",
		run: func(m *Model) tea.Cmd { return m.openSetup() }},
	{keys: []string{"e"}, id: "narrow-events", group: groupMove, desc: "events, on a narrow screen",
		enabled: func(m Model) bool { return m.narrow() },
		run:     func(m *Model) tea.Cmd { m.toggleEvents(); return nil }},
	{keys: []string{"-"}, id: "events-shorter", group: groupScreen, desc: descBelow, title: "Make the panels below shorter",
		enabled: Model.heightKeys,
		run:     func(m *Model) tea.Cmd { m.stepEventsHeight(-1); return nil }},
	{keys: []string{"+"}, id: "events-taller", group: groupScreen, desc: descBelow, title: "Make the panels below taller",
		enabled: Model.heightKeys,
		run:     func(m *Model) tea.Cmd { m.stepEventsHeight(1); return nil }},
	{keys: []string{"["}, id: "sidebar-narrower", group: groupScreen, desc: "sidebar width", title: "Make the sidebar narrower",
		enabled: sidebarBeside,
		run:     func(m *Model) tea.Cmd { m.stepSidebar(-1); return nil }},
	{keys: []string{"]"}, id: "sidebar-wider", group: groupScreen, desc: "sidebar width", title: "Make the sidebar wider",
		enabled: sidebarBeside,
		run:     func(m *Model) tea.Cmd { m.stepSidebar(1); return nil }},
	{keys: []string{"m"}, id: "mouse", group: groupScreen, desc: "mouse on or off", title: "Turn the mouse on or off",
		enabled: nil,
		run:     func(m *Model) tea.Cmd { m.toggleMouse(); return nil }},
	{keys: []string{"T"}, id: "theme", group: groupScreen, desc: "next colour theme", title: "Switch to the next theme",
		run: func(m *Model) tea.Cmd { m.cycleTheme(); return nil }},
	{keys: []string{"?"}, id: "keymap", group: groupScreen, desc: "this list", title: "Show the keys",
		run: func(m *Model) tea.Cmd { m.openKeys(); return nil }},
	{keys: []string{"q", "ctrl+c"}, id: "quit", group: groupScreen, desc: "quit", title: "Quit",
		run: func(m *Model) tea.Cmd { return tea.Quit }},
	// The Docker view reads these before the table (handleDockerKey).
	{keys: []string{"up", "k", "down", "j"}, id: "dock-move", group: groupMove, desc: descMove, enabled: inDock, works: does(Model.dockMoveDoes)},
	{keys: []string{"enter"}, id: "dock-open", group: groupMove, desc: descOpen, enabled: inDock, works: does(Model.dockEnterDoes)},
	{keys: []string{"pgup", "pgdown"}, id: "dock-page", group: groupMove, desc: descPage, enabled: inDock},
	{keys: []string{"g", "G"}, id: "dock-ends", group: groupMove, desc: descEnds, enabled: inDock},
	{keys: []string{"left", "h", "right", "l"}, id: "dock-kind", group: groupDocker, desc: "previous, next kind", enabled: inDock},
	{keys: []string{"f"}, id: "dock-hide", group: groupDocker, desc: "hide what seagull runs", enabled: inDock},
	{keys: []string{"/"}, id: "dock-search", group: groupDocker, desc: "search", enabled: inDock},
	{keys: []string{"L"}, id: "dock-follow", group: groupDocker, desc: descFollow, enabled: inDock, works: does(Model.dockFollowDoes)},
}

// barRoomy is the least width of a key bar that has room for most of its keys.
const barRoomy = 100

// footerHint is one footer entry: the key, its short label and priority.
type footerHint struct {
	key, label string
	prio       int
	hit        string // the hint's hit id, "" for none
}

// barHint is one entry of the key bar or of a pane's keys.
type barHint struct {
	key, label string
	press      string             // the key pressed, as msg.String() reports it
	id         string             // the shortcut press must reach ("" = handleKey or the Docker view reads it)
	does       func(Model) string // the label now, "" while the key does nothing; nil = label
	here       bool               // it acts on the pane with the focus, so only that pane lists it
}

// Hints that several pages share. e is the narrow screen's: elsewhere the key
// is another shortcut's, or none's, so the hint does not show.
var (
	hintMove    = barHint{key: "j/k", press: "j", id: "move", does: Model.moveDoes, here: true}
	hintNarrowE = barHint{key: "e", label: "events", press: "e", id: "narrow-events"}
	hintScreens = barHint{key: "←/→", press: "left", id: "screen-prev", does: func(m Model) string {
		if len(m.screenIDs()) < 2 {
			return ""
		}
		return "screen"
	}}
	hintEnter   = barHint{key: "enter", press: "enter", id: "open", does: Model.enterDoes, here: true}
	hintFilter  = barHint{key: "/", label: "filter", press: "/", id: "filter"}
	hintSync    = barHint{key: "s", press: "s", id: "sync", does: unlessPaused("sync")}
	hintRefresh = barHint{key: "r", press: "r", id: "refresh", does: unlessPaused("refresh")}
	hintResume  = barHint{key: "P", press: "P", id: "pause", does: func(m Model) string {
		if !m.isPaused(m.actionable()) {
			return ""
		}
		return "resume"
	}}
	hintActions = barHint{key: "a", label: "actions", press: "a", id: "actions"}
	hintMatch   = barHint{key: "n/N", press: "n", id: "compose-next", does: func(m Model) string {
		if len(m.composeMatches()) == 0 {
			return ""
		}
		return "match"
	}}
	hintFollow = barHint{key: "L", press: "L", id: "logs-follow", does: func(m Model) string {
		switch {
		case !m.logRead() || !m.ctrLoaded:
			return ""
		case m.logFollow:
			return "pause"
		}
		return "follow"
	}}
	// The log of the container's page, whatever pane has the focus.
	hintNewest = barHint{key: "G", press: "G", id: "logs-newest", does: func(m Model) string {
		if m.logFollow || !m.logRead() || m.focus == focusEvents {
			return ""
		}
		return "newest"
	}}
	hintSearch = barHint{key: "/", press: "/", id: "logs-search", does: func(m Model) string {
		if len(m.ctrLogs) == 0 || !m.logRead() {
			return ""
		}
		return "search"
	}}
	hintFound = barHint{key: "n/N", press: "n", id: "logs-next", does: func(m Model) string {
		if len(m.logMatches()) == 0 || !m.logRead() {
			return ""
		}
		return "match"
	}}
	hintDiscard = barHint{key: "D", label: "discard", press: "D", id: "draft-discard"}
	hintPalette = barHint{key: "^p", label: "palette", press: "ctrl+p", id: "palette"}
	hintAllKeys = barHint{key: "?", label: "all keys", press: "?", id: "keymap"}
)

// The key bar has the keys that act on the whole screen, in the order drawn; the keys of a
// pane are on its own border (paneHints). When it is too long the last go first; esc and ?
// stay (labelled).
var (
	barFilter = []barHint{
		{key: "enter", label: "keep the filter", press: "enter"},
		{key: "esc", label: "clear it", press: "esc"},
	}
	barSearch = []barHint{
		{key: "enter", label: "keep the search", press: "enter"},
		{key: "esc", label: "clear it", press: "esc"},
	}
	barGlobal = []barHint{
		{key: "tab", press: "tab", id: "focus", does: func(m Model) string {
			if m.cycleFocus(1) == m.focus {
				return ""
			}
			return "pane"
		}},
		hintNarrowE, hintScreens,
		{key: "d", press: "d", id: "view-docker", does: func(m Model) string {
			if m.docker {
				return "apps"
			}
			return "docker"
		}},
		{key: "esc", press: "esc", does: func(m Model) string {
			does := m.escDoes()
			if m.focus == focusEvents && !m.docker && !m.narrow() && does != "clear filter" {
				return "" // EVENTS is beside the page: tab leaves it
			}
			return does
		}},
		hintPalette, hintAllKeys,
		{key: "q", label: "quit", press: "q", id: "quit"},
	}
)

// barPage is the key bar now. The text prompts come first, as they do in handleKey: they
// take every key.
func (m Model) barPage() []barHint {
	switch {
	case m.filter.Focused():
		return barFilter
	case m.typingSearch():
		return barSearch
	}
	return barGlobal
}

// The keys of each pane, in the order drawn. When its border is too short the last go first.
var (
	paneApps = []barHint{ // the narrowest: j/k are easily guessed, so they go first
		hintEnter, hintFilter,
		{key: "f", label: "status", press: "f", id: "status-filter"},
		hintMove,
	}
	paneEvents = []barHint{
		{key: "j/k", press: "j", id: "events-down", does: Model.moveDoes, here: true},
		hintEnter,
		{key: "G", press: "G", id: "events-newest", here: true, does: func(m Model) string {
			if !m.evPaused && m.evCursor >= len(m.visibleEvents())-1 {
				return ""
			}
			return "newest"
		}},
	}
	paneRows = []barHint{hintMove, hintEnter}
	paneLog  = []barHint{hintMove, hintFollow, hintNewest, hintSearch, hintFound}
	// The Docker view reads its keys itself, but not from EVENTS.
	paneDockTable = []barHint{
		{key: "j/k", press: "j", does: Model.dockMoveDoes, here: true},
		{key: "enter", press: "enter", does: Model.dockEnterDoes, here: true},
		{key: "←/→", label: "kind", press: "left"},
		{key: "f", press: "f", does: func(m Model) string {
			if m.dock.hide {
				return "show all"
			}
			return "filter"
		}},
		{key: "/", label: "search", press: "/"},
		{key: "L", press: "L", does: Model.dockFollowDoes, here: true},
	}
	paneDock = []barHint{
		{key: "j/k", press: "j", does: Model.dockMoveDoes, here: true},
		{key: "L", press: "L", does: Model.dockFollowDoes, here: true},
	}
	paneAppKeys  = []barHint{hintSync, hintResume, hintRefresh, hintActions}
	paneApp      = slices.Concat(paneRows, []barHint{hintMatch}, paneAppKeys)
	paneAppLog   = slices.Concat([]barHint{hintMove, hintFollow}, paneAppKeys)
	paneOverview = slices.Concat(paneRows, paneAppKeys, []barHint{{key: "o", label: "orphans", press: "o", id: "orphans"}})
	paneHost     = slices.Concat(paneRows, paneAppKeys, []barHint{{key: "o", label: "scan orphans", press: "o", id: "orphans"}})
	paneCompose  = slices.Concat([]barHint{hintMove,
		{key: "v", press: "v", id: "compose-raw", does: withApp("raw")},
		{key: "/", press: "/", id: "compose-search", does: withApp("search")},
		hintMatch}, paneAppKeys)
	paneDraft = []barHint{
		{key: "e", press: "e", id: "draft-edit", does: draftDoes("edit", false)},
		{key: "S", press: "S", id: "draft-seal", does: draftDoes("seal", false)},
		{key: "s", press: "s", id: "sync", does: func(m Model) string {
			if m.isPaused(m.actionable()) {
				return ""
			}
			return draftDoes("sync", true)(m)
		}},
		hintResume,
		{key: "R", press: "R", id: "draft-rollback", does: draftDoes("roll back", true)},
		{key: "B", press: "B", id: "draft-publish", does: draftDoes("publish", true)},
		{key: "A", press: "A", id: "draft-autosync", does: draftDoes("auto-sync", false)},
		hintDiscard,
	}
	panePreview = []barHint{
		hintSync, hintResume, hintRefresh,
		{key: "E", label: "expiry", press: "E", id: "preview-expiry"},
		hintDiscard,
	}
)

// paneHints are the keys of the pane that f focuses: those of its page for main.
func (m Model) paneHints(f focus) []barHint {
	switch {
	case m.filter.Focused() || m.typingSearch():
		return nil // the prompt takes every key
	case f == focusEvents:
		return paneEvents
	case m.docker && !inDock(m):
		return nil
	case m.docker && f == focusMain:
		return paneDockTable
	case m.docker && f != focusSidebar:
		return paneDock
	case f == focusSidebar:
		return paneApps
	case f == focusLogs:
		return paneLog
	case f != focusMain:
		return paneRows
	case m.dashboardShown():
		return paneOverview
	case m.hostShown():
		return paneHost
	case inContainer(m):
		return paneLog
	case m.tab == tabLogs:
		return paneAppLog
	case composeTab(m):
		return paneCompose
	case inDraft(m):
		return paneDraft
	case inPreview(m):
		return panePreview
	}
	return paneApp
}

// paneKeys are the keys of a pane w cells wide that do something now, as its bottom border
// shows them.
func (m Model) paneKeys(f focus, w int) string {
	rl := r(m.opts.Theme)
	return hintLine(rl, fitHints(rl, m.labelled(m.paneHints(f), f), w-6, paneGap), paneGap)
}

// reaches reports whether pressing h's key runs the shortcut h stands for.
func (m Model) reaches(h barHint) bool {
	if h.id == "" {
		return true
	}
	s := m.shortcutFor(h.press)
	return s != nil && s.id == h.id && (!m.docker || m.dockKeyRuns(s.id))
}

// footerHints are the key bar's hints whose keys do something now.
func (m Model) footerHints() []footerHint { return m.labelled(m.barPage(), m.focus) }

// labelled are those of page whose keys do something now, on the pane that f focuses.
func (m Model) labelled(page []barHint, f focus) []footerHint {
	var out []footerHint
	for i, h := range page {
		if h.here && f != m.focus {
			continue
		}
		label := h.label
		if h.does != nil {
			label = h.does(m)
		}
		if label == "" || !m.reaches(h) {
			continue
		}
		prio := len(page) - i
		hint := footerHint{key: h.key, label: label, prio: prio}
		switch {
		case h.id == "palette":
			hint.hit = "bar:palette"
			if m.width < barRoomy {
				hint.prio = prioAlways - 1 // the way to the commands whose keys have no room
			}
			if m.narrow() {
				hint.label = "run"
			}
		case h.press == "?":
			hint.prio, hint.hit = prioAlways, "bar:keys"
		case h.press == "esc":
			hint.prio = prioAlways
		}
		out = append(out, hint)
	}
	return out
}

// unlessPaused labels a key that is refused while the selected app is paused.
func unlessPaused(label string) func(Model) string {
	return func(m Model) string {
		if m.isPaused(m.actionable()) {
			return ""
		}
		return label
	}
}

// withApp labels a key of the compose file, which needs an app.
func withApp(label string) func(Model) string {
	return func(m Model) string {
		if m.currentApp() == nil {
			return ""
		}
		return label
	}
}

// draftDoes labels a key that changes the selected draft: it is refused once
// an app owns the draft, and without a seal when it needs one (sealed).
func draftDoes(label string, sealed bool) func(Model) string {
	return func(m Model) string {
		if info, ok := m.draftInfo(m.selectedDraft()); !ok || info.HandedOver || sealed && info.Seals == 0 {
			return ""
		}
		return label
	}
}

// moveDoes is what j/k do now, in the order of move: "" with nothing to move
// to, "scroll" in a log and in the boxes of a container's page.
func (m Model) moveDoes() string {
	n := len(m.sidebarRows())
	if m.focus == focusSidebar && m.cursor < 0 && n > 0 {
		return "move" // to a row, from none
	}
	if m.logsFocused() {
		return m.logsMoveDoes()
	}
	if m.boxFocused() {
		return "scroll" // focusShown: only one that has more than it shows
	}
	if m.activityFocused() {
		n = len(m.activityRows())
	} else if m.focus == focusEvents {
		n = len(m.visibleEvents())
	} else if m.focus == focusMain {
		st := m.currentApp()
		switch {
		case m.dashboardShown():
			rows := m.overviewRows()
			if n = len(rows); n > 0 && m.overviewIndex(rows) < 0 {
				return "move" // to a row, from none
			}
		case m.tab == tabOrphans:
			return "" // it moves the APPS cursor, which is not on show
		case composeTab(m):
			n = len(m.composeText())
		case m.hostShown():
			p := m.currentPage()
			if n = len(p.rows); n > 0 && m.pageCursor(p.ids(), m.pageOwner()) < 0 {
				return "move"
			}
			if n < 2 && p.body.len() > m.bodyRows(m.middleHeight()) {
				return "scroll"
			}
		case m.pageShown():
			if n = len(m.pageRowIDs(st, m.bodyWidth())); n < 2 && m.mainBodyLen(st, m.bodyWidth()) > m.bodyRows(m.middleHeight()) {
				return "scroll"
			}
		case m.tab == tabOps:
			n = len(m.ops)
		}
	}
	if n < 2 {
		return ""
	}
	return "move"
}

// enterDoes is what enter does now, in the order of openSelection, for the
// pages that list it: "" where it would change nothing.
func (m Model) enterDoes() string {
	if m.focus == focusEvents {
		if len(m.visibleEvents()) == 0 {
			return ""
		}
		return "open"
	}
	if m.activityFocused() {
		if len(m.activityRows()) == 0 {
			return ""
		}
		return "open"
	}
	if m.logsFocused() || m.boxFocused() {
		return ""
	}
	if m.focus == focusMain {
		switch {
		case m.dashboardShown():
			rows := m.overviewRows()
			if i := m.overviewIndex(rows); i < 0 || !rows[i].opens() {
				return ""
			}
			return "open"
		case m.tab == tabOps:
			if len(m.ops) == 0 {
				return ""
			}
			return "open"
		case m.hostShown():
			id := m.pageRowShown()
			if strings.HasPrefix(id, hostAppRow) {
				return "open app"
			}
			if _, ok := m.hostDockerKind(id); ok {
				return "open Docker"
			}
			return ""
		case m.pageRowID() != "":
			switch m.pageRowShown() {
			case "":
				return "" // it is out of the window
			case errRowID:
				return "full output"
			}
			if m.containerCursor() < 0 {
				return "" // a draft's file or seal: e and R act on it
			}
			return "open container"
		}
	}
	// The sidebar row: its tab may be the one on show already.
	r := m.rowAt(m.clampedCursor())
	if r == nil {
		return ""
	}
	there := false
	switch r.kind {
	case rowApp, rowDraft, rowDraftHead, rowPreview:
		there = m.focus == focusMain && m.tab == tabDetail
	case rowHost:
		there = m.focus == focusMain && m.tab == tabHost
	}
	if there {
		return ""
	}
	return "open"
}

// busyNotice flashes why an app key does nothing: a key bound to an app
// action (appIdle) is off because the selected app is mid-pass. Other
// disabled keys stay silent. The Docker view's key filter applies first.
func (m *Model) busyNotice(key string) {
	name := m.actionable()
	if name == "" || !m.appBusy(name) {
		return
	}
	for i := range keymap {
		s := &keymap[i]
		if !s.appIdle || !s.handles(m.focus) || (m.docker && !m.dockKeyRuns(s.id)) {
			continue
		}
		for _, k := range s.keys {
			if k == key {
				if s.id != "sync" || !m.holdSync(name) {
					m.setMsg(m.disabledReason(), false) // why the key is off
				}
				m.waitMsg, m.waitApp = m.msg, m.actionable()
				return
			}
		}
	}
}

// shortcutFor finds the first shortcut bound to key in the current focus.
func (m Model) shortcutFor(key string) *shortcut {
	for i := range keymap {
		s := &keymap[i]
		if s.run == nil {
			continue // read elsewhere
		}
		for _, k := range s.keys {
			if k == key && s.handles(m.focus) {
				if s.enabled != nil && !s.enabled(m) {
					continue // a disabled binding falls through to the next
				}
				return s
			}
		}
	}
	return nil
}
