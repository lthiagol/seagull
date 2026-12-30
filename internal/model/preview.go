package model

import "time"

// PreviewSpec is a request to create a branch preview: another branch of a
// config app's repo, run beside the app under its own project name.
type PreviewSpec struct {
	App    string `json:"app"`
	Branch string `json:"branch"`
	// Name is the preview's app and project name (default <app>-<branch slug>).
	Name string `json:"name,omitempty"`
	// Host is where it deploys (default the app's host).
	Host string `json:"host,omitempty"`
	// Expire is "" for no expiry, or a duration such as 24h or 7d.
	Expire string `json:"expire,omitempty"`
	// AppSecret references the app's secretEnv file (never copied).
	AppSecret bool `json:"appSecret,omitempty"`
}

// PreviewInfo is one branch preview. Its deployed state is the app status of
// the same name.
type PreviewInfo struct {
	Name      string    `json:"name"`
	App       string    `json:"app"`
	Branch    string    `json:"branch"`
	Host      string    `json:"host"`
	Project   string    `json:"project"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"` // zero: no expiry
	AppSecret bool      `json:"appSecret,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// Synced is the commit of the branch the last sync applied ("" for none).
	Synced string `json:"synced,omitempty"`
	// SourceGone is set when the app the preview copies has left the config.
	SourceGone bool `json:"sourceGone,omitempty"`
	// Clashes is what the preview collides with, from the last clash check
	// (create, or a sync attempt).
	Clashes []DraftClash `json:"clashes,omitempty"`
}
