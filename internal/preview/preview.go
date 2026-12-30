// Package preview is the registry of branch previews: another branch of a
// config app's repo, run beside the app under its own project name. The
// registry lives under the state dir (previews.json) and survives restarts.
package preview

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/draft"
)

// ErrNoPreview is a request for a preview that does not exist.
var ErrNoPreview = errors.New("unknown preview")

// Entry is one preview as stored. Checkout is the name of its checkout under
// the repos dir (source.Git.CheckoutKey), kept so discard can remove it even
// when its config app has left the config.
type Entry struct {
	Name      string    `json:"name"`
	App       string    `json:"app"`
	Branch    string    `json:"branch"`
	Host      string    `json:"host"`
	Project   string    `json:"project"`
	Checkout  string    `json:"checkout"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	AppSecret bool      `json:"appSecret,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	Synced    string    `json:"synced,omitempty"`
}

// Registry is the stored previews.
type Registry = draft.Table[Entry, registryFile]

type registryFile struct {
	Previews []Entry `json:"previews"`
}

// LoadRegistry reads the registry at path. A missing file is an empty registry.
func LoadRegistry(path string) (*Registry, error) {
	return draft.LoadTable(path, "previews", func(e Entry) string { return e.Name }, func(f *registryFile) *[]Entry { return &f.Previews })
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slug turns a branch name into the part of a default preview name:
// lower case, runs of other characters as one dash, no dash at the ends.
func Slug(branch string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(branch), "-"), "-")
}

// DefaultName is the name a preview gets when none is given: <app>-<branch slug>.
func DefaultName(app, branch string) string {
	return app + "-" + Slug(branch)
}

// maxExpireDays is the longest expiry in days. Far above it the duration
// overflows, and would read as none or as another date.
const maxExpireDays = 3650

// ParseExpire reads an expiry: "" for none (zero), else a Go duration or a
// whole number of days such as 7d. A zero or negative duration is refused, and
// so is a number of days above maxExpireDays.
func ParseExpire(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err == nil && n > 0 && fmt.Sprint(n) == days {
			if n > maxExpireDays {
				return 0, draft.Invalid("expire %q: at most %dd", s, maxExpireDays)
			}
			return time.Duration(n) * 24 * time.Hour, nil
		}
		return 0, draft.Invalid("expire %q: want a duration such as 24h or 7d", s)
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, draft.Invalid("expire %q: want a duration such as 24h or 7d", s)
	}
	return d, nil
}
