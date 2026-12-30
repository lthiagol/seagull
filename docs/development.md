# Development

## Demo

`make demo` runs the TUI against the in-memory mock
runtime (`runtime: mem` on a host): it generates two throwaway git repos and
a demo config, and deploys them in-memory. Edit a compose file and commit it (seagull
reads git), then watch drift appear. Also handy for TUI development.

## README screenshots

`make screens` takes them again, on made-up hosts and apps (`scripts/screens.sh`). It needs
[vhs](https://github.com/charmbracelet/vhs) and the JetBrainsMono Nerd Font.

## Gull previews

`make mascot` draws the sidebar gull's pixel grids
(`GRIDS=file`, default `cmd/mascot-preview/current.txt`) with the TUI's own
renderer. Keys: `t` theme, `i` icons, `s` mock sidebar, `r` reload the file,
`q` quit. Dev only; not part of the seagull binary.

## Testing strategy: mock first

Everything below `internal/runtime` sits behind one interface
(`internal/runtime/runtime.go`):

| Suite | Runtime | Needs docker | When it runs |
|---|---|---|---|
| `TestScenariosMock` | `internal/runtime/mem` (in-memory simulator) | no | default, everywhere, deterministic |
| `TestRecordedReplay` | `internal/runtime/docker`, fed answers recorded from real daemons (`make record`) | no | default, everywhere, deterministic |
| `TestScenariosDocker` | `internal/runtime/docker` (real Engine API + compose CLI) | yes | skipped automatically when no daemon |

Both suites execute the **same scenarios** (`test/scenarios/suite.go`): fresh
deploy, no-op sync, image/env drift recreate, orphan removal, crash detection
+ self-healing, secret interpolation, missing external network fail-closed,
healthcheck degradation, destroy. This makes `mem` a contract for `docker`:
if real docker diverges from the mock, the conformance suite catches it.

Memory: `make mem` starts a daemon with N mock apps (default 2 and 20) and
attaches a TUI in a pty, then prints the RSS, anon, file, THP and thread
counts of each process. `make mem MEM="-events 200 100"` also seeds 200
events per app first. Everything runs in a temp dir, no docker needed.

## Code layout

```
cmd/seagull                  binary: TUI + embedded reconcile loop; `serve`, `--attach`, the commands
internal/app                 controller: poll loop + reconcile wiring
internal/tui                 terminal UI (bubbletea)
internal/client              the TUI's Backend seam: local (in-process), remote (socket), multi (several daemons), fake
internal/server              serves a Backend on the unix socket (seagull serve)
internal/skill               the agent skill document and its install (seagull skill)
internal/config              config file
internal/model               domain types (app, container, diff, status)
internal/manifest            compose parser + ${VAR} interpolation (pure, no I/O)
internal/runtime             Runtime interface — the only seam to docker
internal/runtime/mem         in-memory docker/compose simulator (mock)
internal/runtime/docker      real backend: SDK observe + compose apply
internal/source              desired-state sources (git, static for tests)
internal/sync                diff engine + reconciler
internal/store               status store and event history
internal/draft               drafts: folders, seals, publish
internal/preview             registry of branch previews
internal/updates             image update check (Docker Hub)
internal/notify              ntfy notifications
internal/setup               `seagull setup` and `uninstall`
internal/gitcred             git credentials of private https repos
internal/gitlocal            reads local repos another user owns
internal/procgroup           runs commands so that a timeout ends the whole process tree
internal/plaintext           makes outside text safe for a terminal
internal/theme               TUI color palettes
third_party/go-runewidth     patched library (see its SEAGULL.md)
test/scenarios               shared suite: mem + docker conformance
```
