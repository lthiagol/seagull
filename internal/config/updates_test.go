package config

import (
	"testing"
	"time"
)

func TestUpdatesDefaults(t *testing.T) {
	c, err := Load(writeCfg(t, "hosts: []\napps: []\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	u := c.Updates
	if !u.On() || u.Every() != 24*time.Hour || u.Slip() != 0.1 || u.AllowMajor {
		t.Errorf("defaults = on %v every %v slip %v major %v; want on, 24h, 0.1, false", u.On(), u.Every(), u.Slip(), u.AllowMajor)
	}
}

func TestUpdatesBlock(t *testing.T) {
	c, err := Load(writeCfg(t, `hosts: []
apps: []
updates:
  enabled: false
  interval: 2h
  jitter: 0.2
  allow_major: true
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	u := c.Updates
	if u.On() || u.Every() != 2*time.Hour || u.Slip() != 0.2 || !u.AllowMajor {
		t.Errorf("block = on %v every %v slip %v major %v", u.On(), u.Every(), u.Slip(), u.AllowMajor)
	}
}

func TestUpdatesRefused(t *testing.T) {
	for _, block := range []string{
		"  interval: 30m\n",
		"  jitter: 0.9\n",
		"  jitter: -0.1\n",
	} {
		if _, err := Load(writeCfg(t, "hosts: []\napps: []\nupdates:\n"+block)); err == nil {
			t.Errorf("Load with %q: no error", block)
		}
	}
}
