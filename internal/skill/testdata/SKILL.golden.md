---
name: seagull
description: How to use seagull, the GitOps controller for docker hosts: config, commands, the local API and TUI keys. Use when asked about seagull, its status, config or deploys.
generated-by: seagull
version: VERSION
---

Generated from seagull VERSION. If `seagull -version` differs, run `seagull skill` for current context or reinstall.

# seagull

seagull is a GitOps controller for docker hosts. It reads desired state from
git (compose files), diffs it against the live docker engine and reconciles
with `docker compose pull/up`. The TUI shows sync, health and diffs.
`seagull serve` runs the same controller headless on a local unix socket.

## Safety rules for agents

- Do not sync, destroy, pause, stop, restart or change config or live state unless the human asks for that action.
- Never read or print secrets: `secretEnv` files, token files, `.env` files, or the secret dirs.
- Prefer the read-only routes below. The POST routes change state: use them only when the human asks.
- The human confirms anything that changes containers.

## Config

Without `-config`, seagull uses the first of these that applies:

1. `$SEAGULL_CONFIG` (must exist if set)
2. `$XDG_CONFIG_HOME/seagull/config.yaml`, else `~/.config/seagull/config.yaml`
3. `/etc/seagull/config.yaml`

`seagull init` writes a starter config with `CHANGE-ME` placeholders, which
seagull refuses to load until they are edited. `-force` overwrites an existing
file and keeps the old one as `FILE.bak`; leave that to the human.

`seagull serve` reloads the config when the file changes or on SIGHUP
(`-no-watch` turns the file watch off). Do not restart it to apply edits.

## Commands

- `seagull [-config FILE] [-git-cache DIR] [-serious]`: runs the controller with the TUI.
- `seagull serve [-config FILE] [-git-cache DIR] [-socket PATH] [-socket-mode 0600|0660] [-log-format text|json] [-log-level LEVEL] [-serious] [-no-watch]`: runs the controller headless on a unix socket.
- `seagull --attach [SOCKET]`: attaches the TUI to `seagull serve`.
- `seagull --attach ssh://[user@]host[:port][/SOCKET] [-remote-bin PATH]`: the same over ssh; `-remote-bin` names the seagull command on that host (flags go before the target).
- `seagull --attach A --attach B`: one TUI on several daemons (repeat the flag, `--attach NAME=TARGET` names one, or list them under `attach:` in the config). Each daemon is its own server; a command goes only to the daemon it names.
- `seagull init [-path FILE] [-force] [-host-name NAME] [-docker ENDPOINT] [-app-name NAME] [-repo URL] [-path-in-repo PATH]`: writes a starter config.
- `seagull notify-test [-config FILE]`: sends one test notification to the ntfy topic.
- `seagull -version`: prints the version.
- `seagull draft ls|new|files|cat|put|rm-file`: lists, makes and edits drafts over the socket (see Drafts). `-socket PATH` on each.
- `seagull preview ls|new`: lists and makes branch previews over the socket (see Branch previews). `-socket PATH` on each.
- `seagull app ls|add|rm|set|sync`: lists config apps; `add NAME -repo URL -host HOST -path FILE [-ref R] [-secret-env FILE]` checks an app and adds it to config.yaml (autoSync off, refused on any problem); `rm NAME -yes` removes one, its containers keep running; `set NAME [-autosync on|off] [-interval D]` changes its autoSync or its own git interval (e.g. 15m, 0 for the global one; `ls` shows `-` for an app on the global one); `sync NAME` syncs it now and prints its state. `-socket PATH` on each. Ask the person before adding, removing or changing an app.
- `seagull settings [-interval D] [-socket PATH]`: prints the global git interval, how often git is fetched for every app that sets none (default 30m); `-interval` writes the top-level `interval:` of config.yaml and applies it at once (at least 5s, 0 for the default). Containers are checked every 30s whatever it says, and a sync or refresh fetches at once. Ask the person before changing it.
- `seagull cred ls|add|rm`: lists git credentials (never a token); `add` asks for the host, username and token, checks the token with git ls-remote and saves it; `rm HOST -yes` removes one. `-socket PATH` on each. The token is typed, never passed to you: ask the person to run `add` themselves.
- `seagull skill`: prints this document. It writes nothing.
- `seagull skill install claude|opencode|grok|pi|all [-project] [-force]`: writes `seagull/SKILL.md` into the agent's skills dir. `-project` uses the current directory. Without `-force` it does not overwrite; `-force` replaces only a file seagull generated.
- `seagull skill uninstall claude|opencode|grok|pi|all [-project]`: removes only files seagull generated.

## Reading state: the local API

`serve` answers HTTP/JSON under `/v1` on a unix socket, default
`seagull.sock` in the state dir. The state dir is `$SEAGULL_STATE_DIR`, else
systemd's `$STATE_DIRECTORY`, else `/var/lib/seagull` for root, else
`$XDG_STATE_HOME/seagull`, else `~/.local/state/seagull`. The socket is mode
0600 (0660 for the unit's group, below); its mode is the only access control.
Errors are `{"error": "..."}` (a refused add or save answers its check, with `problems`).

The systemd unit serves on `/run/seagull/seagull.sock`, mode 0660, group
`seagull`: reachable as the `seagull` user, root, or a member of the
`seagull` group (`sudo usermod -aG seagull <user>`, then log in again). The
CLI finds it without `-socket`:

```sh
curl -s --unix-socket /run/seagull/seagull.sock http://localhost/v1/snapshot
seagull --attach /run/seagull/seagull.sock
```

Read-only routes (GET):

- `/v1/snapshot`: hosts, apps, sync and health state. It also reports `api` (the API generation, now 1) and `version`. `gitInterval` is the global git interval; an app with one of its own has `interval`.
  A TUI attached to several daemons merges their snapshots: every name is then `daemon/name` (`lakeside/web`), and the snapshot lists each `daemons` entry with its `state` (`connected`, `reconnecting` or `unreachable`) and the time of its last good read. A single server's snapshot has none of this. The same human rules apply to every action on any daemon: act only on what the person asked for.
- `/v1/events?app=&host=&limit=`: event history.
- `/v1/orphans`: networks and volumes of apps removed from the config, and stale checkouts a container still uses. Their containers are not in it: see the inventory.
- `/v1/inventory?host=`: every container, image, volume and network on a host, each container with its owner.
- `/v1/logs?app=&container=&tail=`: container logs (`app` and `container` are required).
- `/v1/hosts/{host}/containers/{id}/logs?tail=` and `/v1/hosts/{host}/containers/{id}/stats`: the log, and one CPU and memory reading, of any container on a host.
- `/v1/credentials`: the git credentials' hosts and usernames, never a token.
- `/v1/apps/{app}/compose`: the app's compose file.
- `/v1/apps/{app}/containers/{name}/image`: the container's image.
- `/v1/watch`: change feed as Server-Sent Events (keep the connection open).
- `/v1/drafts/{name}`: a draft's files, seals and pending changes.
- `/v1/drafts/{name}/file?path=`: one draft file with its `version`.
- `/v1/drafts/{name}/seal-preview`: what a seal would commit, and its token. Read only.

```sh
SOCK="$HOME/.local/state/seagull/seagull.sock"   # or your state dir, see above
curl -s --unix-socket "$SOCK" http://localhost/v1/snapshot
curl -s --unix-socket "$SOCK" 'http://localhost/v1/events?app=web&limit=20'
```

Write routes (POST), for the human's explicit request only (draft files are the exception, see Drafts):

- `/v1/apps/{app}/sync` applies the desired state.
- `/v1/apps/{app}/refresh` re-diffs one app.
- `/v1/apps/{app}/lifecycle` with `{"action": "stop|start|pause|unpause|restart"}` changes containers.
- `/v1/apps/{app}/paused` with `{"paused": true|false}` pauses or resumes reconciliation.
- `/v1/updates/check` checks for newer images now (report only).
- `/v1/drafts` with `{"name", "host", "starter"}` makes a draft (not sealed). With `{"name", "from": APP}` (and optionally `"host"`, `"useAppSecret": true`) it copies an app's folder at its deployed revision; the result lists the `clashes` the draft has with the apps on its host.
- Adding, changing and removing apps, the git interval and credentials: use `seagull app`, `seagull settings` and `seagull cred`.
- `/v1/drafts/{name}/file` PUT with `{"path", "content", "version"}` writes a file; DELETE with `?path=` removes one. `/v1/drafts/{name}/dirs` POST with `{"path"}` makes a folder.
- `/v1/previews` with `{"app", "branch"}` (and optionally `"name"`, `"host"`, `"expire"`, `"appSecret": true`) makes a branch preview. Nothing deploys; the result lists the `clashes` it has with the apps on its host.

The API has routes for seal, rollback, discard, auto-sync and publish of a draft, and for the sync, expiry and discard of a preview, but they are the TUI's: do not call them. `seagull draft` and `seagull preview` have no command for them.

Image updates are checked once a day for Docker Hub images and reported (ntfy
`update` event, app history). It is report only: nothing is pulled or changed.

## Drafts

A draft is a stack that is not in a repo yet. Its files live in a working
folder seagull owns (`drafts.dir`; the systemd install defaults to
`/srv/seagull/drafts`), and seagull keeps a git store of its seals. A draft
deploys only after a seal, and then it is an app like any other.

You may list, read and edit drafts. You never seal, roll back, discard,
auto-sync, publish or sync a draft: a person does those in the TUI (the
`/v1/drafts/{name}/seal`, `rollback`, `discard`, `autosync` and `publish` routes are the
TUI's; the socket is trusted at docker-group level, so this is a rule for you
to keep, not a lock). When a draft is ready, ask the
human to seal it and say which files changed.

Publishing (`B` in the TUI) pushes a sealed draft's history to a git repo and
shows the `apps:` entry that hands the draft over to an app of the same name.
The human adds that entry: publishing does not edit the config. A
published draft that an app takes over is read-only: its containers belong to
the app then. Ask the human to publish; do not push or edit a repo for it.

- `seagull draft ls`: the drafts, their host, seals and folder.
- `seagull draft files NAME`: the draft's files and folders.
- `seagull draft cat NAME PATH`: prints a file. Its version goes to stderr.
- `seagull draft put NAME PATH -version V [-file FILE]`: writes a file from `-file` or stdin and prints the new version. Use the version `cat` printed. Leave `-version` out only to create a new file.
- `seagull draft rm-file NAME PATH`: removes a file, or an empty folder.
- `seagull draft new NAME -host HOST [-starter empty|minimal] [-secret-env PATH]`: makes a draft. Nothing deploys until a person seals it.
- `seagull draft new NAME -from APP [-host HOST] [-app-secret]`: copies an app's folder into a draft beside it. It changes nothing live. The printed clashes with the apps on the host (ports, container names, bind sources, external volumes, Traefik routers) that say "blocks the seal" must be renamed before a person can seal; a "listed" clash is only a fact.

Paths are relative, cannot use `..`, and cannot be symlinks; names and seal
messages carry no control or format characters. Files are UTF-8 text, at most
1 MiB, with no control characters except tab, newline and carriage return. `.env*` files are refused: secrets go in `secretEnv`,
which the human sets in the config. A write with an old version fails with
`file changed, reopen`: `cat` again, merge your change, then `put`.

## Branch previews

A branch preview runs another branch of a config app's repo beside the app, as
its own app and compose project (named after the preview, whatever the compose
file says). Its name defaults to `APP-BRANCH`. It deploys nothing until a
person syncs it, and a blocking clash refuses that sync, so check the
`clashes` the create result lists.

You may list and create previews. You never sync, change the expiry of, or
discard a preview: a person does those in the TUI (`/v1/apps/{preview}/sync`,
`/v1/previews/{name}/expiry` and `/v1/previews/{name}/discard` are the TUI's). A
new commit on the branch shows as out of sync until a person syncs it. A preview
whose expiry passes is taken down (compose down); its volumes are kept.

- `seagull preview ls`: the previews, their app, branch, host, expiry and whether they are synced.
- `seagull preview new APP BRANCH [-name N] [-host H] [-expire D] [-app-secret]`: makes a preview (not synced). `D` is a duration such as `24h` or `7d`; none by default. `-app-secret` references the app's secretEnv file.

## TUI keys that matter

- `tab` cycles focus (apps, main, events); `j/k` move; `enter` opens; `esc` goes back.
- `0` overview; `1` detail; `2` activity; `3` diff; `4` host; `5` the app's log (all operations when no app is open); `6` compose file; `d` Docker page and back.
- `s` sync the selected app; `r` refresh (diff); `a` lifecycle actions; `P` pause or resume reconciliation; `U` check for newer images; `B` publish the selected sealed draft.
- `W` preview a branch of the selected app; on a selected preview, `E` changes its expiry and `D` discards it (the typed name confirms).
- `/` filter apps; `f` status filter; `o` orphans; `?` keymap; `ctrl+p` palette; `q` quit.
