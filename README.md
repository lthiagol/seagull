# seagull

GitOps for docker hosts, in your terminal. Keep your compose files in git; seagull shows how
each host differs from them, and applies the difference when you say so, or by itself.

It is the ArgoCD model (git → diff → reconcile → status) for plain Docker and
`docker compose` instead of Kubernetes. There is no web UI and no open port: the only API is
a local unix socket.

![The overview: what needs attention first, then the hosts](docs/images/overview.png)

## What it does

- **Shows drift before it applies anything.** Images, environment, ports, mounts and more,
  compared after `.env` and `${VAR}` are filled in: what runs now, and what git says.
- **Applies with `docker compose`.** seagull owns the diff and the status, compose does the
  deploy. Each app syncs by hand or on its own (`autoSync`).
- **Many hosts, one screen.** Local, over ssh, or with a small daemon on each server.
- **Heals.** With `autoSync` on, a crashed or changed container is put back, and an apply that
  keeps failing is tried again less and less often.
- **Secrets stay out of git.** A file on the server becomes the app's `.env`, mode 600.
- **Drafts and previews.** Try a stack that is not in a repo yet, or run another branch beside
  an app.
- **Scripts and agents welcome.** The daily work is on the command line too, and `seagull skill`
  teaches a coding agent how to use it.
- **Tells you.** Push notifications through ntfy, and a daily check for newer images.

## A look around

An app, with the change that waits for you and its containers:

![The page of an app: pending changes and containers](docs/images/app.png)

All that runs on the hosts, managed by seagull or not (`d`):

![The Docker page: containers of all hosts](docs/images/docker.png)

Go to any app or run any command by name (`^p`):

![The palette, with a search for shop](docs/images/palette.png)

Try it without docker or a config, on a simulated host: `make demo`.

## Install

**Homebrew**, on macOS or Linux, for your own machine:

```sh
brew tap lthiagol/tap
brew trust lthiagol/tap            # Homebrew 7 or later
brew install lthiagol/tap/seagull  # later: brew upgrade lthiagol/tap/seagull
```

**The installer**, for servers and for machines without Homebrew. It asks what to install (the
TUI, the daemon or both), checks the download, and runs `seagull setup` for the daemon:

```sh
curl -fsSLO https://github.com/lthiagol/seagull/releases/latest/download/install.sh
sh install.sh                      # or: install.sh tui|daemon|both [-version vX.Y.Z]
```

Other ways:

- **From a checkout**: `make install` builds it and installs to `~/bin`. `go install ...@version`
  does not work, because of a patched library in `third_party/`.
- **As a container**, on a NAS for example: [deploy/container](deploy/container/README.md).
- **From a fork or a Gitea server**: set `SEAGULL_URL` and `SEAGULL_REPO`, and `SEAGULL_TOKEN`
  when the repo is private. `-from dist` installs what `make dist` built, without a download.
- **To remove the daemon**: `sudo seagull uninstall`
  ([what stays](deploy/systemd/README.md#uninstall)).

## Quickstart

Docker and git on this machine, and a repo with a compose file in it:

```sh
seagull init -app-name blog -repo https://git.example.com/stacks/blog.git
$EDITOR ~/.config/seagull/config.yaml   # replace the CHANGE-ME host name
seagull
```

The config needs a host and an app:

```yaml
hosts:
  - name: local
    docker: ""                     # the local socket; or ssh://deploy@seashore
apps:
  - name: blog
    repo: https://git.example.com/stacks/blog.git
    path: docker-compose.yml
    host: local
    autoSync: false                # look at the diff first
```

Open the app, read its diff, and press `s` to sync. Once you trust it, `A` turns auto-sync on.
`?` lists every key.

**On servers**, run the daemon there and only the TUI on your own machine, which then needs no
docker. [Install it with `seagull setup`](deploy/systemd/README.md#install-with-seagull-setup),
then list the servers in `~/.config/seagull/config.yaml` and run `seagull`:

```yaml
attach:
  - target: ssh://lakeside
  - target: ssh://seashore
```

## Command line

What the TUI does day to day is there as commands too, for scripts and for a quick look. They
talk to the running seagull over its local socket:

```sh
seagull app ls                             # every app, its sync state and health
seagull app sync blog                      # fetch git, apply, print the result
seagull app add wiki -repo https://git.example.com/stacks/wiki.git -host local -path docker-compose.yml
seagull app set wiki -autosync on
seagull preview new blog new-theme -expire 7d   # another branch, beside the app
seagull draft new ledger -host local -starter minimal
```

`app add` checks the app first (it clones, loads and compares it) and saves nothing if there is a
problem. For a server, run the command there: `ssh lakeside seagull app ls`. `seagull help` lists
every command, and `seagull app -h` the details of one.

## Made for agents too

seagull carries its own guide for coding agents (Claude Code, OpenCode, Grok, Pi or any other
that can run a command). Tell yours:

> Run `seagull skill` and use it to help me with my stacks.

It then knows the commands, the config and the local API, and can help you to:

- see what is out of sync or unhealthy, and read the logs to find out why
- write a new stack as a draft, or copy one of your apps to try a change
- add an app, or deploy a change, when you ask for it
- run a branch beside an app, and see what would clash

To have it at hand in every session, install it as a skill:

```sh
seagull skill install claude               # or opencode, grok, pi, all; -project for this folder only
```

The guide starts with safety rules: change nothing unless you ask, and never read secrets. Sealing,
publishing and discarding a draft stay with you, in the TUI. These are rules for the agent to
follow, not a lock: whoever can reach the socket can do all that seagull can. For how to organize
repos and servers, point it at [docs/patterns.md](docs/patterns.md). More in
[Agent skill](docs/agent-skill.md).

## How it works

```
git repo (compose file) ──► seagull ──► diff: git against what runs
                               │                 │
                               ▼                 ▼
                     docker compose pull, up   status in the TUI
```

- **Desired state**: compose files in git, one repo per app.
- **Observe**: the Docker API lists the live containers by their compose project.
- **Diff**: per service: missing (`Create`), changed (`Update`), stopped (`Start`), not in the
  compose file (`Remove`).
- **Apply**: `docker compose pull`, then `up -d --remove-orphans`.
- **Secrets**: `secretEnv: <file>` is copied next to the compose file as `.env` (mode 600)
  before the diff and the apply.
- **Health**: the container's state and its healthcheck. Give servers a `restart:` policy: one
  without it that exits with code 0 counts as a finished job.
- **Clocks**: containers are checked every 30 seconds, git is fetched every 30 minutes, or at
  once when you sync or refresh.
- **Hosts**: one seagull can manage many: the local socket, `ssh://` or `tcp://`. Docker
  contexts are not followed: the endpoint is `hosts[].docker` in the config, else
  `DOCKER_HOST`, else the local socket. An `ssh://` host needs key auth for the user running
  seagull, and its host key in `known_hosts` in advance.

## Documentation

| | |
|---|---|
| [The TUI](docs/tui.md) | every key, the layout, orphans |
| [Configuration](docs/configuration.md) | the config file, adding apps, intervals, notifications, private repos, image updates, memory |
| [Running it on servers](docs/serve.md) | the daemon, attaching over ssh, several servers, reload, logs, the state dir |
| [Install with systemd](deploy/systemd/README.md) | `seagull setup`, upgrades, private repos, uninstall |
| [Install as a container](deploy/container/README.md) | for a NAS |
| [Drafts and branch previews](docs/drafts-and-previews.md) | stacks not in a repo yet, another branch beside an app |
| [Adopting an existing stack](docs/adopting.md) | moving a stack from another tool |
| [Patterns](docs/patterns.md) | the conventions for repos and servers |
| [Agent skill](docs/agent-skill.md) | `seagull skill`, for coding agents |
| [Development](docs/development.md) | the demo, the tests, the code layout |

## Current limitations

- No web UI, no TCP API, no webhook receiver yet (seagull fetches git on an interval).
- Single replica per service. Git polling only.
- `include:` and `extends:` are not read, though compose applies them. Containers of
  included services show as not in the compose file, and what a service takes
  through `extends` is not compared. The app has a warning that says so. A file with
  `include:` and no active service of its own is refused.
- Services behind `profiles:` run only when `COMPOSE_PROFILES` (in the app's `.env`,
  or seagull's own environment, which wins) names one. The container of a service
  whose profile was turned off keeps running: remove it by hand.
- A compose or `.env` file may have 1 MiB, expand to 16 MiB with its variables and
  YAML aliases written out, nest 100 variable expressions, have 1,000 keys in one
  mapping, and publish 50,000 ports in all.
- On a remote host, a config or secret with `file:` from the checkout is refused,
  like a bind.

## License

[MIT](LICENSE). To report a security problem, see [SECURITY.md](SECURITY.md).
