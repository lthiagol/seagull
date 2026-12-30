# seagull patterns

The contract between this tool and the hosts it manages. Servers are migrated
to these patterns; the tool enforces them. They come from a
working gitops setup (one repo per app, pinned tags, injected `.env`, absolute data
mounts, external ingress network).

## App repositories

1. **One repo per app** with default branch `main`.
   `docker-compose.yml` lives at the repo root. (`path:` override exists for
   exceptions; project name defaults to the repo/app name.)
2. **Pinned image tags** — no `latest`, no floats. The controller runs
   `compose pull` before every apply, so a moved tag is a deploy.
3. **No `build:`** — images come from registries. CI builds and pushes images;
   the controller only deploys.

## Secrets & environment

4. Secrets never live in git. Each app has a secret env file on the host
   (e.g. `/etc/seagull/secrets/<app>.env`, mode `600`). The controller
   copies it next to the compose file as `.env` before every apply and uses
   it to resolve `${VAR}` interpolation **for the diff as well** — desired
   state is always compared *after* interpolation, never file-literal.
5. Interpolation follows compose semantics: shell env > `.env` file;
   `${VAR}`, `${VAR:-default}`, `${VAR-default}`, `${VAR:?error}`,
   `${VAR:+value}` supported; `$$` escapes a literal `$`. A malformed `${...}`
   is an error. Compose files are read as `docker compose` v5.8.1 reads them; a
   test holds its answers (`internal/manifest/testdata/compose_config.json`).

## State & filesystem

6. **Persistent state lives outside the repo and outside the state dir.**
   Bind mounts point at `<data-root>/<app>/...`, never at relative `./` paths
   inside the checkout. Checkouts are disposable: the controller may re-clone
   them at any time. (This is the main migration item for hosts where state
   currently lives inside checkouts.) The data-root default is
   `/srv/seagull`, a convention: compose files write the absolute paths
   themselves. It is not `/var/lib/seagull/data`, because systemd's
   `StateDirectory=` re-owns the state dir recursively, which would break data
   owned by other uids. seagull warns about a bind under the state dir that is
   outside the app's own checkout; committed files in the checkout are fine.
   On a remote endpoint (`ssh://`, `tcp://`) a relative or checkout bind is
   refused: the daemon resolves it on its own disk, where the checkout is absent.
   So is a config or secret with a `file:` from the checkout.
   A stack another tool deployed shows a bind move on the first diff, and a
   warning while its containers still name the old folder. Retire that tool
   for the app and move its data binds to the data-root in the same change
   (see [Adopting an existing stack](adopting.md)).

## Networking

7. One ingress network per host (e.g. `traefik_network`), created once outside
   compose, or by the proxy's own compose (`name: traefik_network`), which then
   deploys first. The apps reference it as `external: true`. Web apps publish **no
   ports** — the ingress proxy routes to them. Project-internal networks are
   fine for private links. The controller verifies external networks exist
   before applying and never creates or removes them.

## Deploy flow

8. **Push to `main` → seagull fetches it** at the git interval (30 minutes by
   default), or at once on a manual sync → reconciles (pull → `up -d`). The
   running containers are checked every 30 seconds against the last fetched
   commit. An apply that fails is tried again after 1, 2, 4 and so on up to 30
   minutes, and at once when there is something new (a commit, other pending
   changes, a manual sync, a resume, a restart of seagull); the status keeps the
   error and says when the next try is. An apply is cut after 30 minutes, its pull
   included; a check, or a sync that has nothing to apply yet, after 5. seagull is the **only** deployer on managed hosts;
   manual `docker compose up` is how drift happens. New apps start with
   `autoSync: false` — review the diff first, then enable.
9. Health: containers should define compose `healthcheck:` where meaningful;
   an `unhealthy` container makes the app `Degraded` even while running.
   A container that exits with code 0 under a service with no `restart:`, `"no"`
   or `on-failure` is finished (a migration, an init or a backup job): it counts
   as healthy and a sync does not start it for its own sake. A change to its
   config runs it again, and so does any `up` for another service, as compose
   starts every stopped container. A container seagull itself stopped is not
   finished, whatever its code. Give a server a `restart:` policy: without one,
   an exit with code 0 reads as done.
10. Any compose key a service sets is drift once seagull has applied it: the
    applied record (per app, beside the bind-file state) keeps a digest of each
    key with the container it left running. Env and label values are never
    stored, only their names and whether they have a value. A changed
    top-level config or secret recreates the services that use it, which
    compose alone would not do. The content of files a service points at by
    a relative path (`./` binds, `env_file`, `label_file`, a config's or secret's
    `file:`) is watched too: a short digest of it is kept in the bind-file state.
    In a bound folder below the checkout's root only the files git tracks count,
    and the `.env` that seagull puts there: what a container writes never
    recreates it. A bind of the root itself is watched by content.
    A service with no record for its live container is shown as not verified,
    and the next sync runs `up` once, without a pull: compose keeps the
    container when its config already matches. If that fails, the app keeps its
    state with a warning, and it is not tried again until the compose file
    changes or someone syncs by hand.

## Manual operations (v0.2)

- Lifecycle actions per app in the TUI (`a`): stop, start, pause, unpause,
  restart — compose verbs over all of the app's services.
- **Drift policy**: `stop`/`pause` auto-pause reconciliation for that app
  (an operator is hands-on; autoSync would undo them). `P` resumes
  reconciliation. `start`/`unpause`/`restart` converge by themselves and
  never pause. The pause is kept when seagull restarts (`paused.json` in the
  state dir): the app is then checked until git and docker have both answered, never synced. The diff always reports the truth: a stopped app shows
  OutOfSync with a `Start` item that the next sync heals.
- Paused apps show a badge in the sidebar/detail and are listed under NEEDS
  ATTENTION on the Overview.

## Known exceptions

- **gitea/traefik self-hosting loop**: when seagull manages both, keep
  autoSync off. It fetches their repos through that same Gitea and Traefik, so
  a bad deploy could cut it off from the fix: push, review the diff, sync by
  hand. If they are down, run `docker compose up -d` from seagull's checkout
  (`<state dir>/repos/`), which keeps the stack in sync with git.
- Host daemons are reached as configured (`unix://` socket paths, or
  `ssh://USER@<host>` from the controller host). The controller user must
  have daemon access (docker group) — no TCP daemons. An `ssh://` host needs
  key auth for the user running seagull and its host key in `known_hosts`
  in advance (seagull and compose both use the system `ssh`).

## Headless serve and the local API (done)

- `seagull serve -config X` runs the controller without a terminal and serves
  the TUI's backend API on a unix socket; `seagull --attach [socket]` runs
  the TUI against it, same screens and actions. Commands go through the same
  adapter as the in-process TUI (client/local → `Controller.Reconcile`).
- State dir: `SEAGULL_STATE_DIR` > systemd `STATE_DIRECTORY` (first entry) >
  `/var/lib/seagull` (root) / `$XDG_STATE_HOME/seagull` / `~/.local/state/seagull`.
  Event history persists in `<state dir>/events/<app>-<hash>.jsonl` (dir 0700,
  files 0600; compacted atomically to the newest 200 lines), loaded on start
  for configured apps; unreadable history is logged and starts empty. The file of
  a name that is gone is deleted at a start of the daemon, 30 days after the first one that
  found it gone (`events/gone.json` keeps that date; without it the count starts anew).
  An event has `tookMs`, the run time of its pass or action without the wait for
  the app's slot (absent: not known, or an instant), and `by`: `request` for what a
  client asked for, `auto` for seagull's own passes (absent: not known). The
  socket has no identity, so an event never names a person.
- Socket: `<state dir>/seagull.sock` by default (`-socket`). The socket file
  is 0600 from the start (bound in a private temp dir, renamed into place);
  `-socket-mode 0660` (the systemd unit's socket, in `/run/seagull`) lets the
  socket's group attach. No other mode.
  A missing parent dir is created 0700; an existing one (symlinks resolved)
  is never chmodded and must be owned by us and not group/world-writable. File permissions are
  the only access control, so there is deliberately no TCP listener (no auth
  layer yet). Servers hold an exclusive flock on `<socket>.lock`, so a
  second `serve` on the path refuses; a
  dead socket is removed; any other file type at the path is refused;
  shutdown (SIGINT/SIGTERM) removes the socket.
- Wire: HTTP/1.1 + JSON under `/v1` (snapshot, events, orphans, inventory, logs,
  `apps/{app}/sync|refresh|lifecycle|paused`, `hosts/{host}/containers/{id}/logs|stats`),
  `watch` as Server-Sent
  Events (one `change` per coalesced change, heartbeat every 15 s). Errors
  are `{"error": "..."}` with a status code (a refused add or save answers its
  check, with `problems`); POST bodies are capped at 4 KiB.
- An app in the snapshot has `inFlightSince` and `inFlightAction` while a pass
  runs (the daemon's clock, never an age: the snapshot's ETag changes only when
  something does), and `lastDeploy`: the end of the last sync that applied changes
  or was asked for by hand, and did not fail. It is read back from the event
  history on start, and dropped when the app's repo, ref, path or host changes.
  A field that is absent is not known; a client leaves it out.
- The snapshot has no command or env of a container. The image read of one container
  (`apps/{app}/containers/{name}/image`) has its own argv in `command`, as last
  observed, with secrets masked as in the image's. Stats are never polled by the
  daemon: a client asks for them, every 5 s while it shows them.
- The attached TUI times reads out after 5 s (15 s for an inventory and a container's log
  or stats, 35 s for orphans and an image, which the daemon itself may wait for) and reconnects the change feed
  with backoff. Against one server it shows a `disconnected` chip while the
  server is unreachable (keeping the last snapshot). With several daemons it
  shows one chip per daemon instead (see below), and the same chip when none
  of them answers. Text from the server is
  stripped of control and escape characters before it is drawn.
- Several daemons (`client/multi`): one TUI attaches to several servers, from
  repeated `--attach` (`NAME=TARGET` names one; a bare target is named by its
  ssh host or `local`) or the config's `attach:` list. Names must be unique.
  Merged names are `daemon/name` (`lakeside/web`); every command goes to the
  daemon its key names, reads fan out (events merge newest first), and the
  update check runs on each connected daemon.
- Each daemon is read on its own. The merged snapshot uses each daemon's last
  good snapshot and never waits for a slow one; the read after a command on a
  daemon waits for that daemon, up to the read timeout (5 s), so the snapshot
  shows what the command left. A daemon's state is
  `connected`, `reconnecting` for 15 s after its last good read, then
  `unreachable` (or unreachable from the start). A down daemon keeps its last
  apps and events, shows its state and age, and refuses actions; the others
  keep working.
- Every snapshot carries `api` (the API generation, 1) and `version`. A daemon
  on another API is shown with a warning and its actions are refused, so a
  client and a server must agree on the API before a command goes through. A
  single `--attach` and the CLI commands refuse too. Clients and daemons older
  than 0.10 are not supported.

## Planned (v0.2+)

- Webhook receiver for `seagull serve` (push → reconcile).
- `seagull app add` registers the push webhook on Gitea, signed.
- Orphan cleanup commands for docker networks and volumes (the report exists;
  deletion stays manual until then). Stale checkouts are seagull's own
  disposable cache: the background scan removes them once no container binds
  them.
- Port-collision pre-check (host-IP aware, host-network containers included).
