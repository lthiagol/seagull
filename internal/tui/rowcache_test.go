package tui

import (
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// TestRowCacheFollowsEveryInput changes each input of the sidebar rows on a
// model whose rows are cached, and checks the rows change with it and match
// a fresh build: an input the cache key misses shows the old rows.
func TestRowCacheFollowsEveryInput(t *testing.T) {
	cases := []struct {
		name   string
		change func(m *Model)
	}{
		{"snapshot replaced", func(m *Model) {
			s := m.snap
			s.Apps = append(append([]model.AppStatus(nil), s.Apps...), model.AppStatus{App: "wiki", Host: "demo"})
			m.setSnap(s)
		}},
		{"snapshot assigned directly", func(m *Model) {
			m.snap.Apps = append([]model.AppStatus(nil), m.snap.Apps[:1]...)
		}},
		{"host added", func(m *Model) {
			m.snap.Hosts = append(append([]model.HostPill(nil), m.snap.Hosts...), model.HostPill{Name: "edge"})
		}},
		{"draft added", func(m *Model) {
			m.snap.Drafts = []model.DraftInfo{{Name: "new", Host: "demo"}}
		}},
		{"preview added", func(m *Model) {
			m.snap.Previews = []model.PreviewInfo{{Name: "blog-x", App: "blog", Host: "demo"}}
		}},
		{"screen", func(m *Model) { m.screen = "demo" }},
		{"text filter", func(m *Model) { m.filter.SetValue("blog") }},
		{"status filter", func(m *Model) { m.status = "paused" }},
		{"host collapsed in place", func(m *Model) { m.collapsed["demo"] = true }},
		{"daemons added", func(m *Model) {
			m.snap.Daemons = []client.DaemonStatus{{Name: "a", State: client.DaemonConnected}, {Name: "b", State: client.DaemonConnected}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTestModel(t)
			before := m.sidebarRows() // cached now
			if !m.rows.ok {
				t.Fatal("rows not cached")
			}
			c.change(&m)
			got := m.sidebarRows()
			if reflect.DeepEqual(got, before) {
				t.Fatalf("rows did not change: %v", got)
			}
			if want := m.buildSidebarRows(); !reflect.DeepEqual(got, want) {
				t.Fatalf("cached rows %v, fresh build %v", got, want)
			}
		})
	}
}

// TestRowCacheFollowsTheProblems: what the problems status reads besides the
// snapshot: a daemon that does not answer. A sync of ours hides no app.
func TestRowCacheFollowsTheProblems(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m.status = "problems"
	for _, c := range []struct {
		what   string
		change func()
		want   []string
	}{
		{"at first", func() {}, []string{"blog", "gitea"}},
		{"blog is syncing", func() { m.markBusy("blog") }, []string{"blog", "gitea"}},
		{"blog is done", func() { delete(m.busy, "blog") }, []string{"blog", "gitea"}},
		{"no answer", func() { m.disconnected = true }, []string{"blog", "shop", "gitea"}},
	} {
		c.change()
		if apps, _ := appRows(m); !sameNames(apps, c.want) {
			t.Errorf("%s: rows %v, want %v", c.what, apps, c.want)
		}
	}
}

// TestRowCacheSharedAcrossCopies: a copy with other inputs does not read the
// original's rows, and the original rebuilds its own afterwards.
func TestRowCacheSharedAcrossCopies(t *testing.T) {
	m := newTestModel(t)
	orig := m.sidebarRows()
	cp := m
	cp.screen = "demo"
	if reflect.DeepEqual(cp.sidebarRows(), orig) {
		t.Fatal("copy read the original's rows")
	}
	if !reflect.DeepEqual(m.sidebarRows(), orig) {
		t.Fatal("original lost its rows")
	}
}
