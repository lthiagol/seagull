package model

import "errors"

// AppSpec is a request to add a config app from seagull (not by editing
// config.yaml). Blank Ref and Path behave as they do in a hand-written entry;
// the app is always saved with autoSync off.
type AppSpec struct {
	Name      string `json:"name"`
	Repo      string `json:"repo"`
	Ref       string `json:"ref,omitempty"`
	Path      string `json:"path,omitempty"`
	Host      string `json:"host"`
	SecretEnv string `json:"secretEnv,omitempty"`
}

// AppCheck is the pre-check of an AppSpec: clone, compose load, clash check
// and a dry diff against the host. OK is false when any Problem was found.
type AppCheck struct {
	OK       bool     `json:"ok"`
	Revision string   `json:"revision,omitempty"`
	Services []string `json:"services,omitempty"`
	// Clashes are every clash found, as human lines; the blocking ones are
	// also Problems.
	Clashes []string `json:"clashes,omitempty"`
	// Notes are facts the add acts on that are not problems, e.g. a running
	// project it adopts.
	Notes    []string `json:"notes,omitempty"`
	Diff     *Diff    `json:"diff,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

// RemoveAppRequest is DELETE /v1/apps/{app}: confirm must be the app's name.
type RemoveAppRequest struct {
	Confirm string `json:"confirm"`
}

// ErrAppRefused is an add whose pre-check found problems.
var ErrAppRefused = errors.New("app refused")

// ErrNoConfigFile is an add or remove on a seagull that runs without a config
// file it may edit.
var ErrNoConfigFile = errors.New("this seagull has no config file to edit")

// AppSettings is PATCH /v1/apps/{app}: the settings of a config app to change.
// A nil field is left as it is. Interval is a Go duration ("15m"); "0" or ""
// means the global one.
type AppSettings struct {
	AutoSync *bool   `json:"autoSync,omitempty"`
	Interval *string `json:"interval,omitempty"`
}

// Settings is PATCH /v1/settings: the daemon's own settings to change. A nil
// field is left as it is. Interval is the git interval of every app without its
// own, a Go duration ("15m"); "0" or "" means the default.
type Settings struct {
	Interval *string `json:"interval,omitempty"`
}
