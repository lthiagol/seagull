package model

import "errors"

// CredSpec is a request to save a git.credentials entry from seagull. Token
// is the secret itself: seagull writes it to the entry's token file and never
// echoes it (not in a response, an event, a log line or an error). TestRepo
// is an https repo on Host to test the token against ("": the first config
// app on Host).
type CredSpec struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Token    string `json:"token"`
	TestRepo string `json:"testRepo,omitempty"`
}

// Credential is a git.credentials entry as listed: never the token. UsedBy
// are the config apps whose repo is on Host.
type Credential struct {
	Host      string   `json:"host"`
	Username  string   `json:"username"`
	TokenFile string   `json:"tokenFile"`
	UsedBy    []string `json:"usedBy,omitempty"`
}

// CredCheck is the check of a CredSpec: the token was tried with git
// ls-remote on TestedRepo. Replaces is true when Host already has an entry.
// Notes are remarks that do not refuse the save.
type CredCheck struct {
	OK         bool     `json:"ok"`
	TestedRepo string   `json:"testedRepo,omitempty"`
	Problems   []string `json:"problems,omitempty"`
	Notes      []string `json:"notes,omitempty"`
	Replaces   bool     `json:"replaces,omitempty"`
}

// RemoveCredRequest is DELETE /v1/credentials/{host}: confirm must be the host.
type RemoveCredRequest struct {
	Confirm string `json:"confirm"`
}

// ErrCredRefused is a save whose check found problems.
var ErrCredRefused = errors.New("credential refused")
