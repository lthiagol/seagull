package model

import "time"

// DraftSpec is a request to create a draft.
type DraftSpec struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	Starter   string `json:"starter,omitempty"`   // "empty" (default) or "minimal"
	SecretEnv string `json:"secretEnv,omitempty"` // env file copied next to the compose file as .env
	// From is the app whose files the draft copies (its deployed revision).
	// Starter is then not used.
	From string `json:"from,omitempty"`
	// UseAppSecret references the app's secretEnv file (read only, never
	// copied) instead of SecretEnv. Only with From.
	UseAppSecret bool `json:"useAppSecret,omitempty"`
}

// DraftInfo is one draft: its host, its working folder and its seals. The
// deployed state is the app status of the same name.
type DraftInfo struct {
	Name        string    `json:"name"`
	Host        string    `json:"host"`
	Folder      string    `json:"folder"` // the working folder on the controller's disk
	Path        string    `json:"path"`   // compose file, relative to the folder
	Seals       int       `json:"seals"`
	LastSeal    time.Time `json:"lastSeal,omitempty"`
	LastMessage string    `json:"lastMessage,omitempty"`
	AutoSync    bool      `json:"autoSync"` // the app syncs on every pass
	// Published is the repo the draft was last pushed to (nil: never).
	Published *DraftPublished `json:"published,omitempty"`
	// HandedOver is set when an app with the draft's name and host runs its
	// project from the published repo: the draft is read-only then.
	HandedOver bool `json:"handedOver,omitempty"`
	// Orphaned is a handed-over draft whose app has left the config: nothing
	// manages its containers but the draft, and discarding it stops them.
	Orphaned bool `json:"orphaned,omitempty"`
	// From is the app and revision the draft was copied from (nil: a starter).
	From *DraftFrom `json:"from,omitempty"`
	// Clashes is set on the create result: what the draft collides with.
	Clashes []DraftClash `json:"clashes,omitempty"`
	// SecretEnv is the path of the draft's secret env file as it was given
	// (never its content), "" for none or from an older daemon.
	SecretEnv string `json:"secretEnv,omitempty"`
	// ClashNote is set on the create result when the clash check did not run:
	// "clash check not run: <reason>". Clashes is then unknown, not empty.
	ClashNote string `json:"clashNote,omitempty"`
}

// DraftFrom is the app a draft was copied from and the commit it was read at.
type DraftFrom struct {
	App      string `json:"app"`
	Revision string `json:"revision"`
}

// DraftClash is one thing a draft would fight with an app on the same host
// (or, for Traefik, on the proxy): a container name, a host port, a bind
// source, an external volume or a router. Blocking clashes stop the seal;
// the others are listed only. Message names the other app and what to rename.
// Subject, UsedBy and Fix are the same in parts, "" from an older daemon.
type DraftClash struct {
	Kind     string `json:"kind"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message"`
	// Subject is what both want: "port 8080/tcp", "volume cache", "/srv/data".
	Subject string `json:"subject,omitempty"`
	// UsedBy is the other app by its name, or "project NAME" for a live
	// compose project that no app deploys.
	UsedBy string `json:"usedBy,omitempty"`
	// Fix says what to do about it, or that nothing is to be done.
	Fix string `json:"fix,omitempty"`
}

// DraftPublished is where a draft was pushed.
type DraftPublished struct {
	URL    string    `json:"url"`
	Branch string    `json:"branch"`
	Path   string    `json:"path"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// PublishSpec is a request to push a draft's sealed history to a repo. Confirm
// must be the draft's name. History is "full" (every seal, in order) or
// "squash" (one commit with the head's files and Message).
type PublishSpec struct {
	URL     string `json:"url"`
	Branch  string `json:"branch"`
	Path    string `json:"path,omitempty"`
	History string `json:"history"`
	Message string `json:"message,omitempty"`
	Confirm string `json:"confirm"`
}

// PublishResult is what a publish pushed: the remote head, the apps: entry to
// paste into the config, and the changes that were left out (not sealed).
type PublishResult struct {
	Commit    string        `json:"commit"`
	Unchanged bool          `json:"unchanged,omitempty"`
	Snippet   string        `json:"snippet"`
	Unsealed  []DraftChange `json:"unsealed"`
}

// DraftEntry is one file or folder of a draft's working folder.
type DraftEntry struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

// DraftFile is one file read from a draft. Version is what a write must name.
type DraftFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Version string `json:"version"`
}

// DraftSeal is one seal of a draft's history, newest first.
type DraftSeal struct {
	Hash    string    `json:"hash"`
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}

// DraftChange is one file that differs between the folder and the last seal:
// Kind is "added", "changed" or "removed".
type DraftChange struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// DraftDetail is everything the draft view shows beyond the app status.
type DraftDetail struct {
	Info    DraftInfo     `json:"info"`
	Files   []DraftEntry  `json:"files"`
	Seals   []DraftSeal   `json:"seals"`
	Pending []DraftChange `json:"pending"`
	// Lines is how many lines each of Files has, by path. A file that was not
	// counted (too large, not text) is not in it; an older daemon sends none.
	Lines map[string]int `json:"lines,omitempty"`
	// Snippet is the apps: entry for the published draft ("" when unpublished).
	Snippet string `json:"snippet,omitempty"`
}

// SealPreview is the first step of a seal: what would be sealed, and whether
// the compose file checks. Token is what the seal must name; it is empty when
// the folder cannot be sealed at all (Error says why).
type SealPreview struct {
	Token   string        `json:"token"`
	Changes []DraftChange `json:"changes"`
	// Diffs is the text difference of each change from the last seal, capped
	// (Truncated says whether files were left out).
	Diffs     []DraftDiff `json:"diffs,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	// Clashes are what the draft collides with (see DraftClash). A blocking
	// one leaves Token empty.
	Clashes []DraftClash `json:"clashes,omitempty"`
	Error   string       `json:"error,omitempty"`
}

// DraftDiff is the text difference of one changed file: hunks of " ", "-"
// and "+" lines under "@@" headers.
type DraftDiff struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}
