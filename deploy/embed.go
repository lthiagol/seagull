// Package deploy holds the deploy files the binary installs itself.
package deploy

import _ "embed"

// Unit is systemd/seagull.service, installed by `seagull setup`.
//
//go:embed systemd/seagull.service
var Unit []byte
