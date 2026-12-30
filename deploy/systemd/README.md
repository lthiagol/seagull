# systemd: `seagull serve`

`seagull.service` runs `seagull serve` as a system unit under a dedicated
`seagull` user in the `docker` group. Config lives in `/etc/seagull`, state in
`/var/lib/seagull` (systemd `StateDirectory`), and bind-mounted app data in
`/srv/seagull` (the data-root, outside the state dir).

## Install with `seagull setup`

`setup` walks the steps of the [manual install](#install-by-hand), skips what is
already done (also the upgrade check of modes and owners) and waits for the socket
at the end. Run it from the binary to install; it copies itself to
`/usr/local/bin/seagull`. The host needs docker first.

For a server you only attach to, build the daemon-only binary (`GOARCH=arm64` for
an ARM server) and copy it over:

```sh
GOOS=linux GOARCH=amd64 make build-daemon
scp bin/seagull-daemon server:
ssh server ./seagull-daemon setup -print       # the pending commands; runs nothing
ssh -t server sudo ./seagull-daemon setup -yes # runs them
ssh server rm seagull-daemon
```

With the full build, `sudo ./bin/seagull setup` is a wizard that shows each step
before running it, and also asks for a git token. `-yes` skips the token:
[add it after](#private-repos-over-https).

## Install by hand

```sh
# user: no login, home is the state dir, docker group for the daemon socket
sudo useradd --system --home /var/lib/seagull --shell /usr/sbin/nologin seagull
sudo usermod -aG docker seagull
# operators: the seagull group reaches the socket and edits config.yaml (log in again)
sudo usermod -aG seagull "$USER"

# binary and config
make build   # static (CGO_ENABLED=0), version from git describe
sudo install -m 0755 bin/seagull /usr/local/bin/seagull
sudo install -d -m 0770 -o root -g seagull /etc/seagull   # group seagull writes it: seagull app add/rm edits config.yaml
sudo install -d -m 0755 /srv/seagull              # data-root: bind mounts, written by docker as root
sudo install -d -m 0750 -o seagull -g seagull /srv/seagull/drafts  # draft working folders (drafts.dir): seagull writes them; with drafts.group: -g GROUP
sudo install -m 0660 -o root -g seagull config.yaml /etc/seagull/config.yaml

# secretEnv files: readable only by seagull
sudo install -d -m 0700 -o seagull -g seagull /etc/seagull/secrets
sudo install -m 0600 -o seagull -g seagull gitea.env /etc/seagull/secrets/gitea.env

# unit
sudo install -m 0644 deploy/systemd/seagull.service /etc/systemd/system/seagull.service
sudo systemctl daemon-reload
```

**Upgrading from `seagull.yaml`:** the unit now reads `/etc/seagull/config.yaml`
(the same name the binary finds without `-config`). An install that has
`/etc/seagull/seagull.yaml` renames it before the new unit starts:

```sh
sudo systemctl stop seagull
sudo mv /etc/seagull/seagull.yaml /etc/seagull/config.yaml
sudo install -m 0644 deploy/systemd/seagull.service /etc/systemd/system/seagull.service
sudo systemctl daemon-reload && sudo systemctl start seagull
```

### Before the first start: existing state dir

> **Warning:** if `/var/lib/seagull` already exists (a previous root run of
> `seagull` uses it), run these before `enable --now`. Skipping them can break
> container data.
>
> systemd recursively chowns a `StateDirectory` to `User=` when its top
> directory has another owner. The data-root `/srv/seagull` is outside it.
> Data an older install left under `/var/lib/seagull/data` is not: move it
> first (see [Moving data out of the state dir](#moving-data-out-of-the-state-dir)),
> or the recursive chown re-owns it and postgres data (uid 999) then refuses
> to start ("data directory has wrong ownership"). State kept inside checkouts
> (relative bind mounts, see docs/patterns.md §6) is re-owned by `chown -R
> repos` too, so it moves out first as well.
>
> Stop any running `seagull serve` first: the stale socket and lock files
> below are removed while it may still hold them.

```sh
# top dir only, never -R: systemd then skips the recursive chown
sudo test -d /var/lib/seagull && sudo chown seagull:seagull /var/lib/seagull

# seagull's own state (checkouts, bind hashes, event history); never data/
for d in repos state events; do
  [ -e /var/lib/seagull/$d ] && sudo chown -R seagull:seagull /var/lib/seagull/$d
done

# a root `seagull serve` leaves the socket and its lock root-owned; both are recreated
sudo rm -f /var/lib/seagull/seagull.sock /var/lib/seagull/seagull.sock.lock
```

A fresh host has nothing to fix here: systemd creates the dir as `seagull`.

```sh
sudo systemctl enable --now seagull
```

### Moving data out of the state dir

Hosts that ran before the data-root moved keep app data under
`/var/lib/seagull/data`. Move it once, app by app. Stop the app in the TUI
(`a`, stop): that also pauses its reconciliation, so nothing starts the app
on the old paths mid-move.

```sh
sudo install -d -m 0755 /srv/seagull
sudo mv /var/lib/seagull/data/* /srv/seagull/   # same filesystem: a rename keeps owner and mode
# other filesystem: sudo cp -a /var/lib/seagull/data/. /srv/seagull/, then remove the old copy once checked
```

Then, in each app's repo, change its absolute bind sources from
`/var/lib/seagull/data/` to `/srv/seagull/`, commit and push. Only after that,
resume the app (`P`) and sync it: the diff recreates its containers on the
new mounts. Syncing before the compose change would start them on empty
directories. State kept in checkouts (`./` binds) moves the same way, to
`/srv/seagull/<app>/`.

`config.yaml` is the same file `seagull -config` takes; see
[config.example.yaml](../../config.example.yaml). Its `secretEnv` paths must
point at `/etc/seagull/secrets/...`.

## Operate

```sh
systemctl status seagull
journalctl -u seagull -f                    # events, start/stop, errors (stderr)
seagull app ls                              # apps and their state
sudo -u seagull seagull --attach /run/seagull/seagull.sock   # TUI (full build only)
```

The socket is `/run/seagull/seagull.sock`, mode 0660, group `seagull`. Members
of the `seagull` group can attach. To give a user access, run
`sudo usermod -aG seagull <user>` and have them log in again. That is full
control over docker through seagull, the same as the `docker` group, so grant
it only to people trusted with docker. A user outside the group gets an error
that names the socket and this fix.
Commands find this socket by themselves, unless the user runs a `serve` of their
own; `-socket PATH` names another.

**Config changes**: edit `/etc/seagull/config.yaml` and the running serve
picks it up (see [Config reload](../../docs/serve.md#config-reload)). To reload on demand, or when
the watch is off (`-no-watch`), run `sudo systemctl reload seagull`: it sends
SIGHUP. A bad config is logged and the running one stays.

### Attach from another machine

`seagull --attach ssh://seagull@host` logs in as the `seagull` account, which
is in the group that can reach the socket. Use a key only (the account has no password), and pin the key
to the relay so it can run nothing else. sshd runs even a forced command
through the login shell, so the account needs a real shell (`/usr/sbin/nologin`
refuses it):

```sh
sudo usermod -s /bin/sh seagull
sudo install -d -m 0700 -o seagull -g seagull /var/lib/seagull/.ssh
printf '%s\n' 'command="/usr/local/bin/seagull dial-stdio /run/seagull/seagull.sock",restrict ssh-ed25519 AAAA... you@laptop' \
  | sudo tee -a /var/lib/seagull/.ssh/authorized_keys >/dev/null
sudo chown seagull:seagull /var/lib/seagull/.ssh/authorized_keys
sudo chmod 0600 /var/lib/seagull/.ssh/authorized_keys
```

Optional, as the last block of `/etc/ssh/sshd_config` (a `Match` block runs to
the end of the file; reload sshd after). It pins every key of the account,
including one added later without `command=`:

```sh
Match User seagull
    ForceCommand /usr/local/bin/seagull dial-stdio /run/seagull/seagull.sock
    DisableForwarding yes
    PermitTTY no
```

The forced command ignores the path the client sends, so the key fixes the
socket. On the laptop: `seagull --attach ssh://seagull@host`. Each reconnect
starts a new ssh; the relay ends with it.

#### Over Tailscale

Attach works over a tailnet as is: with MagicDNS, `ssh://seagull@host`
resolves to the host's tailnet address. Keep OpenSSH and the forced-command
key above, and pin the key to the tailnet with `from=` (Tailscale's IPv4 and
IPv6 ranges), so it is refused from any other network:

```sh
from="100.64.0.0/10,fd7a:115c:a1e0::/48",command="/usr/local/bin/seagull dial-stdio /run/seagull/seagull.sock",restrict ssh-ed25519 AAAA... you@laptop
```

Tailscale SSH must be off on the host (`tailscale set --ssh=false`), or
OpenSSH must listen on another port as well (attach with
`ssh://seagull@host:PORT`). Tailscale SSH is a per-host switch: when it is on,
it takes every tailnet connection to port 22 before sshd sees it, so the key
above never matches. It does not read `authorized_keys` at all, so a tailnet
policy rule that lets `seagull` in drops the forced command and `restrict`,
and gives a shell in the `docker` group, which is root on the host.

Changing config: edit `/etc/seagull/config.yaml`. `seagull serve` picks up
the saved file by itself (or run `sudo systemctl reload seagull`); an invalid
file is rejected and the running config kept.

## Registry credentials

The unit runs `docker compose pull` as `seagull` with
`HOME=/var/lib/seagull`, so it reads `/var/lib/seagull/.docker/config.json`.
Logins made as root or as your own user are not visible to it. Log in as
`seagull` for each private registry:

```sh
sudo -H -u seagull docker login registry.example.com
```

## Git over ssh and ssh:// hosts

Git repos addressed as `git@host:...` / `ssh://...` and ssh:// docker hosts
both run ssh as `seagull`, with `HOME=/var/lib/seagull`. Keys and
`known_hosts` go in `/var/lib/seagull/.ssh`:

```sh
sudo install -d -m 0700 -o seagull -g seagull /var/lib/seagull/.ssh
sudo install -m 0600 -o seagull -g seagull ~/.ssh/id_ed25519 /var/lib/seagull/.ssh/
# first connect as seagull: compare the host key fingerprint, then accept it
sudo -H -u seagull ssh git@git.example.com true
```

## Private repos over https

For a repo at `https://host/...` that needs a login (e.g. Gitea with ssh
off), give seagull a read-only account: a restricted Gitea user with read
access to the stack repos, and a token with `read:repository` scope. One
entry per host:

```yaml
git:
  credentials:
    - host: git.example.com        # host[:port], no scheme, no path
      username: seagull-reader
      token_file: /etc/seagull/secrets/gitea.token
```

```sh
sudo install -d -m 0700 -o seagull -g seagull /etc/seagull/secrets
sudo install -m 0600 -o seagull -g seagull gitea.token /etc/seagull/secrets/
```

`seagull cred add` does the same over the socket: it asks for the host, username and
token (typed without echo), checks the token with `git ls-remote`, then writes the entry
and the token file. `seagull cred ls` and `seagull cred rm HOST -yes` list and remove them.

Git gets the token through seagull itself (as `GIT_ASKPASS`), read from the
file at each fetch: a new token needs no restart or reload. Seagull never
stores it — not in the repo URL, the checkout's `.git/config`, the state dir
or logs. A credential in the repo URL is refused. Without an entry, a private
repo fails with `authentication required for <host>`.
Publishing a draft to an `https://` repo uses the same entries (the account
then needs write access to that repo).

## Stop and restart

`systemctl stop` sends SIGTERM. `serve` cancels in-flight reconciles, which
kills their `docker compose` and `git` children, and removes the socket. The
unit waits up to `TimeoutStopSec=30` before SIGKILL. Restarts are
`Restart=on-failure` with a 5 s delay.

## Upgrade

Read the version's CHANGELOG entry first for anything that needs a manual step.
Then, from the new version's tag, repeat the steps of
[Install with `seagull setup`](#install-with-seagull-setup): on an installed host
only the binary and a restart are pending. Keep the old binary to roll back:

```sh
sudo cp -p /usr/local/bin/seagull /usr/local/bin/seagull.old   # before setup -yes
# roll back
sudo install -m 0755 /usr/local/bin/seagull.old /usr/local/bin/seagull
sudo systemctl restart seagull
```

By hand (the binary is stamped from `git describe`):

```sh
git fetch --tags && git checkout vX.Y.Z
make build && ./bin/seagull --version          # seagull vX.Y.Z
git diff vOLD vX.Y.Z -- deploy/systemd/        # unit changed? reinstall it as in Install
sudo install -m 0755 bin/seagull /usr/local/bin/seagull
sudo systemctl restart seagull
journalctl -u seagull -n 5                     # level=INFO msg=started version=vX.Y.Z
```

A restart stops only `seagull serve`: the apps' containers keep running, and
attached TUIs reconnect on their own.

**Upgrading to v0.6.1: reinstall the unit.** The socket moved from
`/var/lib/seagull/seagull.sock` to `/run/seagull/seagull.sock` (mode 0660,
group `seagull`). The old socket is no longer used; remove it with its lock
file once the new unit runs. An install that keeps the old unit keeps its 0600
socket, which only `seagull` can reach.

**Upgrading to v0.6.3: let the unit write its config.** `seagull app add` and
`app rm` edit `/etc/seagull/config.yaml` in place, so the `seagull` group must
write the dir and the file. Set the install modes and reinstall the unit:

```sh
sudo chmod 0770 /etc/seagull
sudo chmod 0660 /etc/seagull/config.yaml
sudo install -m 0644 deploy/systemd/seagull.service /etc/systemd/system/seagull.service
sudo systemctl daemon-reload && sudo systemctl restart seagull
```

The trade-off: the service can now rewrite its own config, where before it could
only read it. After the first `app add` or `app rm` the config is owned by the
seagull user, group seagull, mode 0660 kept.

## Uninstall

```sh
sudo seagull uninstall            # shows the commands, asks, then runs them
```

This removes the service, its unit and the binary. The apps' containers keep
running and the config, the secrets and the state stay, so a later install
carries on where it left off.

- `-stacks` also takes down the stacks seagull deployed on this host's docker
  (apps, drafts and previews). Their volumes stay. Another tool's stacks are not
  touched, nor are apps on remote hosts, nor a stack seagull took over whose
  containers still date from its old folder. A new install with the same config
  deploys the autoSync apps again from git; the others wait for a sync.
- `-purge` also removes the `seagull` user and moves `/etc/seagull` and
  `/var/lib/seagull` to `….removed-DATE` beside them, for root only. Nothing in
  them is deleted: the secrets are not in git, and an app with a `./` bind keeps
  its data in its checkout under `repos/`. Delete them yourself when you are
  sure. It refuses while a stack still runs from there (add `-stacks`).
- `-print` only shows the commands, `-yes` does not ask.

App data in `/srv/seagull` is always yours to keep or delete.

## Hardening

`NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp` and
`UMask=0022`. The writable paths are `/var/lib/seagull`, the drafts dir
`/srv/seagull/drafts` (`ReadWritePaths=-/srv/seagull/drafts`) and `/etc/seagull`
(`ReadWritePaths=/etc/seagull`, so `seagull app add/rm` can rewrite
config.yaml). The rest of `/etc` stays readable for the secret files. seagull
still never writes bind data under `/srv/seagull` (docker does, as root). The
`-` lets the unit start before the drafts dir exists; create it first (Install),
or restart after.

If you set `drafts.dir` in the config, the unit must list that dir instead.
Add a drop-in with `sudo systemctl edit seagull`; the empty line resets the
list, so the default paths are dropped, and `/etc/seagull` is listed again:

```ini
[Service]
ReadWritePaths=
ReadWritePaths=-/data/drafts
ReadWritePaths=/etc/seagull
```

`sudo systemctl restart seagull` applies it. `serve` logs a warning at start
when the drafts dir is not writable, and a draft create that is refused says
which path to add.

`UMask` is 0022, not 0077. Checkout files and dirs take the umask, and
relative bind mounts of them (`./prometheus.yml:/etc/prometheus/...`) must
stay readable by containers that run as other uids (nobody, grafana 472).
With 0077 they are created 0600, so such a container gets EACCES and
crash-loops.
Sensitive files set their own modes (`.env` copies 0600, bind state, event
history, the socket), so the umask does not need to be strict.

Docker group membership gives
root-equivalent control of the daemon. That is the price of driving docker
from the controller.

## Verify the unit

```sh
systemd-analyze verify deploy/systemd/seagull.service   # needs /usr/local/bin/seagull installed
go test ./deploy/systemd/...                            # hermetic: key directives present
```
