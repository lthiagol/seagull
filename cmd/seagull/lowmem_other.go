//go:build !linux

package main

import "errors"

// THP is Linux-only: off Linux thpGet reports -1, so startLowMem never sets
// the flag and never re-execs.

func thpGet() int { return -1 }

func thpSet() error { return errors.New("transparent huge pages: linux only") }

func reexec() {}
