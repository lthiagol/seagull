// Package draft holds the storage of drafts: stacks that are not in a repo
// yet. A draft is a working folder the human and agents edit in place, plus a
// bare git store that each seal commits to. The controller serves the store
// to the rest of seagull as an ordinary app repo (see internal/app).
//
// Nothing here knows compose semantics (that is internal/sync), and nothing
// talks to a docker host.
package draft

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// nameRe is the draft name rule: a lowercase DNS-like label, also a valid
// compose project name.
var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// CheckName refuses a name outside [a-z0-9][a-z0-9-]{0,40}.
func CheckName(name string) error {
	if !nameRe.MatchString(name) {
		return Invalid("draft name %q: want 1-41 characters of a-z, 0-9 and - (not starting with -)", name)
	}
	return nil
}

// ErrInvalid marks input the draft rules refuse: a name, a path, content.
var ErrInvalid = errors.New("invalid draft input")

// ErrNoDraft is a request for a draft that does not exist.
var ErrNoDraft = errors.New("unknown draft")

// inputError is a refusal of input; it matches ErrInvalid.
type inputError struct{ msg string }

func (e *inputError) Error() string        { return e.msg }
func (e *inputError) Is(target error) bool { return target == ErrInvalid }

// Invalid is a refusal of input (matches ErrInvalid) with a formatted message.
func Invalid(format string, args ...any) error {
	return &inputError{msg: fmt.Sprintf(format, args...)}
}

// ErrConflict is a write against a file that changed since the caller read
// it (the version no longer matches).
var ErrConflict = errors.New("file changed, reopen")

// ErrNotFound is a read or remove of a path that does not exist.
var ErrNotFound = errors.New("no such file or folder")

// Entry is one draft in the registry.
type Entry struct {
	Name      string    `json:"name"`
	Host      string    `json:"host"`
	Project   string    `json:"project"`   // compose project name the draft deploys as
	Path      string    `json:"path"`      // compose file, relative to the folder
	SecretEnv string    `json:"secretEnv"` // env file copied next to the compose file, "" for none
	Created   time.Time `json:"created"`
	Seals     int       `json:"seals"`
	// AutoSync makes the draft's app sync on every reconcile pass, as a repo
	// app with autoSync does. Off until a person turns it on (TUI, API).
	AutoSync bool `json:"autoSync"`
	// LastSeal and LastMessage cache the newest seal (the store is the record).
	LastSeal    time.Time `json:"lastSeal,omitempty"`
	LastMessage string    `json:"lastMessage,omitempty"`
	// Published is the repo the draft was last pushed to (nil: never).
	Published *Published `json:"published,omitempty"`
	// From is the app and revision the draft was copied from (nil: a starter).
	From *From `json:"from,omitempty"`
	// HandedOver is set once an app took the draft over (the first config
	// load or reload that matched the publish). It is kept: the draft stays
	// read-only until it is discarded.
	HandedOver *Handover `json:"handedOver,omitempty"`
}

// From is the app a draft was copied from, and the commit it was read at.
type From struct {
	App      string `json:"app"`
	Revision string `json:"revision"`
}

// Handover is the app that took a draft over, and when.
type Handover struct {
	App string    `json:"app"`
	At  time.Time `json:"at"`
}

// Published is where a draft's sealed history was pushed: the repo URL (no
// credentials), its branch, the folder of the repo the draft is in, and the
// commit the branch got.
type Published struct {
	URL    string    `json:"url"`
	Branch string    `json:"branch"`
	Path   string    `json:"path"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// Registry is <state>/drafts.json: the drafts seagull owns.
type Registry = Table[Entry, registryFile]

type registryFile struct {
	Drafts []Entry `json:"drafts"`
}

// LoadRegistry reads the registry at path. A missing file is an empty registry.
func LoadRegistry(path string) (*Registry, error) {
	return LoadTable(path, "drafts", func(e Entry) string { return e.Name }, func(f *registryFile) *[]Entry { return &f.Drafts })
}

// Version is the optimistic-concurrency token of file content: its sha256 in
// hex. A write names the version it read; a mismatch is ErrConflict.
func Version(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
