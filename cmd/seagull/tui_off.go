//go:build notui

package main

import (
	"context"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/setup"
)

// hasTUI is whether this build has the terminal UI: false in the notui build,
// the daemon-only one (make build-daemon).
const hasTUI = false

func run(string, string, bool) error { return errNoTUI }

func runAttachList([]config.Attach, string, string, bool) error { return errNoTUI }

func runWizard(context.Context, *setup.Env) error { return errNoTUI }
