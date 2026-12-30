package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// benchUpdate feeds msg through Update and runs the commands it returns, like
// mustUpdate without a *testing.T.
func benchUpdate(m Model, msg tea.Msg) Model {
	upd, cmd := m.Update(msg)
	return benchDrain(upd.(Model), cmd)
}

func benchDrain(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = benchDrain(m, c)
		}
		return m
	case tickMsg, spinMsg, toastExpiredMsg, nil:
		return m
	default:
		return benchUpdate(m, msg)
	}
}

// benchModel is the review's worst case: 200x60, 30 apps on 3 hosts, 500
// events (170 of them app00's), a 320-line compose file and a container with
// 200 log lines, all on app00 (the first app row).
func benchModel(b *testing.B) (Model, *fake.Backend) {
	b.Helper()
	var hosts []model.HostPill
	for h := 0; h < 3; h++ {
		hosts = append(hosts, model.HostPill{Name: fmt.Sprintf("host%d", h), Transport: "ssh"})
	}
	var apps []model.AppStatus
	for i := 0; i < 30; i++ {
		st := model.AppStatus{App: fmt.Sprintf("app%02d", i), Host: hosts[i%3].Name, AutoSync: i%4 != 0,
			Sync: model.SyncSynced, Health: model.HealthHealthy, LastSync: goldenNow}
		switch i % 5 {
		case 1:
			st.Sync = model.SyncOutOfSync
			st.Diff = &model.Diff{App: st.App, Items: []model.DiffItem{{Service: "web", Type: model.DiffCreate, Reason: "service not running"}}}
		case 2:
			st.Health = model.HealthDegraded
		case 3:
			st.Sync, st.Error = model.SyncError, "compose up: exit status 1"
		}
		if i == 0 {
			st.Live = []model.Container{{ID: "c0", Name: "app00-web-1", Image: "nginx:1.27-alpine", State: "running",
				Health: "healthy", StartedAt: goldenNow.Add(-time.Hour)}}
		}
		apps = append(apps, st)
	}
	backend := fake.New(hosts, apps)
	for i := 0; i < 500; i++ {
		app := apps[i%30].App
		if i%3 == 0 {
			app = "app00"
		}
		backend.AddEvent(model.Event{App: app, Time: goldenNow.Add(-time.Duration(500-i) * time.Minute),
			Action: "check", Result: string(model.SyncOutOfSync), Summary: fmt.Sprintf("%d pending change(s)", i%7)})
	}
	var yml strings.Builder
	yml.WriteString("services:\n")
	for s := 0; s < 32; s++ {
		fmt.Fprintf(&yml, "  svc%02d:\n    image: nginx:1.27-alpine # pinned\n    command: [\"nginx\", \"-g\", \"daemon off;\"]\n", s)
		fmt.Fprintf(&yml, "    environment:\n      FOO: \"bar\"\n      N: %d\n    ports:\n      - \"80%02d:80\"\n    labels:\n      tier: web\n", s, s)
	}
	backend.ComposeViews = map[string]model.ComposeView{"app00": {Path: "app00/docker-compose.yml",
		Raw: yml.String(), Rendered: yml.String(), Marks: []model.ComposeMark{{Line: 3, Service: "svc00", Field: "image"}}}}
	var logs []model.LogLine
	for i := 0; i < 200; i++ {
		logs = append(logs, model.LogLine{Time: goldenNow.Add(-time.Duration(200-i) * time.Second), Stream: "stdout",
			Text: fmt.Sprintf("\x1b[32m10.0.0.%d\x1b[0m - - \"GET /item/%d HTTP/1.1\" 200 615", i%250, i)})
	}
	backend.LogLines = map[string][]model.LogLine{"app00-web-1": logs}

	m := New(backend, context.Background(), Options{Theme: "macchiato"})
	m.now = func() time.Time { return goldenNow }
	m = benchUpdate(m, tea.WindowSizeMsg{Width: 200, Height: 60})
	m = benchUpdate(m, tickMsg(goldenNow))
	return m, backend
}

func benchKeys(m Model, keys ...tea.KeyPressMsg) Model {
	for _, k := range keys {
		m = benchUpdate(m, k)
	}
	return m
}

var (
	kDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	kEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
)

// BenchmarkView times one View per screen. The "fresh" variants land a new
// snapshot before every View, so no cache built for an earlier frame helps.
func BenchmarkView(b *testing.B) {
	screens := []struct {
		name  string
		app   string            // the app whose page is opened, "" for the Overview
		keys  []tea.KeyPressMsg // pressed on it
		shown func(Model) bool  // whether the screen is the one named
	}{
		{"overview", "", nil, func(m Model) bool { return m.dash }},
		{"detail", "app00", nil, Model.pageShown},
		// The detail page, dimmed, under a dialog.
		{"detail-dialog", "app00", []tea.KeyPressMsg{runeKey('a')}, func(m Model) bool { return m.pageShown() && m.actionsOpen }},
		{"activity", "app00", []tea.KeyPressMsg{runeKey('2')}, func(m Model) bool { return m.activityFocused() && len(m.activityRows()) > 100 }},
		{"compose", "app00", []tea.KeyPressMsg{runeKey('6')}, func(m Model) bool { return strings.Contains(stripANSI(m.View().Content), "svc01:") }},
		{"container-follow", "app00", []tea.KeyPressMsg{kEnter}, func(m Model) bool { return m.containerShown() && m.logFollow && len(m.ctrLogs) == 200 }},
	}
	for _, sc := range screens {
		for _, fresh := range []bool{false, true} {
			name := sc.name
			if fresh {
				name += "-fresh"
			}
			b.Run(name, func(b *testing.B) {
				m, backend := benchModel(b)
				if sc.app != "" {
					m.openApp(sc.app, tabDetail)
				}
				m = benchKeys(benchUpdate(m, tickMsg(goldenNow)), sc.keys...)
				if !sc.shown(m) || sc.app != "" && m.currentApp().App != sc.app {
					b.Fatalf("%s is not on show:\n%s", sc.name, stripANSI(m.View().Content))
				}
				refresh := m.refreshData()
				msgs := []tea.Msg{refresh(), refresh()}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if fresh {
						b.StopTimer()
						backend.Apps[i%30].LastSync = goldenNow.Add(time.Duration(i) * time.Second)
						msgs[i%2] = refresh()
						b.StartTimer()
						upd, _ := m.Update(msgs[i%2])
						m = upd.(Model)
					}
					_ = m.View()
				}
			})
		}
	}
}

// BenchmarkUpdateKey times a held j on the sidebar: Update plus View.
func BenchmarkUpdateKey(b *testing.B) {
	m, _ := benchModel(b)
	m.openApp("app00", tabDetail)
	m.focus = focusSidebar
	if to := benchUpdate(m, runeKey('j')); to.focus != focusSidebar || to.selectedApp() == "app00" {
		b.Fatalf("j does not move in the sidebar: focus %v, on %s", to.focus, to.selectedApp())
	}
	keys := []tea.KeyPressMsg{runeKey('j'), runeKey('k')}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		upd, _ := m.Update(keys[i%2])
		m = upd.(Model)
		_ = m.View()
	}
}
