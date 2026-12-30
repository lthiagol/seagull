package tui

import (
	"os"
	"testing"
	"time"
)

// TestMain pins the timezone and shrinks the timers. Tests drive ticks by hand, and drainCmd runs
// timer commands for real, so the production 2s tick and
// 250ms spinner frame would sleep in every model build that is busy.
func TestMain(m *testing.M) {
	tickEvery, toastFor, spinEvery = time.Nanosecond, time.Nanosecond, time.Nanosecond
	changeEvery, ctrStatsEvery = time.Nanosecond, time.Nanosecond
	time.Local = time.UTC // fixtures are in UTC; screens show local time
	os.Exit(m.Run())
}
