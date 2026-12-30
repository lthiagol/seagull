package config

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
)

// Drafts is the drafts block: where the working folders live and who may
// write them.
type Drafts struct {
	Dir   string `yaml:"dir"`   // working folders root; "" = DataDir()/drafts
	Group string `yaml:"group"` // optional group: folders become group-writable (setgid)
}

// check validates the drafts block: an absolute dir, a known group.
func (d Drafts) check() error {
	if d.Dir != "" && !filepath.IsAbs(d.Dir) {
		return fmt.Errorf("drafts.dir %q must be an absolute path", d.Dir)
	}
	if d.Group != "" {
		if _, err := user.LookupGroup(d.Group); err != nil {
			return fmt.Errorf("drafts.group %q: %w", d.Group, err)
		}
	}
	return nil
}

// DirOrDefault is the working folders root: drafts.dir, else DataDir()/drafts.
func (d Drafts) DirOrDefault() string {
	if d.Dir != "" {
		return d.Dir
	}
	return filepath.Join(DataDir(), "drafts")
}

// DataDir is the data-root: where seagull keeps user-visible data (draft
// folders, by default). Precedence: SEAGULL_DATA_DIR, then /srv/seagull for
// the systemd unit (STATE_DIRECTORY is set) and for root, else the XDG data
// dir (~/.local/share/seagull). Unlike StateDir it holds nothing seagull can
// rebuild.
func DataDir() string {
	if d := os.Getenv("SEAGULL_DATA_DIR"); d != "" {
		return d
	}
	if os.Getenv("STATE_DIRECTORY") != "" || os.Geteuid() == 0 {
		return "/srv/seagull"
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "seagull")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/srv/seagull"
	}
	return filepath.Join(home, ".local", "share", "seagull")
}
