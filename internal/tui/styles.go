package tui

import (
	"image/color"
	"sync"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/theme"
)

// roles is the colour of each semantic role the TUI draws with (change-gate
// theme model). Views read roles at draw time via the r() helper — never a
// package-level copy — so swapping the flavor (T) changes every screen.
type roles struct {
	Bg, Bar, Panel, Border       color.Color
	Text, Soft, Dim              color.Color
	Shade                        color.Color // Surface2: the mascot's eye
	Accent, Brand                color.Color
	OK, Warn, Danger, Info, Wait color.Color
}

// themeLook is one flavor's roles and styles, built once: the theme data is
// immutable, and r()/sty() run per drawn row.
type themeLook struct {
	rl  roles
	sty styles
}

var looks sync.Map // flavor name -> themeLook

func look(name string) themeLook {
	if l, ok := looks.Load(name); ok {
		return l.(themeLook)
	}
	rl := buildRoles(name)
	l := themeLook{rl: rl, sty: rl.styles()}
	looks.Store(name, l)
	return l
}

// r is the roles of the theme flavor name (an unknown name: the default's).
func r(name string) roles { return look(name).rl }

// buildRoles builds the roles from the theme flavor name.
func buildRoles(name string) roles {
	fl, err := theme.ByName(name)
	if err != nil {
		fl = theme.Default()
	}
	return roles{
		Bg:     lipgloss.Color(fl.Base),
		Bar:    lipgloss.Color(fl.Crust),
		Panel:  lipgloss.Color(fl.Surface0),
		Border: lipgloss.Color(fl.Overlay0),
		Text:   lipgloss.Color(fl.Text),
		Soft:   lipgloss.Color(fl.Subtext0),
		Dim:    lipgloss.Color(fl.Overlay1),
		Shade:  lipgloss.Color(fl.Surface2),
		Accent: lipgloss.Color(fl.Blue),
		Brand:  lipgloss.Color(fl.Mauve),
		OK:     lipgloss.Color(fl.Green),
		Warn:   lipgloss.Color(fl.Peach),
		Danger: lipgloss.Color(fl.Red),
		Info:   lipgloss.Color(fl.Sky),
		Wait:   lipgloss.Color(fl.Yellow),
	}
}

// styles are the shared text styles, built from one flavor's roles.
type styles struct {
	bar, dim, warn, err lipgloss.Style
}

// styles builds the shared text styles from the roles.
func (rl roles) styles() styles {
	return styles{
		bar:  lipgloss.NewStyle().Background(rl.Bar).Foreground(rl.Text),
		dim:  lipgloss.NewStyle().Foreground(rl.Soft),
		warn: lipgloss.NewStyle().Foreground(rl.Warn),
		err:  lipgloss.NewStyle().Foreground(rl.Danger),
	}
}

// sty is the model's text styles, looked up per call by the current flavor:
// the flavor can change at runtime.
func (m Model) sty() styles { return look(m.opts.Theme).sty }

// statusColor picks the text color for a sync/health pair.
func statusColor(rl roles, sync model.SyncStatus, health model.Health) color.Color {
	switch {
	case sync == model.SyncError || health == model.HealthDegraded:
		return rl.Danger
	case sync == model.SyncOutOfSync:
		return rl.Warn
	case sync == model.SyncSynced && health == model.HealthHealthy:
		return rl.OK
	default:
		return rl.Soft
	}
}

// statusIcon is the nerd-font glyph for a sync/health pair.
func (m Model) statusIcon(sync model.SyncStatus, health model.Health) string {
	switch {
	case sync == model.SyncError:
		return m.icons.Err
	case health == model.HealthDegraded:
		return m.icons.Warn
	case sync == model.SyncOutOfSync:
		return m.icons.Sync
	case sync == model.SyncSynced && health == model.HealthHealthy:
		return m.icons.Check
	default:
		return m.icons.Miss
	}
}
