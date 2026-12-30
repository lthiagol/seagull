# Running it on servers

A daemon on each server, one TUI on your own machine.

## Two builds

- **`seagull`** (`make build`) is everything: the TUI, `serve` and the commands.
- **`seagull-daemon`** (`make build-daemon`) is the same without the TUI, about
  half the size, for a server you only attach to. It installs as
  `/usr/local/bin/seagull` and takes the same commands. A bare `seagull`,
  `--attach` and the `setup` wizard are refused; use `setup -yes`.

A usual layout: `seagull-daemon` on each server
([install](../deploy/systemd/README.md#install-with-seagull-setup)), and `seagull`
only on your own machine, which then needs no docker. List the servers in
`~/.config/seagull/config.yaml` and run `seagull`:

```yaml
attach:
  - target: ssh://lakeside
  - target: ssh://seashore
```

## `seagull serve` and `seagull --attach`

```sh
seagull serve -config seagull.yaml     # controller headless; logs to stderr
seagull --attach                      # TUI against it (same screens and keys)
```

`serve` runs the reconcile loop without a terminal and serves the TUI's
backend API (HTTP/JSON under `/v1`, change feed as Server-Sent Events) on a
unix socket, default `<state dir>/seagull.sock` (`-socket` to change;
`--attach PATH` to match). The socket is mode 0600 (bound in a private dir,
then renamed into place); that is the access control — there is no TCP
listener and no auth layer. `-socket-mode 0660` lets the socket's group attach
too (the systemd unit does this: `/run/seagull/seagull.sock`, group `seagull`,
see [deploy/systemd/README.md](../deploy/systemd/README.md)). A missing parent dir is created 0700; an
existing one (a symlink is followed) is left as is and must be yours and
not group/world-writable (so not `/tmp`), else `serve` refuses. Servers
take an exclusive lock on `<socket>.lock`, so a second `serve` on the same
path refuses to start; a dead socket is removed; any other file at the path is
refused.
SIGINT/SIGTERM shut down gracefully and remove the socket.

While attached,
a lost server shows a red `disconnected` chip in the top bar (the last
snapshot stays; commands fail with a toast) and the TUI reconnects by
itself. `--attach` takes only the theme, icons, `tui:`, `memory:` and `attach:` from the
config (`-config`, else [the usual places](configuration.md#the-config-file)) and runs fine with no config at all.

## Config reload

`serve` applies a changed config without a restart. It
reloads on SIGHUP (`systemctl reload seagull` under systemd) and when the
config file changes (checked every 2 s, one reload per save; `-no-watch`
turns the watch off, SIGHUP still works). A file that does not load or
validate is logged as an error and recorded once in the history; the running
config stays until the file changes again. On a reload: apps added start
polling; apps removed stop polling, keep their containers (only their networks
and volumes show as orphans) and leave the snapshot; changed apps poll again at once with the new
settings, keeping their history and bind state; a changed host gets a new
runtime, and an app on a host the config no longer has is an error until
fixed. A changed `notify` block or `tui.serious` swaps the notifier (the old
one drains first). A pass in flight finishes on the settings it started with.
Each successful reload logs `config reloaded` and records one event.

## Attach over ssh

`seagull --attach ssh://[user@]host[:port][/socket]`
attaches to a server on another machine. Each connection runs the system
`ssh` there (your keys, `known_hosts` and ssh config apply; `BatchMode`, so
it never prompts) with `seagull dial-stdio [socket]` on the remote, which
relays to the serve socket. Give the socket path: the remote default depends
on that user's environment. For a remote seagull outside the PATH, use
`--remote-bin PATH` (or `?bin=PATH` in the target), flags before the target.
For a seagull in a container, the command is the `docker exec`:
`ssh://user@nas/run/seagull/seagull.sock?bin=docker%20exec%20-i%20seagull%20seagull`.
ssh errors show with credentials masked; quitting the TUI kills its ssh, but a command it sent (sync, lifecycle, publish, …) still finishes on the server.
Setup for the systemd unit: [deploy/systemd/README.md](../deploy/systemd/README.md#attach-from-another-machine).

## Several daemons

One TUI can attach to several servers at once, say a
laptop to two hosts. Repeat the flag, or list them in the config (a plain
`seagull` on a machine with no hosts or apps of its own attaches to that list):

```sh
seagull --attach ssh://lakeside --attach ssh://seashore
```

```yaml
attach:
- target: ssh://root@lakeside/run/seagull/seagull.sock   # name: lakeside
- target: ssh://seashore
  name: seashore-box                                    # default: the host part
```

A name holds letters, digits, `.`, `-` and `_`, and is unique; a unix socket
is named `local`, so two sockets need names: `--attach left=/run/a.sock`.
Flags replace the config list. Each daemon is independent:
its own controller, sync and state, and its own ssh setup. The TUI groups
them daemon, then host, then app, and an app name may repeat across daemons.
An action goes only to the daemon that owns it. A daemon that stops answering
keeps its last snapshot, greys its rows and shows its state and age
(`○ unreachable 2m`); its actions are refused while the others keep working,
and the TUI reconnects to it. If no daemon answers, the top bar shows
`disconnected`. A daemon on another API generation is shown with a warning and
refuses actions. The update check (`U`) runs on each connected daemon.
To run `serve` as a systemd unit (dedicated user, state dir, hardening), see
[deploy/systemd/README.md](../deploy/systemd/README.md); upgrading an install is
in [its Upgrade section](../deploy/systemd/README.md#upgrade). To run it as a
container instead (a NAS), see [deploy/container/README.md](../deploy/container/README.md).

## Logging

`serve` logs to stderr only (no log file; under systemd that is
the journal: `journalctl -u seagull`). One line per recorded event (info for
ok/synced, warn for drift, error for failures), plus start/stop, git fetch
errors, host unreachable/recovered transitions and 5xx API errors.
`-log-format json` for structured output, `-log-level debug` adds per-request
lines. Under journald the text format drops its own timestamp.

## State dir

`SEAGULL_STATE_DIR`, else systemd's `STATE_DIRECTORY`, else
`/var/lib/seagull` (root) or `$XDG_STATE_HOME/seagull` (`~/.local/state/seagull`). It holds
the git cache (`repos/`), the applied and bind-file state (`state/`), the paused apps
(`paused.json`), the drafts' list and seals (`drafts.json`, `drafts/`), the previews
(`previews.json`), the update check (`updates.json`), the socket and the event history
(`events/<app>-<hash>.jsonl`, newest 200 per app, kept across restarts; `seagull serve`
deletes one when it starts, 30 days after the first start that found the app gone).
Each event says how long its pass or action ran (`tookMs`) and whether someone
asked for it (`by`: `request`, or `auto` for seagull's own polls and expiries).
Bind-mounted app data does not belong here: use the data-root
`/srv/seagull/<app>/...` (see docs/patterns.md §6). On a remote host
(`ssh://`, `tcp://`) a bind from the checkout is refused, since the remote
daemon cannot see it.
