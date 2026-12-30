# Container: `seagull serve`

For a host where the [systemd unit](../systemd/README.md) does not fit, such as
a NAS whose system area is rewritten by firmware updates. Everything seagull
keeps is in one folder on the data volume. Runs on a UGREEN NAS
(UGOS), and tested on Debian with Docker 29.

The container has the docker socket, which is root on the host. Whoever can
push to a repo of an autoSync app controls the host too.

## Install

Each release publishes the image for amd64 and arm64: `ghcr.io/lthiagol/seagull:vX.Y.Z`,
and `:latest` for the newest release that is not a pre-release (`-rc1`).
`ghcr.io/lthiagol/seagull-ssh` is the ssh container (see Attach).

To use your own build instead, build it here and copy it over, then set
`SEAGULL_IMAGE=seagull:latest` and `SEAGULL_SSH_IMAGE=seagull-ssh:latest` in `.env`:

```sh
make image image-ssh               # add PLATFORM=linux/arm64 for an ARM host
docker save seagull:latest seagull-ssh:latest | ssh USER@nas docker load
```

Then start [compose.yaml](compose.yaml): paste it as a project in the NAS's
Docker app, or run `docker compose up -d` beside it. Set these first, in the file
itself or in an `.env` file beside it:

| variable | what |
|---|---|
| `SSH_PUBLIC_KEY` | public key of the machine with the TUI (`cat ~/.ssh/id_ed25519.pub` there) |
| `SEAGULL_HOSTNAME` | the host's name in the TUI (default `nas`) |
| `SEAGULL_DIR` | the folder for everything seagull keeps (default `/volume1/docker/seagull`) |

There is nothing to prepare on the host. When the folder has no config, the first
start writes `etc/config.yaml` ([all options](../../config.example.yaml)) with one
host and no apps, and the private folders `etc/secrets` and `state`. An existing
config is never changed, so after that a new `SEAGULL_HOSTNAME` does not rename the
host. Add apps and git tokens from the TUI.

When a config that was there is gone, seagull does not write a new one: it exits and
tries again, since the disk may not be mounted yet. To start over, also delete the
`seagull_run` volume.

## Attach

The compose file also starts `seagull-ssh`, a small ssh server that only relays
to seagull's socket: no shell, no docker socket, no passwords. It takes the public
key of each machine with the TUI. For several, add a variable for each: every one whose
name starts with `SSH_PUBLIC_KEY` is read, and one can also hold several keys, one per
line.

```yaml
    environment:
      SSH_PUBLIC_KEY: ssh-ed25519 AAAA... laptop
      SSH_PUBLIC_KEY_DESKTOP: ssh-ed25519 AAAA... desktop
```

Each variable must be listed in the compose file: one that is only in `.env` does not
reach the container. The names before v0.16 (`AUTHORIZED_KEYS`, and `SEAGULL_SSH_KEYS`
in `.env`) still work, beside the new ones.
After a change run `docker compose up -d` again. `docker logs seagull-ssh` lists the
keys it took, or says which line is wrong. On the machine with the TUI:

```sh
ssh -p 2222 seagull@nas            # once, to accept the host key; ctrl-c to leave
```

```yaml
attach:
  - target: "ssh://seagull@nas:2222"
```

A key can add and change apps, and a compose file can do anything docker can, so
it is worth as much as root on the host. Do not forward port 2222 on the router.
The host key is kept in the `ssh-keys` volume, across upgrades. Another port:
`SEAGULL_SSH_PORT`.

Where the host's own ssh user can run `docker` without a password, you can remove
the `ssh` service and attach through `docker exec`:
`ssh://USER@nas/run/seagull/seagull.sock?bin=docker%20exec%20-i%20seagull%20seagull`

On the host itself:
`docker exec -it seagull seagull --attach /run/seagull/seagull.sock` (times show
in UTC there).

## Rules

- **Same path on both sides.** Compose runs in the container, but docker finds
  bind sources on the host. The folder must have the same path in both, or `./`
  binds mount empty folders. `serve` checks this at start and refuses when it is
  wrong; when it cannot tell, it logs a warning and runs.
  `SEAGULL_CONTAINER=0` in `environment:` turns the check off.
- **Files compose reads** (`env_file`, `include`, `extends`) must be in the app's
  repo: other host folders are not visible in the container. Use `secretEnv`, with
  the file in `etc/secrets/`, for secrets. seagull does not compare what comes from
  `include` and `extends` (see "Current limitations" in the main README). Bind *sources* can be any host path.
- **Environment.** The container's own variables win over an app's `.env` when
  compose files are interpolated. Keep `environment:` to what is there (no tokens:
  `docker inspect` shows them), and keep `hostname:` fixed: otherwise `${HOSTNAME}` changes with each new container.
- **Registry logins** are kept in `state/`:
  `docker exec -it seagull docker login registry.example.com`.
- **Git over ssh** uses the keys in `state/.ssh` (linked as `/root/.ssh`). The
  files must belong to root with mode 0600. To make a key
  there: `docker exec -it seagull ssh-keygen -t ed25519`. Accept the host key once:
  `docker exec -it seagull ssh git@git.example.com true`.
- Do not add seagull as an app of itself: a sync would stop the container that
  runs it.

## Operate

```sh
docker logs -f seagull
docker kill -s HUP seagull         # reload the config; a saved file also reloads by itself
```

**Upgrade**: `docker compose pull && docker compose up -d`. The apps keep running.
A compose file from before v0.15 (`command:`, `HOME` and the `.ssh` mount) keeps working,
and can be replaced with the new one: the folder stays the same.
To stay on one version, or roll back, set
`SEAGULL_IMAGE=ghcr.io/lthiagol/seagull:vX.Y.Z` in `.env`.
