# seagull patch to go-runewidth v0.0.31

Vendored from `github.com/mattn/go-runewidth@v0.0.31` (MIT, see LICENSE),
wired in with a `replace` in the root `go.mod`.

## Why

`RuneWidth` builds a 2.2 MB strict-width table (`strictWidthLUT`) the first
time it sees a rune at or above U+0300. The TUI draws box drawing and
symbols from that range on its first frame, so an attached TUI kept ~2.2 MB
of anonymous memory for a table it only needs for widths it can compute
directly. Nothing in seagull can turn the table off: `ansi.WcWidth` (the
method bubbletea's renderer measures with) calls `RuneWidth` on its own
`Condition`, and `RUNEWIDTH_EASTASIAN` only sets the East Asian flag.

## What changed

- `runewidth.go`: `buildStrictWidthLUT` and its `sync.Once` are removed.
  `runeWidthSlow` answers from `runeWidthNoLUT` for runes at or above
  `strictWidthLUTLimit`, which now stays at 0x300. `strictWidthLUT` keeps its
  declared size, but its tail is never written, so it stays unmapped.
- `seagull_test.go`: pins that a wide rune does not move the limit.

Widths are unchanged: upstream's `TestStrictWidthLUT` already requires the
table to equal `runeWidthNoLUT` for every rune, so the slow path gives the
same answers. The upstream suite passes on the patched copy once
`TestStrictWidthLUT` (which calls the removed table builder) is dropped; its
test files are not vendored. The width values seagull draws are pinned in
`internal/tui/width_test.go`.

`seagull.go` exports `SeagullWidthTableLimit`, and
`internal/tui`'s `TestNoWidthTableBuilt` checks it in `make ci`: an update
that loses the patch fails there (`seagull_test.go` here is in this module and
does not run in seagull's CI).

## Updating

When bumping go-runewidth, copy the new version over this directory and
re-apply the two changes above, then rerun `make mem MEM="2"`: the TUI's
anon_kB should stay about 2 MB below an unpatched build.
