# Configuration

All keys, with comments: [config.example.yaml](../config.example.yaml). What a server's repos
should look like: [patterns.md](patterns.md).

## The config file

Without `-config`, seagull uses the first of these that applies:

1. `$SEAGULL_CONFIG`, which must exist if set (a missing file is an error, not a fall-through)
2. `$XDG_CONFIG_HOME/seagull/config.yaml`, else `~/.config/seagull/config.yaml`
3. `/etc/seagull/config.yaml`

`-config FILE` always wins. `seagull -h` lists the order. The start line
(and the `started` event of `serve`) names the file used.
A key the file does not know is an error that names its line (a typo such as
`secret_env:` for `secretEnv:`), not a silent no-op.

`seagull init` writes a commented starter to the first user location (or
`-path FILE`): mode 0600 in a 0700 directory. It never overwrites a file
unless `-force`, which keeps the old one as `FILE.bak`. Without prefill flags
the starter holds `CHANGE-ME` placeholders, which seagull refuses to load until
edited, so an unedited starter deploys nothing. Prefill them with
`-host-name`, `-docker` (a `DOCKER_HOST` value), `-app-name`, `-repo` and
`-path-in-repo`:

```sh
seagull init -app-name gitea -repo https://git.example.com/stacks/gitea.git
$EDITOR ~/.config/seagull/config.yaml   # host names and the rest
seagull                                 # no -config needed
```

## Adding apps

`seagull app` edits config.yaml through a running seagull (its socket), so
the change is live at once:

```sh
seagull app add gitea -repo https://git.example.com/stacks/gitea.git -host prod \
  -path gitea/compose.yml [-ref main] [-secret-env /etc/seagull/gitea.env]
seagull app ls
seagull app set gitea -autosync on -interval 5m
seagull app rm gitea -yes
```

`add` first checks the app: the repo and ref clone, the compose file loads,
nothing clashes with another app, draft or preview on the host (ports,
container names, absolute binds, project name), and secretEnv is readable.
Without a ref the app follows the repo's default branch, which for a folder you
work in is whatever is checked out there: set `ref` for such a repo.
It prints the revision, services and the diff a sync would apply; any problem
refuses the add. The entry is appended to the apps list (the rest of the file
is kept byte for byte) with autoSync off: sync it in the TUI. `rm` deletes the
entry only: the containers keep running and stay in the Docker view, and the
app's networks and volumes show as orphans. Under systemd the file must be
group-writable (see deploy/systemd/README.md).

## How often it checks

Two clocks run for each app:

- **Git** is fetched every 30 minutes. Set `interval:` at the top of config.yaml
  for every app, or in an app's entry for that app only (at least `5s`).
- **Containers** are checked every 30 seconds against the last fetched commit, so
  a crashed or changed container shows quickly, and `autoSync` repairs it. This
  needs no network.

`s` (sync) and `r` (refresh) in the TUI, and `seagull app sync`, always fetch
first: use them when a push should not wait. After a failed fetch the next check
tries again. An app whose repo is a folder on the same machine is fetched at every
check, unless it sets its own `interval`.

A check gives up after 5 minutes. A sync that applies has 30 minutes, the image pull
included. At most 4 apps are checked at a time. With several hosts, at most 2 of them are on one
host, so a host that hangs does not hold up the others; a sync by hand does not wait for that.

```sh
seagull settings                          # print the git interval
seagull settings -interval 15m            # for every app; 0 goes back to 30m
seagull app set gitea -interval 5m        # for one app; 0 uses the one for all
```

In the TUI, `i` on an app shows and changes both.

## Changed files in bind mounts

Relative bind sources (e.g. `./traefik.yml`)
are hashed after every apply (state under the seagull state dir, outside the
repos); an edit on disk shows up as an `Update` diff item and syncing
force-recreates just the affected services — compose alone cannot see file
edits. In a bound folder the files git tracks are watched, up to 200 files and
2 MiB. A bigger folder, a bind that is itself a link to a folder, and a folder
that git cannot list are not watched: a warning on the app names them and says
why. A single file has no limit.

## Notifications (ntfy)

An optional `notify.ntfy` block sends push
notifications through [ntfy](https://ntfy.sh) (or a self-hosted server). It
notifies when drift is detected (once per drift), when a sync fails or the
containers are degraded, and when a sync heals drift. While a repo host's git
is unreachable, apps show status and health from their last checkout with a
warning and nothing is applied; one `failed`-class message says git went down
and one says it is back, per repo host. A sync that only
deploys a new git revision does not notify, nor does every poll. Titles carry
the gull's mood ("MINE! shop is back in line", "SQUAWK! shop sync failed");
`tui.serious` makes them plain. Both `serve` and a TUI that runs its own
controller send them; `--attach` never does. The block (all keys in [config.example.yaml](../config.example.yaml)):

```yaml
notify:
ntfy:
  server: https://ntfy.example.com     # https://, or http:// for localhost only
  topic: seagull
  token_file: /etc/seagull/ntfy.token  # optional: bearer token, mode 0600
  events: [drift, failed, healed, update]  # optional; default all four
```

The token file must be a regular file with no group or other permission
bits; its content is read at start and never logged. Notifications are sent
from a bounded queue (100) by a worker with a 10 s timeout and 3 tries, so a
down server never slows a reconcile. Check the setup with
`seagull notify-test` (`-config FILE`, or the lookup above), which posts one
test notification and prints the HTTP status.

## Private https repos

A `git.credentials` list gives a username and a
`token_file` (absolute, mode 0600) per host; the token is read at each fetch
and never stored; `seagull cred add` writes the same entry over the socket, after checking the token. See [deploy/systemd/README.md](../deploy/systemd/README.md#private-repos-over-https).

## Image updates

An `updates` block (on by default) checks the services'
images once a day against Docker Hub. It is report only: nothing is pulled,
recreated or edited, and git stays the source of truth. It reports a newer
patch of a pinned tag (`nginx:1.27.1` → `1.27.3`, same prefix, suffix and
number of parts, same major unless `allow_major: true`; pre-releases never
count) and a floating tag whose digest moved (`latest`). Digest-pinned images
and other registries are skipped. Results show as an `↑` on the app in the
sidebar and the service's container row, as an `image` line in the app
detail, and in the overview's app table on tall terminals. `U` checks now, and
`POST /v1/updates/check` does the same over the socket. Each update is sent
to ntfy (`update` event) and written to the app's history once. The state
lives in `updates.json` under the state dir. The block is in
[config.example.yaml](../config.example.yaml).

## Memory

On Linux, seagull starts with a small footprint: transparent huge pages are
off for the process (it re-execs itself once to set this), the GC runs at
`GOGC=50`, `GOMAXPROCS` is at most 2, and `serve` and the TUI carry a 64 MiB
soft memory limit. The `memory:` block of the config file changes these:

```yaml
memory:
  thp: off            # on keeps transparent huge pages
  gcPercent: 50       # GOGC: 1 to 1000, or off (GOGC=off: GC only near the limit)
  maxProcs: 2         # GOMAXPROCS: 1 to 256
  memoryLimit: 64MiB  # GOMEMLIMIT: 64MiB, 1GiB, 512KiB, bytes, or off
```

Every key is optional; an absent block is the defaults above. The environment
wins over the file, per setting: `SEAGULL_THP` (set, even empty, decides THP),
`GOGC`, `GOMAXPROCS` or `GOMEMLIMIT` (set, even empty, keeps the runtime's own
value). A bad value is a config error: `seagull serve` and a TUI that runs
its own controller refuse to start, and a reload that finds one is refused.
The block is read at startup from the file the command uses (`-config`, else `SEAGULL_CONFIG` and the
default locations); a config reload does not apply a change, a restart does.

The binary is built with `CGO_ENABLED=0`, so user and group names resolve from
`/etc/passwd` and `/etc/group` only: an LDAP or NSS-only group will not resolve
for `drafts.group`. `seagull setup` asks `getent` for such a name.
