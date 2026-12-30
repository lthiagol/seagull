package tui

import (
	"image/color"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The sidebar mascot: a pixel-art seagull with a hat, drawn with half
// blocks (two pixel rows per cell). Pixels are theme roles, so T recolours
// it: W Text, B Soft (Subtext0, no Subtext1 role in our themes), D Border
// (Overlay0, the charcoal tricorn), E Shade (Surface2, the eye), Y Wait
// (Yellow, beak, hoop earring, ?), O Warn (Peach), M Brand (Mauve), K Bar
// (Crust, the mouth), R Danger (Red, legs, bandana). '.' is transparent: the
// panel background.

var gullBig = []string{
	"..D....DDDD....D......",
	"..DD.DDDWDDDD.DD......",
	"...YDDDDDDDDDDY.......",
	".....RRRRRRRR.........",
	".....WWWEWWWWRR.......",
	".....WWWEWWWW.R.......",
	".YYYYYYWWWWWWY........",
	"YYYYYYYWWWWWY.Y.......",
	".....WWWWWWWWY........",
	".....WWWWWWWW.........",
	".....BWBWWBWB.........",
	".....BBBBWBBB.........",
	".....BBBBBBBB.........",
	".....BBBBBBDDD........",
	".....BBBBBBDDDDDDDDDDD",
	".....BBBBBBDDDDDDDDDD.",
	".....BBBBBBDDDDDDDDD..",
	".....BBBBBBBBBBBBBB...",
	"......BBBBBBBBBBB.....",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	"......RRRR.RRRRR......",
}

// gullBigOpen is the MINE! mood: the beak wide open, a dark mouth (K) with a
// red tongue (R).
var gullBigOpen = []string{
	"..D....DDDD....D......",
	"..DD.DDDWDDDD.DD......",
	"...YDDDDDDDDDDY.......",
	".....RRRRRRRR.........",
	".....WWWEWWWWRR.......",
	".....WWWEWWWW.R.......",
	".YYYYYYWWWWWWY........",
	".....KKWWWWWY.Y.......",
	".....RRWWWWWWY........",
	"..YYYYKWWWWWW.........",
	".....BWBWWBWB.........",
	".....BBBBWBBB.........",
	".....BBBBBBBB.........",
	".....BBBBBBDDD........",
	".....BBBBBBDDDDDDDDDDD",
	".....BBBBBBDDDDDDDDDD.",
	".....BBBBBBDDDDDDDDD..",
	".....BBBBBBBBBBBBBB...",
	"......BBBBBBBBBBB.....",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	"......RRRR.RRRRR......",
}

// gullBigSide is the side-eye mood (an app has pending changes): eyes turned aside.
var gullBigSide = []string{
	"..D....DDDD....D......",
	"..DD.DDDWDDDD.DD......",
	"...YDDDDDDDDDDY.......",
	".....RRRRRRRR.........",
	".....WWWWDDDWRR.......",
	".....WWWWWEWW.R.......",
	".YYYYYYWWWWWWY........",
	"YYYYYYYWWWWWY.Y.......",
	".....WWWWWWWWY........",
	".....WWWWWWWW.........",
	".....BWBWWBWB.........",
	".....BBBBWBBB.........",
	".....BBBBBBBB.........",
	".....BBBBBBDDD........",
	".....BBBBBBDDDDDDDDDDD",
	".....BBBBBBDDDDDDDDDD.",
	".....BBBBBBDDDDDDDDD..",
	".....BBBBBBBBBBBBBB...",
	"......BBBBBBBBBBB.....",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	"......RRRR.RRRRR......",
}

// gullBigPuzzled is the puzzled mood (an app has an error or is degraded):
// the face turned to the screen, brow furrowed, a yellow ? behind the head.
var gullBigPuzzled = []string{
	"..D....DDDD....D......",
	"..DD.DDDWDDDD.DD......",
	"...YDDDDDDDDDDY...YY..",
	".....RRRRRRRR....Y..Y.",
	".....WDWWWDWWRR.....Y.",
	".....WKWWWKWW.R....Y..",
	".....WWWYYWWWY.....Y..",
	".....WWWYYYWY.Y.......",
	".....WWWWYYWWY.....Y..",
	".....WWWWWWWW.........",
	".....BWBWWBWB.........",
	".....BBBBWBBB.........",
	".....BBBBBBBB.........",
	".....BBBBBBDDD........",
	".....BBBBBBDDDDDDDDDDD",
	".....BBBBBBDDDDDDDDDD.",
	".....BBBBBBDDDDDDDDD..",
	".....BBBBBBBBBBBBBB...",
	"......BBBBBBBBBBB.....",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	".........R.R..........",
	"......RRRR.RRRRR......",
}

var gullSmall = []string{
	".D.DDD.D...",
	"..RRRRRR...",
	"..WWEWWY...",
	"YYYWWWW....",
	"..BWBWB....",
	"..BBBBDD...",
	"..BBBDDDDDD",
	"..BBBBBBB..",
	"....R.R....",
	"...RR.RRR..",
}

var gullSmallOpen = []string{
	".D.DDD.D...",
	"..RRRRRR...",
	"YYWWEWWY...",
	"..WWWWW....",
	".YBWBWB....",
	"..BBBBDD...",
	"..BBBDDDDDD",
	"..BBBBBBB..",
	"....R.R....",
	"...RR.RRR..",
}

// gullSmallSide is gullBigSide at small size.
var gullSmallSide = []string{
	".D.DDD.D...",
	"..RRRDD....",
	"..WWWEWY...",
	"YYYWWWW....",
	"..BWBWB....",
	"..BBBBDD...",
	"..BBBDDDDDD",
	"..BBBBBBB..",
	"....R.R....",
	"...RR.RRR..",
}

// gullSmallPuzzled is gullBigPuzzled at small size.
var gullSmallPuzzled = []string{
	"..D.DDD.D..",
	"...RRRRRR..",
	"..WKWKWW...",
	"..WWYYWW...",
	"..BWBWB....",
	"..BBBBDD...",
	"..BBBDDDDDD",
	"..BBBBBBB..",
	"....R.R....",
	"...RR.RRR..",
}

// mascotLabelH is the label row plus the blank row above the art.
const mascotLabelH = 2

// pixelColor maps a pixel letter to its role; nil is transparent.
func pixelColor(rl roles, p byte) color.Color {
	switch p {
	case 'W':
		return rl.Text
	case 'B':
		return rl.Soft
	case 'D':
		return rl.Border
	case 'E':
		return rl.Shade
	case 'Y':
		return rl.Wait
	case 'O':
		return rl.Warn
	case 'M':
		return rl.Brand
	case 'K':
		return rl.Bar
	case 'R':
		return rl.Danger
	}
	return nil
}

// gullMood is the gull's expression: content, MINE! (beak open), side-eye
// (an app has pending changes) or puzzled (an app has an error or is
// degraded).
type gullMood int

const (
	moodContent gullMood = iota
	moodMine
	moodSideEye
	moodPuzzled
)

// mascotMood picks the mood from the apps in scope and the toasts: puzzled
// beats MINE!, which beats side-eye. Serious mode is always content.
func (m Model) mascotMood() gullMood {
	if m.opts.Serious {
		return moodContent
	}
	sideEye := false
	for i := range m.snap.Apps {
		st := &m.snap.Apps[i]
		if !m.inScope(st.Host) {
			continue
		}
		if st.Sync == model.SyncError || st.Health == model.HealthDegraded {
			return moodPuzzled
		}
		sideEye = sideEye || st.Sync == model.SyncOutOfSync
	}
	switch {
	case m.mineShowing():
		return moodMine
	case sideEye:
		return moodSideEye
	}
	return moodContent
}

// gullFrames are the BIG and SMALL grids of a mood.
func gullFrames(mood gullMood) (big, small []string) {
	switch mood {
	case moodMine:
		return gullBigOpen, gullSmallOpen
	case moodSideEye:
		return gullBigSide, gullSmallSide
	case moodPuzzled:
		return gullBigPuzzled, gullSmallPuzzled
	}
	return gullBig, gullSmall
}

// gullArt picks the grid of mood for free rows of width w: BIG when it and
// its label fit, else SMALL, else none.
func gullArt(free, w int, mood gullMood) []string {
	big, small := gullFrames(mood)
	switch {
	case free >= (len(big)+1)/2+mascotLabelH && w >= len(big[0]):
		return big
	case free >= (len(small)+1)/2+mascotLabelH && w >= len(small[0]):
		return small
	}
	return nil
}

// renderGull draws art as half-block cell rows: ▀ with the top pixel as
// foreground and the bottom as background, ▄ when only the bottom is set.
func renderGull(rl roles, art []string) []string {
	bg := lipgloss.NewStyle().Background(rl.Bg)
	var out []string
	for y := 0; y < len(art); y += 2 {
		top := art[y]
		bot := strings.Repeat(".", len(top))
		if y+1 < len(art) {
			bot = art[y+1]
		}
		var b strings.Builder
		for x := 0; x < len(top); x++ {
			ct, cb := pixelColor(rl, top[x]), pixelColor(rl, bot[x])
			switch {
			case ct == nil && cb == nil:
				b.WriteString(bg.Render(" "))
			case ct != nil && cb != nil:
				b.WriteString(lipgloss.NewStyle().Foreground(ct).Background(cb).Render("▀"))
			case ct != nil:
				b.WriteString(bg.Foreground(ct).Render("▀"))
			default:
				b.WriteString(bg.Foreground(cb).Render("▄"))
			}
		}
		out = append(out, b.String())
	}
	return out
}

// gullKey names a rendered grid: the flavor and the grid (a package var).
type gullKey struct {
	theme string
	art   *string
}

var gullCache sync.Map // gullKey -> []string

// gullRows is renderGull of art in flavor theme (roles rl), rendered once:
// the art changes only with the theme, the mood and the size. Shared: read only.
func gullRows(theme string, rl roles, art []string) []string {
	key := gullKey{theme, &art[0]}
	if rows, ok := gullCache.Load(key); ok {
		return rows.([]string)
	}
	rows := renderGull(rl, art)
	gullCache.Store(key, rows)
	return rows
}

// mascotRows is the mascot for the bottom of the APPS list: the art centred
// in w cells over a Dim "seagull" label, sized to free rows (nil when
// nothing fits). It has no hit region.
func (m Model) mascotRows(free, w int) []string {
	art := gullArt(free, w, m.mascotMood())
	if art == nil {
		return nil
	}
	rl := r(m.opts.Theme)
	centre := func(s string) string {
		pad := max(0, (w-lipgloss.Width(s))/2)
		return fit(strings.Repeat(" ", pad)+s, w)
	}
	var out []string
	for _, ln := range gullRows(m.opts.Theme, rl, art) {
		out = append(out, centre(ln))
	}
	return append(out, centre(lipgloss.NewStyle().Foreground(rl.Dim).Render("seagull")))
}

// gullWizard is the small gull under a pointed, starry wizard hat (M Brand,
// stars Y Wait), for `seagull setup`.
var gullWizard = []string{
	"....M......",
	"...MMY.....",
	"..MYMMM....",
	".MMMMYMM...",
	"MMMMMMMMM..",
	"..WWEWWY...",
	"YYYWWWW....",
	"..BWBWB....",
	"..BBBBDD...",
	"..BBBDDDDDD",
	"..BBBBBBB..",
	"....R.R....",
	"...RR.RRR..",
}

// WizardGull is the wizard-hat gull rendered in the theme flavor (half-block
// rows, all the same width), for the setup wizard outside the TUI.
func WizardGull(theme string) []string {
	return gullRows(theme, r(theme), gullWizard)
}
