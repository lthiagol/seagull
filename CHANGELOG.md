# Changelog

All notable changes. Format follows [Keep a Changelog](https://keepachangelog.com);
versions are git tags (`vX.Y.Z`).

## [Unreleased]

## v0.18.2 - 2026-12-30

The program is the same as v0.18.0.

### Fixed
- The GitHub release has the binaries, `install.sh` and the container images. v0.18.1 came
  out there without them.

## v0.18.1 - 2026-12-29

The first version on GitHub. The program is the same as v0.18.0.

### Added
- Homebrew, on macOS and Linux: `brew install lthiagol/tap/seagull`
  ([Install](README.md#install) has the tap).

### Changed
- The README is short and has screenshots. The reference is in `docs/`: the TUI and its keys,
  configuration, running on servers, drafts and previews, and adopting a stack.

## v0.18.0 - 2026-12-29

### Changed
- A service that ends with exit code 0 and has no `restart:`, `"no"` or `on-failure` (a
  migration, an init or a backup job) now counts as finished and healthy. A sync no longer
  pulls and runs it again on every poll; a change to its config still runs it.
- Because of that, **give servers a `restart:` policy**: one without it that exits with code 0
  by itself, or when its host reboots, now reads as finished too, and seagull does not start
  it again. What you stop through seagull still comes back when you resume or sync.
- An autoSync app whose apply fails is tried again after 1, 2, 4 and up to 30 minutes, no
  longer every 30 seconds with a full pull. The status keeps the error and says when the next
  try is. A new commit, other pending changes, a manual sync or a resume tries at once.
- TUI: the Overview and the Keys dialog (`?`) respond much faster with many apps, and
  searching a log with very long lines no longer slows it down.
- TUI: the APPS filter works like the other text fields: you type and delete at its end. The
  arrow keys no longer move a caret you could not see.
- Attaching over `ssh://` keeps its connections open between refreshes instead of logging in
  again every couple of seconds. A connection unused for 90 seconds is closed.
- The binaries are 15 to 18% smaller, and the container image ships the smaller one.
- A sync that applies has 30 minutes, image pull included, not 5: an app with large images
  deploys on a slow link too. A check still ends after 5 minutes, and the error says when a
  time limit ended it. `seagull app sync` waits up to 1 hour by default.
- The history of an app, draft or preview that is gone is deleted 30 days after the first start
  of the daemon that finds it gone. If it comes back before that, its history stays.
- An app that uses `include:` or `extends:` has a warning that says what is not compared. A
  file with `include:` whose own services are all turned off by profiles is a load error:
  seagull has nothing to deploy.
- Names of services, networks, volumes, configs and secrets that compose refuses are a load
  error.
- A release publishes nothing until the race tests pass and both container images start, with
  an ssh login to the ssh one.
- Clients and daemons older than 0.10 are no longer supported. Commands to a daemon so old that
  it reports no API number are refused.
- API: a refused `POST /v1/apps` or `/v1/credentials` answers 409 with the check alone: read
  `problems`, as there is no `error` field next to it any more.
- Removed: the automatic move from an `orcops` install. `ORCOPS_STATE_DIR` and the old state
  folder are ignored: seagull starts as a new install and leaves the folder alone. To keep its
  state, move the folder yourself before the first start.
- The demo (mock) host now reports the networks and volumes of apps that are gone, as a docker
  host does.
- The open Docker view no longer makes docker measure every volume every few seconds. Sizes
  are read in the background, at most every 10 minutes, so one shown can be that old, and a
  new volume's size can take that long to show.
- Checking an app with many containers is faster on a remote (`ssh://`) host: they are read
  six at a time.

### Fixed
- `seagull setup`: when an upgrade stopped half way, running setup again now restarts the
  service, and reloads systemd if that was missed. Before, every step showed as done while
  the old version kept running.
- Watching bind-mounted files no longer loads big files into memory, and a named pipe or a
  device among them no longer blocks the app's checks for good.
- A git fetch or first clone that is cut (a timeout, a restart) no longer blocks the app
  for good: seagull cleans up what it left and tries again. A locked checkout is no longer
  reported as "git is unreachable".
- An app you stop or pause stays that way even when the stop fails half way or docker cannot
  be read after it. The error says that the app stays paused until you resume it.
- A paused app is checked after a start until git and docker both answered, and again when
  its host, repo, ref or path changes. It no longer keeps its host shown as unreachable.
- An app that writes into its own small `./` folder in the checkout is no longer recreated on
  every poll. In such a folder only the files git tracks count, and the injected `.env`: a
  commit or a new secret still recreates the service. A bind of the checkout's root itself is
  still watched by content. The upgrade recreates nothing for this; with autoSync off, a
  change of such a folder that was still waiting is no longer listed after it.
- Syncing an app with a paused container no longer fails each time with "cannot start a
  paused container": the sync unpauses it first.
- Stop, start, restart, a discard and a preview's expiry give up after 10 minutes on a
  docker host that does not answer, and say so. Before, the app stayed busy until seagull
  restarted.
- A docker host that hangs no longer holds up config reloads, other drafts or other
  previews. Reading a container's logs or image there ends with an error after 10 and 30
  seconds.
- A draft and a preview made at the same time can no longer get the same name.
- The volumes and networks of an app that cannot be loaded are no longer listed as orphans.
  While an app has never loaded since the start, its host lists none.
- Discarding a draft or preview, or a preview that expires, never takes down a compose
  project that another app owns.
- A draft edit that cannot be saved is no longer lost: seagull keeps the file and says where
  it is.
- Rolling a draft back names the unsealed files it overwrites. One that has to refuse does
  so before it changes a file, and it works when a file became a folder.
- The seal preview shows a small change in a file of any length, and says so when it cannot
  show one. A draft with a `.git` folder in it is refused with the reason; before, the folder
  was left out without a word.
- An app without `ref` now follows the repo's default branch when it changes. Before, it
  stayed on the old one, and failed once that was deleted. If the repo is a folder you work
  in, that is whatever is checked out there: set `ref`.
- A `ref` that is both a branch and a tag is always the branch. Before, the first sync took
  the branch and the next one the tag.
- A tag that is moved upstream no longer makes every fetch of an app without `ref` fail
  ("would clobber existing tag").
- A file edited by hand in the checkout is still reported when the check that found it fails,
  for example on a missing secret file.
- An app now warns when a bound folder is not watched for changes, and says why: over 200
  files or 2 MiB, a link, something seagull may not read, or git could not list it. The
  warning stays while that is so, also for a folder that is big on purpose.
- `seagull setup` keeps the group and mode you give the drafts folder for `drafts.group`, as
  long as others cannot write to it. The README has the command.
- A config.yaml with a second YAML document (after a `---` line) is refused; before,
  everything after that line was ignored.
- `seagull app rm` keeps a commented-out entry above the removed app.
- A preview expiry of more than 3650 days is refused; very long ones became "none" or another
  date.
- With several docker hosts, one that hangs no longer holds up the checks of the others: it
  gets at most 2 of the 4 checks that run at a time. An app moved off it by a config reload
  is checked at once.
- A config reload no longer lets another app take the compose project of an app that took over
  a draft and has its own `name:`.
- After an app moves to another repo, an error of its preview, or of an app that took over a
  draft, no longer names a commit of the old repo as deployed.
- The checkout of an app that is removed or moved while a sync, stop or start of it runs is no
  longer deleted before that has ended.
- The image update check waits for the first check of every app after a start, 5 minutes at
  most. It could run before that, find no images, forget the known updates and wait a day. On
  a new install the first apps are looked up after their first check, not a day later.
- After a rate limit or a network failure, the update check asks for the images it missed as
  soon as it may, or an hour later, not a day later.
- An app that fails to load, or whose containers cannot be read at the moment, keeps its known
  updates.
- A clock that was wrong and is corrected, or a very long wait that a registry asks for, no
  longer keeps the update check off for more than a day.
- An app that was just added takes a sync, a refresh or a pause at once. It was "unknown"
  until its first check.
- A draft file that is not UTF-8 is refused by `seagull draft put` and in an attached TUI. It
  was saved with other characters in place of its bytes.
- An attached TUI waits for a slow host as long as the daemon does, and when it gives up, the
  orphan report is no longer marked incomplete.
- With several daemons attached, a change shows at once, not one read later, and their
  orphans are read side by side.
- One attached daemon, and the commands, refuse a change when the daemon runs another API
  version, as several attached daemons already did.
- `seagull serve` no longer waits up to 5 seconds for unused connections when it stops, and a
  stop that cuts a long request exits with 0.
- `seagull app sync -timeout D` stops waiting after D ("still syncing after D", exit 1); the
  sync goes on in the daemon. D must be more than 0.
- `seagull app sync` right after `app add` waits for the first sync, and no longer says "no app
  named X".
- Wrong arguments and flag values exit with 2, `seagull help` prints the help, and arguments
  after `--` are never read as flags.
- TUI: a terminal that is too small takes no keys, mouse or paste, except `q` and `ctrl+c`. A
  key could act on something that was not shown.
- TUI: `shift+tab` goes back a panel.
- TUI: with several daemons, the credential form asks which one the credential is for.
- TUI: a preview action that fails shows its own error, not the clashes of an older one.
- TUI: a draft file no longer opens in the editor over something else, or twice.
- TUI: the setup checklist no longer says that credentials are missing when they could not be
  read, or when a daemon that may have them does not answer.
- TUI: quitting while the edit of a draft may not be saved yet prints where the edit is.
- TUI: the preview of a seal says when only the last line break of a file changed.
- A failed compose command leaves a short error: the end of its output, where the cause is.
  The app's page and the notifications show the cause too, and a try that fails the same way
  is not reported again because its progress lines differ.
- One very long line no longer empties the history of an app.
- A container that is removed while seagull checks an app no longer fails the check, or shows
  the host as unreachable.
- Services behind an inactive `profiles:` no longer show as missing or degraded, and the action
  dialogs leave their containers out. seagull uses `COMPOSE_PROFILES` as compose does.
- On a remote host, a config or a secret with `file:` from the checkout is refused with a clear
  error, like a bind: the host does not have the file.
- Two apps whose names differ only in characters such as a space and `_` (`my app`, `my_app`)
  no longer share the state of their bound files.
- A port on `[::]` no longer clashes with the same port on an IPv4 address.
- `app add` refuses an app whose compose project another app already deploys. It added it, and
  after a restart the new app could take the project over.
- "Git is back" is told again when a preview whose app left the config, or an app that moved to
  another repo, saw the outage. Such a leftover kept the repo's host down for good.
- An app no longer starts paused because an app that left while its draft was discarded was.
- State and config files are synced to disk when they are written, so a power cut no longer
  leaves an empty or partial one that stops seagull from starting.
- When `updates.json` cannot be read, seagull leaves it alone and keeps that run's update checks
  in memory. It used to overwrite the file.
- The Frappé theme's text (and dimmed text) has the palette's own colours.
- The seal dialog masks a value that an older daemon's error quotes, as the draft's page does.
- `:latest` no longer moves back when an older version gets a later fix.
- The README, `seagull -h` and the agent skill match what seagull does: orphans, keys, routes,
  the event history, `app set`, `app sync` and `preview`.
- A check that finds nothing new no longer resets the checkout or rewrites the app's
  bind-file state, and the git log that grew on every check is gone.

### Security
- A draft file with a crafted name could be sealed as a `.env` that the preview did not show.
  Names with a backslash are now refused.
- Draft errors (seal preview, seal, create note) no longer show secretEnv values: a compose
  `name:` made from one is masked, and so is a value that starts with another one. Errors
  everywhere also mask a value with a quote, a backslash or a line break.
- `seagull setup` refuses a config file or secrets folder that is swapped for a link while it
  waits for your answer.
- The `app`, `draft`, `preview`, `cred`, `settings`, `setup` and `uninstall` commands no longer
  print terminal escapes that come from a repo, the daemon or docker. `draft cat` still prints
  the file as it is.
- An unfinished terminal escape in a name can no longer hide the text behind it, in the
  commands and in the TUI.
- Compose and `.env` files have limits, so a small file can no longer use up the memory or the
  CPU: 1 MiB, 16 MiB with variables and YAML aliases written out, 100 nested expressions,
  1,000 keys in one mapping and 50,000 published ports.
- The `secretEnv` copy is always a file with mode 600: a `.env` the repo tracks no longer
  leaves the secrets readable by others, and a symlink in the repo can no longer send them
  to a file outside the checkout. A container that reads `./.env` as another user loses
  access to it at its next start; use `env_file` or `environment` instead.

## v0.17.0 - 2026-12-29

### Added
- Events tell how long a sync, check or action took, and whether someone asked for it or
  seagull did it on its own. The TUI shows both, also after a restart, and says since when
  a running one runs. An older daemon does not send them: the TUI leaves them out.
- TUI: a clash is listed as what it is about, what else uses it and how to fix it. Pending
  changes show the image of a service to be created, mark its lines in the compose file, and
  tell a variable or label that is added (`+`) from one that changes (`~`). A draft's page
  names its secret env file.
- TUI: a host's page tells when its orphans were scanned and which notifications its daemon
  sends; the Docker view tells when a volume or network was made; a draft's files show their
  number of lines.
- TUI: a container's page shows the command it runs, with secrets masked, and its CPU, memory,
  network and disk use. They are read every 5 seconds, only while the page is open.

### Changed
- TUI: large terminals get a layout of their own. From 220x50 the events are a
  full-height column on the right; from 120x50 they take a quarter of the height
  (`-`/`+` change it). Smaller terminals keep one column and the tabs.
- TUI: a click on an event, `j` and `k` no longer scroll the events when the row is
  already visible. `pgup`/`pgdn` there move by half the panel.
- TUI: dialogs open over the page, dimmed, with one frame: the title on the border,
  the keys on the last line (they can be clicked), a red border when something stops
  or is removed. Text that does not fit scrolls with `pgup`/`pgdn` and the wheel.
- TUI: `s` pressed while seagull runs its routine check of the app is no longer refused: the
  sync starts when the check ends. Other keys say what they wait for.
- TUI: each panel shows its own keys at the right of its bottom border, and only those that do
  something now. The key bar keeps the keys that work everywhere: next panel, host, Docker
  view, back, palette, keys and quit. `?` still lists every key.
- TUI: the Overview starts with what needs attention: every problem with its host and
  reason, worst first, then the newer images. The cursor starts on the first problem;
  `enter` opens it, and `s`, `r`, `a` and `P` act on the selected app. This replaces
  the ALERTS box of the sidebar.
- TUI: the status filters are all, problems, updates and paused (`f` steps through
  them); problems replaces drift and errors. On terminals of 50 rows and up a filter
  narrows the Overview's table of apps too.
- TUI: a daemon with one host takes one row in the sidebar instead of two, events name
  the host with the app and show the date when it is not today.
- TUI: "last sync" now is the last sync that changed something or that was asked for;
  before, it was the time of the last check. An app's page shows both.
- TUI: an app is one page on terminals of 120x50 and up, with no tabs: its state, repo
  and commit, the error, the pending changes (live now next to what git says), the
  containers and the compose file with the changed lines marked. `1`, `3` and `6` jump
  to its parts, `/` searches the compose file. Smaller terminals keep the tabs.
- TUI: next to an app's page are its activity, which is its events and your own
  operations in one list, and the log of the selected container. They replace the Events
  and Ops tabs; on smaller terminals they are the tabs Activity (`2`) and Log (`5`).
  Without an app open, `5` lists every operation, as before.
- TUI: a container's page is its log over the whole main panel, with the container and
  its image beside or below it (above it on smaller terminals). `/` searches the log,
  `n`/`N` step through the matches, `G` goes to the newest line. The log keeps its place
  and its pause between the app's page and this one.
- TUI: a host has its own page: status, its apps, what Docker holds there (with what is
  unused and the space it takes), orphans, and the host's activity. enter on a host opens
  it, from the sidebar, the Overview or the palette, and so does `4`; `esc` goes back to
  the Overview.
- TUI: the Docker view is a table instead of a tree: containers, images, volumes and
  networks of every host, each on its own tab (`←`/`→`), and below the containers what no
  container uses. `f` hides what seagull manages and `/` searches. The selected
  container's facts, stats and log are beside or below the table.
- TUI: when Docker on a host cannot be read, the Docker view and the host's page keep the
  last list, with its time and the error.
- TUI: a draft has its own page: what changed since the last seal as a diff, its files
  and its seals, with the activity and the log beside it. `e` and `R` act on the
  selected file or seal. The page hides env files, and in a compose file
  every value but those of harmless keys such as `image` and `ports`; `S` shows them. `S` seals in one step: the diff and the message together.
- TUI: a preview's page starts with what blocks its sync, whether it was ever deployed
  and when it goes away (in yellow in the last hour), and lists its clashes before the
  pending changes. `enter` on a preview in APPS opens its page.
- TUI: the actions menu lists only what can run now, with a cursor; the question before
  a stop names the containers; an event and an operation open in one dialog, with a
  table of what changed, `n`/`p` for the next and previous one, `enter` for its app and
  `s` to sync again after a failed sync.
  The operation of `P` is called hold or resume, no longer pause.
- TUI: `ctrl+p` is "Go to or run": apps, drafts, previews and hosts with their state, what
  works on the selected app, and seagull's own commands, in groups.
- TUI: `?` lists the keys in groups, what works now bright and the rest dimmed; `/` searches
  it, and only `esc`, `q` or `?` close it.
- TUI: the sidebar menu (`M`) is gone, and so are `H` and `L` for the previous and next
  screen: use `ctrl+p` and `←`/`→`. `L` follows the log.
- TUI: a message in the top bar that has no room is shortened instead of left out; a click
  on it, or "Read the last message" in `ctrl+p`, shows all of it.
- TUI: a held or doubled `enter`, or a double click in `ctrl+p`, no longer answers the
  dialog that the first one opened.
- TUI: the forms have one look: the field with the focus is filled, a choice shows what
  else it can be, and the end of a long value stays in sight. Adding an app shows what the
  check found under the form, and saving no longer asks to type the name; removing and
  discarding still do.
- TUI: a publish is listed in OPERATIONS and ends in a toast, also when its dialog was
  closed; the entry to paste is in the operation's dialog. A held `enter` no longer saves
  an app or a credential before its check could be read.
- TUI: with a host or DRAFTS selected in APPS, the keys that act on an app do nothing.
  Before, `s` there synced the first app below it.
- TUI: the rows of buttons under an app and a container are gone; the key bar lists the
  same keys.
- TUI: containers read "unknown", not "none", for an app whose last check failed or that
  was never checked.
- TUI: the Overview shows its hosts in a table instead of cards, with each daemon's
  version and git interval. Terminals of 50 rows and up get a table of all apps too.
  The Sync, Refresh, Actions and Pause buttons are gone from it: no app was selected
  there.

### Fixed
- An app stopped or paused from the TUI, or put on hold with `P`, stays that way when seagull
  restarts. Before, the hold was lost, and an app with autoSync was started again. After a
  restart such an app is checked once, so that it still shows its state.
- A value from an app's `secretEnv` file that stands in a command with nothing that marks it
  as a secret (`command: ["serve", "${TOKEN}"]`) is now masked in the pending changes and in
  the history too, also after the file changed. Histories written before keep what they have.
  The error of a preview that cannot be made masks these values as well.
- A clash over a bind mount now advises a folder of its own outside the checkout, or a
  read-only mount. It used to advise a `./` path, which is inside the checkout: seagull
  replaces that folder, and a remote host does not have it.
- Errors about a compose file no longer quote its values, such as a variable's default:
  they are kept as events and sent as notifications. An error in a `${...}` expression
  now says its line.
- TUI: a key no longer acts on another app than the one you picked: a click on a draft,
  a preview or an event selects its own app, and when the selected app's host leaves the
  config, or a change makes it stop matching the filter, nothing stays selected.
- TUI: the top bar and the key bar keep their background across the whole row, a
  selected row in the Docker view is highlighted without a gap, and the top bar
  lights only the view on show.

## v0.16.0 - 2026-12-28

### Added
- A git interval for every app: `interval:` at the top of config.yaml,
  `seagull settings -interval 15m`, or `i` in the TUI, which also sets one app's.
  `seagull app ls` shows each app's own interval.
- `seagull-ssh` reads the public keys that may attach from `SSH_PUBLIC_KEY` and any
  other variable whose name starts with it (`SSH_PUBLIC_KEY_2`,
  `SSH_PUBLIC_KEY_LAPTOP`). `AUTHORIZED_KEYS` still works.
- An MIT license.

### Changed
- Git is fetched every 30 minutes by default, not every 30 seconds. Containers are
  still checked every 30 seconds, now also for an app with a longer `interval`, and a
  manual sync or refresh fetches at once. A preview uses its app's interval. An app
  with `interval: 30s` in the config keeps it: delete the line to use the new default.
- `install.sh` and `deploy/container/compose.yaml` point at GitHub by default, where
  seagull is not published yet. Until it is, set `SEAGULL_URL` and `SEAGULL_TOKEN` for
  the installer, and your registry's image addresses in the compose file. The
  installer no longer asks for a token.
- The Go module is `github.com/lthiagol/seagull`.

## v0.15.1 - 2026-12-27

### Fixed
- Two apps can mount the same host folder when at most one of them writes to it: a
  media folder one app fills and another reads, or `docker.sock` read-only. Adding
  the second app was refused.
- The setup checklist says that `sudo seagull setup` is not for a container.

## v0.15.0 - 2026-12-26

### Added
- The container prepares itself: on the first start it writes a config with one
  host and no apps, and the folders it needs. An install is the compose file and
  the registry login, with no command to run on the host. An existing config is
  never touched.

### Changed
- `deploy/container/compose.yaml` is shorter: `SEAGULL_DIR` sets every path.
  Compose files from before keep working.

## v0.14.0 - 2026-12-25

### Added
- An ssh container next to seagull's (`seagull-ssh`, in the same compose file), for a
  host whose own ssh is no use, such as a NAS. The TUI attaches with
  `ssh://seagull@HOST:2222`. A key reaches seagull's socket and nothing else.

## v0.13.1 - 2026-12-25

### Fixed
- A service with `volumes:` and a `configs:` or `secrets:` entry from a `file:` no
  longer shows its volumes as drift after every sync.

## v0.13.0 - 2026-12-25

There is no 0.12.0: it only had release candidates, and their changes are here.

### Added
- `seagull serve` as a container, for hosts where a systemd unit does not fit
  (a NAS): `make image`, a compose file and a guide in `deploy/container/`. It
  refuses to start when its checkouts or drafts have another path on the host,
  since `./` binds would then mount empty folders.
- CI publishes that image for amd64 and arm64 to the Gitea registry on each
  release tag.
- `make build-daemon` builds `bin/seagull-daemon`, seagull without the TUI
  (13 MB, not 24), for servers you only attach to. `serve` and the other
  commands are the same; `setup` needs `-yes` or `-print`.
- `volumes:` entries in long syntax (`type: bind`, `volume`, `tmpfs` or `image`).
  An app with one failed to load.
- Release binaries: CI publishes each tag as a Gitea release with the full build
  (Linux, macOS), the daemon build (Linux) and checksums. `scripts/install.sh`
  installs the TUI, the daemon or both from it.
- `sudo seagull uninstall` removes the systemd service and the binary; containers,
  config, secrets and state stay. `-stacks` also takes down the stacks seagull
  deployed (never their volumes), `-purge` also moves config, secrets and state
  aside and removes the user, and `-print` only shows the commands.
- A change in git to the content of a file named by `env_file`, `label_file`, or a
  config's or secret's `file:` is drift, and a sync recreates the services that use
  it. Only files in the app's repo (relative paths) are watched.

### Fixed
- Times from a server in another timezone show in your local time (TUI,
  `draft ls`, `preview ls`). They showed in the server's.
- `seagull --attach A --attach B` (with spaces, as documented) works; only
  `--attach=A --attach=B` did.
- Ports: overlapping host ranges, and explicit `0.0.0.0` and `::` bindings on one
  port, no longer show as drift after a sync.
- Compose files are read the way `docker compose` reads them: commands with line
  breaks or escapes, unquoted numbers and dates in `environment` and `labels`,
  `${A-b:-c}` defaults, `<<` in `depends_on` and `networks`, duplicate ports, and
  `.env` values over several lines. Apps that showed drift for these no longer do.
- Volumes: a trailing slash (`./data:/data/`, `/srv/x/:/x`) and two entries for one
  target no longer show as drift after every sync.
- An edit in git of a mounted file named without a path (`.htpasswd:/x`) is applied.
- A secret over several lines is masked in error messages line by line too.
- TUI: while a daemon restarted, the selection could jump to another app, even on
  another server, and the next key acted on that one. Now no app is selected
  until the one you were on is back.
- TUI: an event that ended in `ok` or `error` (a config reload, a pause) no longer
  shows as `UNKNOWN`.

### Upgrade note
- The first check after the upgrade records the `env_file`, `label_file`, config and
  secret files as they are. Where one changed since the app's last deploy, run
  `docker compose -p PROJECT restart SERVICE` for a config or secret, or commit
  another change to the file: a sync alone sees nothing to do.
- A malformed `${...}` (such as `${A` without the `}`) or an unclosed quote in
  `command:` or `entrypoint:` is now an error, as in `docker compose`.

## v0.11.0 - 2026-12-24

### Added
- A service that seagull has not applied yet (a stack it adopts, or the first
  pass after this upgrade) shows as not verified. The next sync checks it with
  `compose up`, without pulling: compose keeps a container that matches.

### Fixed
- A commit that changes any service key is now drift and gets deployed. Before,
  `mem_limit`, `cpus`, `user`, `privileged`, `security_opt`, `healthcheck`,
  `logging` and others showed Synced and never reached the container.
- Removing `ports:`, `command:`, an env variable or a label from the compose
  file is now drift too.
- A changed top-level `configs:` or `secrets:` definition recreates the services
  that use it.

### Upgrade note
- On the first sync after the upgrade, each autoSync app deploys the changes
  that earlier versions missed. That can recreate its containers once.

## v0.10.0 - 2026-12-24

### Added
- The config's `memory:` block sets THP, GC percent, procs and the memory limit.

### Changed
- The snapshot leaves out env, labels, commands and entrypoints, which no client
  shows: about 77% smaller at 100 apps.
- The TUI uses about 2.4 MB less memory.

### Fixed
- A compose command or credential check that times out no longer waits for
  its helper processes (ssh, plugins) to exit.

## v0.9.0 - 2026-12-24

### Changed
- Event history reads use far less memory with many apps.
- The TUI re-reads only what changed: lower CPU and memory with many apps.
- Smaller footprint: on Linux THP is off, GC runs at 50% and procs are capped
  at 2 (env overrides in the README's Memory section); `make build` is static.
- Polls run at most 4 at a time; manual syncs never wait behind them.

### Fixed
- A host is marked unreachable only when its runtime cannot be reached, not
  when an app's error text mentions "observe".

## v0.8.1 - 2026-12-23

### Changed
- An app in Error keeps showing the revision its containers still run
  (`seagull app ls` REV) instead of `-`; `seagull app sync` prints
  `NAME: Error / HEALTH, still running REV`. The failed pass's event still
  names no revision.

### Fixed
- `seagull app set -interval 1m` (and `app add`) write `interval: 1m` to the
  config, not Go's `1m0s`.
- `seagull app set -autosync` shows at once in `app ls` and the TUI, not after
  the app's next pass.
- `seagull app ls` shows a paused app's AUTOSYNC as `on (paused)` or `off (paused)`.
- In the TUI, a, P, s or r on an app mid-pass says a command is still running
  instead of doing nothing.

## v0.8.0 - 2026-12-23

### Added
- `GET /v1/inventory?host=H` lists everything on a host: every container in
  any state, its images, volumes and networks with who uses each and an unused
  flag, and each container's owner (app, draft, preview, other compose project
  or standalone). No env value or label is served.
- `GET /v1/hosts/{host}/containers/{id}/logs?tail=N` and `.../stats` read any
  container of a host by ID or name, managed or not: its log lines, and one CPU
  and memory sample of a running one (a stopped one is 409). Anyone who can
  reach the socket (root and the `seagull` group) can read every container's
  logs on the host, not just an app's.
- The TUI's `d` (or the Apps / Docker tabs in the top bar) shows each host's
  containers by owner, with its volumes, networks and images: who uses each,
  what is unused and which images have an update. Read-only; enter on a
  seagull container opens its app in Apps; a container's detail shows its CPU,
  memory and last log lines, refreshed every 5s.

## v0.7.0 - 2026-12-23

### Added
- The TUI's `,` opens a setup checklist: git credentials, the first app,
  notifications and the service install, each done or marked as needing you.
  It opens by itself once, when a fresh install has no app and no credential.
- `sudo seagull setup` installs or upgrades the systemd service step by step:
  each pending step shows its commands and runs on `y`, done steps are ✓, and
  it ends with the service answering (an optional git token last);
  `seagull setup -print` lists the pending commands without running them.
  It readies an existing `/var/lib/seagull` before the first start (and
  refuses while `data/` is under it), and renames an old `seagull.yaml`. A
  wedged service (active, socket silent) gets a restart; `q` while a command
  runs waits for it to finish.
- The TUI's `M` turns the APPS panel into a menu of the palette's commands,
  grouped as Apps, Sync, Credentials, Setup and Settings: enter runs one on the
  row selected before `M`, esc goes back. On a narrow screen `M` opens the
  palette.

## v0.6.4 - 2026-12-23

### Added
- Git credentials can be listed, added, replaced and removed over the socket;
  seagull tests the token with `git ls-remote` and writes the token file.
- `seagull cred ls|add|rm` manage git credentials from a terminal: `add` asks for
  the host, username and token (typed without echo), checks the token and asks
  before replacing an existing one; `-token-stdin` pipes the token instead.
- `seagull app ls` shows the revision each app's last pass loaded (REV, 7
  characters) and the age of that pass (LAST SYNC: `12s ago`, `never`).
- The TUI's `C` screen lists, adds, replaces and removes git credentials (the
  token is masked).
- `seagull app set NAME [-autosync on|off] [-interval D]` changes a config
  app's autoSync or poll interval in config.yaml and reloads; `seagull app sync
  NAME` syncs it now, waits for the pass to end and prints its state, exiting 1
  when the sync failed, the app is paused or the pass outlasts `-timeout` (10m).
- The TUI's `A` turns a config app's auto-sync off at once, or on after a y/n
  that names the host; it says so on a preview's row, which has no toggle.

### Changed
- `seagull version` is a subcommand, printing what `-version` prints. A wrong
  argument count or a missing required flag in `draft`, `preview` and `app`
  prints the command's usage after the error and exits 2. Unknown commands
  and bad flags in `draft`, `preview` and `app` also exit 2 (they exited 1).
- A sync's history entry and log line name the revision it read and the services
  it applied (`applied 2 change(s) at 13b390d: api, web`). `seagull app add`
  shows a service with no containers yet as `create api (no containers yet)`.

### Fixed
- An app add refused over the socket shows its whole check in the TUI (services,
  clashes, notes, every problem), not one error line.

## v0.6.3 - 2026-12-23

### Added
- Stale checkouts under `repos/` are removed: a checkout no configured app or
  preview owns goes once no container bind-mounts it (checked each minute). One
  a container still binds stays and is listed in the orphan report.
- `seagull app add|rm|ls` add and remove config apps over the socket. An add
  is checked first (clone, compose, clashes, a dry diff, secretEnv readable),
  refused on any problem, and live at once with autoSync off; a remove leaves
  the stack running. Names follow the draft rule (a-z, 0-9, -); adding a
  project that already runs unowned on the host adopts it, and the check says
  so. secretEnv values are masked in the check. The API is
  `POST /v1/apps/check`, `POST /v1/apps` and `DELETE /v1/apps/{app}`.
- TUI: `I` adds an app (the form, then the check, then type its name to save)
  and `X` removes a config app (type its name). Both are in `?` and the palette.

### Changed
- While git is unreachable, an app that has a checkout shows Sync and Health
  from it, with the fetch error as a warning instead of a failure, and nothing
  is applied. Auth, missing-branch and missing-repo errors still fail the app.
  ntfy sends one message per repo host when git goes down and one
  when it is back, instead of a "failed" per app.
- A config key seagull does not know is an error, naming the line and the key
  (`secret_env:` for `secretEnv:` used to be ignored). `serve` keeps the
  running config on a reload that hits one.
- The unit may write `/etc/seagull` (config dir 0770, config.yaml 0660, group
  seagull) so `seagull app add/rm` can edit config.yaml. Upgrading needs the
  two chmods and the unit reinstall in deploy/systemd/README.md.

### Fixed
- Repo URLs shown in errors and status mask query values and fragments
  (`?private_token=***`), as they already masked userinfo.
- Quitting an attached TUI (or losing the ssh link) mid-sync no longer aborts
  the deploy on the server; it finishes, and the result is in the history.
- An autoSync apply that leaves the same changes pending is not repeated on
  every poll: the app warns "compose did not apply" until the pending changes
  change, and a manual sync still applies.
- Publishing a draft to a private `https://` repo authenticates with the
  host's `git.credentials` entry, like sync; without one, the error says how
  to add it.
- A secretEnv value that compose echoes in an error no longer reaches the
  status, the history or ntfy: it is shown as `***`.
- The TUI no longer flickers idle between a sync and the sync queued behind
  it, and no lifecycle action can slip in between the two.

## v0.6.2 - 2026-12-23

### Changed
- TUI frames cost a fraction of before: the sidebar rows are built once per
  change, long tab bodies (Events, Compose, Container) draw only the visible
  lines, and theme styles, the mascot and line widths are not recomputed.
- `make gate` runs the tests under the race detector (`make test-race`), so
  a data race in the concurrency paths fails the gate.
- The TUI test suite runs in about 2 s (was about 12 s): the spinner timer is
  shortened in tests too, and the import boundary check covers sub-packages.
- Each refresh scrubs the event history without reflection, and clean text
  from the backend is not copied: a refresh allocates under a third of the
  bytes it did before.

### Fixed
- Apps no longer poll in the same tick forever: each app's next poll falls at a
  stable offset inside its interval (from its host and name). A new, changed or
  triggered app is checked at the next tick, then at its offset.
- Lifecycle actions (stop, start, restart, pause, unpause) use the checkout
  on disk: no git fetch or reset, so they work while the remote is down and
  keep an edited bind file's "edited on disk" report. No checkout yet: sync first.
- The orphan scan (per host, in parallel) and the update check's image
  inspect time out after 30 s; a scan still running skips the next tick, and
  a host that fails keeps its last orphan entries.
- A queued autoSync pass is dropped when a reload turned autoSync off or
  removed the app; a queued manual sync still runs.
- The status snapshot masks secrets in a service's command, entrypoint and
  labels, as it already did for env: a `${VAR}` secret there no longer
  reaches a socket client in plain text.
- A missing draft file answers 404 and is no longer logged at ERROR.
- The unused `before` parameter of `/v1/events` is removed; old clients that
  still send it get the newest events, not a 400.
- `serve` no longer dies on a SIGHUP during startup: the handler is
  registered first, and the early HUP becomes one reload.
- One config edit plus `systemctl reload` reloads once, not twice, and an
  edit made during startup is applied.
- A config with an app missing its name, host or repo, or a host missing its
  name, is refused at load, naming the field.
- No more permanent false drift from compose semantics: `.env` follows
  compose's dotenv rules (`export`, inline ` #` comments, `${VAR}` expansion),
  a null `environment:` mapping value comes from the environment,
  `restart: on-failure:N` matches docker, and `.`, `..`, `~/` volume sources
  are binds.
- An ssh:// attach times out a stuck connect after 10s and a silent link
  after about 45s (ConnectTimeout, ServerAlive), so an unreachable host no
  longer holds its ssh processes for hours.
- Git calls for publish and sync run in their own session: a host-key or
  passphrase prompt fails at once with ssh's error, not a two-minute hang.
- Publish refuses a local repo owned by another user under every path git
  opens (`dir.git`, `dir.git/.git`) and refuses `~/` URLs.
- TUI: the sidebar selection follows its app when rows change (filter, heal,
  reload), so keys no longer act on a neighbour; a command whose follow-up
  read fails is OK, with the read error shown apart; draft and preview
  results keep the single snapshot read and are scrubbed of escapes.
- TUI: pasted text reaches the focused field (filter, forms, palette, compose
  search); a draft form that loses its host refuses the create instead of
  panicking; a clash list waits for the open overlay instead of replacing it;
  the wheel and keys follow the overlay on top; `m` says what it did.
- The docker runtime keeps one API client per host instead of one per call,
  with a pool of at most 8 connections kept for 90s: on an ssh:// host, polls
  reuse those ssh sessions and the API version is negotiated once, instead of
  an ssh session and a `_ping` per call. A connection failure or a version
  refusal drops the client and the next call rebuilds it. A hung daemon no
  longer blocks other calls past their own deadline. A reload closes the
  client of a host it changed or removed.

## v0.6.1 - 2026-12-22

### Fixed
- A local repo owned by another user now clones and fetches under
  systemd: the `safe.directory` trust is passed to `git-upload-pack`, which
  git starts with the parent's `-c` config cleared (git 2.47).
- Draft publish to a local repo owned by another user is refused up front
  with a hint (publish to a repo seagull owns, or over https): a push there
  would let its owner run hooks as seagull or redirect writes through
  symlinks. Before, git refused it with "dubious ownership".

### Changed
- The systemd unit serves on `/run/seagull/seagull.sock` (0660, group
  `seagull`): members of the `seagull` group can use the CLI and TUI without
  `sudo`. Reinstall the unit when upgrading. New `serve -socket-mode`.
- A CLI user who may not open the service socket gets an error naming it
  and how to get access, not the path of their own socket.
- The event, log and ntfy summary of an OutOfSync app names its first
  pending changes (`1 pending change(s): web · ./hello.txt edited on disk`).

## v0.6.0 - 2026-12-22

### Added
- `git.credentials`: a username and token file per host for private
  `https://` repos. The token is read at each fetch, never stored; a private
  repo without one fails with a hint.
- Adopting a stack another tool deployed: the first diff says its bind
  sources move to seagull's checkout, and the status warns while its
  containers name another working dir. README: "Adopting an existing stack".
- CLI commands (`draft`, `preview`, the default attach) fall back to the
  system socket `/var/lib/seagull/seagull.sock` when the user has none.

### Fixed
- A git-tracked bind file edited in the checkout is now drift: the poll's reset
  hid it while the container kept the edited copy. A sync recreates the service.
- Drafts failed under the systemd unit (read-only file system): the unit now
  has `ReadWritePaths=-/srv/seagull/drafts`, serve warns at start when the
  drafts dir is not writable, and a refused create says which path to add.
  **Reinstall the unit** when upgrading a systemd install.
- Health is `Unknown`, not `Missing`, when a pass failed before live state
  was seen (e.g. the repo could not be fetched).
- A local repo owned by another user clones and fetches again (no "dubious
  ownership" error): `safe.directory` is passed to git for that repo only.

### Security
- The snapshot (`GET /v1/snapshot`, what `--attach` streams) no longer carries
  env values: desired and live env keys stay, every value is masked.

## v0.5.1 - 2026-12-20

### Fixed
- Draft seal times rendered in the machine's time zone, unlike every other
  time in the TUI, which made the draft screen tests fail in CI (UTC).

## v0.5.0 - 2026-12-20

### Added
- **Several daemons in one TUI**: `seagull --attach` repeats (`--attach A
  --attach B`, or `--attach NAME=TARGET` to name one), or the config's
  `attach:` list names them (a name per daemon, defaulting to the ssh host,
  `local` for a socket). A plain `seagull` on a
  machine with no hosts or apps attaches to that list. The TUI groups daemon,
  host, app; the top bar shows each daemon's state; a daemon that stops answering
  greys its cards and refuses its actions while the others work. Every action
  goes to the one daemon that owns it. A server's snapshot now reports its API
  generation and version; a daemon on another generation is refused for actions.
- **Branch previews**: another branch of an app's repo runs beside the app as
  its own app and project (named `APP-BRANCH` by default, the project is that
  name whatever the compose `name:` says). `W` in the TUI, or `seagull preview
  new APP BRANCH [-name] [-host] [-expire D] [-app-secret]` (and `seagull
  preview ls`), creates one, after a check that the branch exists and its
  compose file loads; creating deploys nothing. The clash check runs at create
  and before every sync, and a blocking clash refuses the sync with its list.
  New commits on the branch show as drift until a person syncs. Expiry (`24h`,
  `7d`, or none, changed with `E`) takes the project down, volumes kept;
  `D` discards with the typed name. A preview whose app leaves the config keeps
  running with an error status and can be discarded. Stored in `previews.json`
  in the state dir.
- **`seagull skill`**: prints an agent skill document (how to use seagull:
  safety rules, config lookup, commands, the local API routes, TUI keys);
  writes nothing. `seagull skill install claude|opencode|grok|pi|all
  [-project] [-force]` writes `seagull/SKILL.md` into the agent's skills dir
  (`$XDG_CONFIG_HOME` and `$GROK_HOME` honoured); `-force` replaces only a
  file seagull generated, symlinks are refused. `seagull skill uninstall
  AGENT|all [-project]` removes only seagull's files. Top-level `seagull --help`
  ends with a pointer to `seagull skill` for agents.
- **Drafts**: a stack that is not in a repo yet. `seagull draft ls|new|files|
  cat|put|rm-file` (CLI) and the TUI's DRAFTS group edit its working folder
  under `drafts.dir`; sealing (preview, then a one-line message), rolling back
  to a seal and discarding are TUI-only, and the API has no route for them.
  A seal is a git commit of the folder in the draft's store; it commits the
  bytes previewed (a changed folder or a second seal from one preview
  refuses). The draft syncs like a repo app: autoSync is off until turned on.
  Keys: `n` new, `e` edit a file, `S` seal (diff preview), `R` roll back
  (type the name), `A` auto-sync, `D` discard. A compose `name:` other than
  the draft's is refused. The `drafts:` config block sets the folder root and
  an optional group; a change there needs a restart.
- **Drafts publish and handover**: `B` in the TUI pushes a sealed draft's
  history (full or squash) to a git repo under a branch and folder, never
  forcing, and shows the `apps:` entry to paste into the config. An app with
  the draft's name that runs the published repo takes the draft over with an
  empty first diff and no container recreated; the draft is then read-only.
  A non-matching app of that name is blocked with an error status. Discarding
  a handed-over draft leaves its containers running while the app is in the
  config; once the app has left it, discarding stops them (volumes kept). The
  handover is kept in the registry. A compose project is owned by one app or
  draft per host: a second app that loads it is refused (`project X owned by
  Y`), and a draft is refused when another app holds its project. Publish cuts
  off a remote that does not answer after two minutes and refuses branches
  git does not take as branches, HEAD or refs/ names, and repo URLs with a password, token or
  query string.
- **Drafts from an app**: `seagull draft new NAME -from APP` and `F` in the TUI
  copy an app's folder at its deployed revision (never `.env*`, never outside
  the compose file's directory) into a draft that runs beside the app. The copy's
  compose `name:` becomes the draft's name; `-app-secret` references the app's
  secretEnv read only. The create result and the seal preview list clashes with
  the apps on the host: fixed container names, published host ports, absolute
  bind sources, external volumes and Traefik routers or Host rules are blocking
  (the seal refuses until renamed); a shared external network is only listed.

### Changed
- The sidebar gull dresses as a pirate: a charcoal tricorn with gold trim, a
  red bandana and a gold hoop earring. MINE! opens its beak wide; puzzled
  looks at you.

### Fixed
- The config lookup reports a default config this user cannot read (the
  systemd install's `/etc/seagull`) as permission denied instead of "no
  config file found"; `--attach` still starts on UI defaults. `make run`
  uses the binary's lookup unless `./seagull.yaml` exists.

## v0.4.0 - 2026-12-20

### Added
- **Image update check (report only)**: once a day (config `updates:`,
  jittered, 24h default, at least 1h), the controller asks Docker Hub for newer
  images: a newer patch of a pinned tag, or a moved floating tag's digest.
  Digest-pinned images and other registries are skipped; nothing is pulled or
  changed. Shown on the sidebar app, the service's container row, the app
  detail and the host card; `U` checks now and `POST /v1/updates/check` does
  the same. Each update is reported once to ntfy (new `update` event, on by
  default) and to the app's history. Results persist in `updates.json` under
  the state dir. Live reload applies the block.

## v0.3.0 - 2026-12-19

### Added
- **Live config reload for `seagull serve`**: the config is reloaded on
  SIGHUP and when the file changes (stdlib poll every 2 s, one reload per
  save, rename-replace handled; `--no-watch` turns the watch off). An invalid
  file keeps the running config, logs an ERROR and records one event per
  distinct error. Apps, hosts, the notify block and `tui.serious` apply
  without a restart; removed apps keep their containers (orphans). The unit
  gets `ExecReload=/bin/kill -HUP $MAINPID`, so `systemctl reload seagull`
  works. See the README, "Config reload".
- **Config file lookup and `seagull init`**: without `-config`, seagull reads
  `$SEAGULL_CONFIG` (must exist if set), then `$XDG_CONFIG_HOME/seagull/config.yaml`
  or `~/.config/seagull/config.yaml`, then `/etc/seagull/config.yaml`; `-config`
  always wins and `seagull -h` lists the order. `seagull init [-path FILE]
  [-force]` writes a commented starter (0600 in a 0700 dir; `-force` keeps
  `FILE.bak`) with `CHANGE-ME` placeholders that seagull refuses until edited.
  `-host-name`, `-docker`, `-app-name`, `-repo` and `-path-in-repo` prefill
  them. `serve`, `notify-test` and the TUI use the lookup; `--attach` uses it
  for theme and icons and runs with no config. The systemd unit now uses
  `-config /etc/seagull/config.yaml`; an install with `seagull.yaml` renames
  it (see deploy/systemd/README.md).
- **Attach over ssh**: `seagull --attach ssh://[user@]host[:port][/socket]`
  attaches the TUI to a server on another machine. Each connection runs the
  system `ssh` (keys, `known_hosts` and ssh config apply; `BatchMode`, no
  prompts) with `seagull dial-stdio` on the remote, which relays to the serve
  socket. `--remote-bin` (or `?bin=`) names the remote command. ssh errors show
  with credentials masked, length-capped; quitting the TUI kills its ssh. Setup
  for the systemd unit is in deploy/systemd/README.md. Hidden subcommand:
  `seagull dial-stdio [SOCKET]`.
- **Warnings in the TUI**: an app's advisory warnings (e.g. a bind mount under
  the seagull state dir) show as a ⚠ marker on its APPS row, as a WARNINGS
  section in the app detail, and as a count on the host card ("1 warning",
  "1 warn" when the card is narrow). Warnings are not drift.
- **ntfy notifications**: an optional `notify.ntfy` block (server, topic,
  `token_file`, events) posts to ntfy. Drift detected (once per drift), sync
  failed or degraded, and drift healed by a sync; a git-driven deploy and
  every poll stay silent. Titles carry the gull's mood (plain with
  `tui.serious`). Sent from a bounded queue by a worker (10 s timeout, 3 tries,
  drop-oldest when full, 5 s drain on shutdown); `run` and `serve` send them,
  `--attach` does not. The token file must be 0600-style (no group or other
  bits) and is never logged. Check with `seagull notify-test -config FILE`.
- **Gull moods**: the sidebar gull has four moods. Content by default;
  side-eye when an app in scope has pending changes; puzzled (head tilted, a
  yellow `?`) when one has an error or is degraded; MINE! (beak open) while a
  heal toast shows. Puzzled beats MINE!, which beats side-eye. Serious mode
  keeps the content gull. Event log lines carry `gull=MINE!` for a sync that
  applied changes and ended Synced, and `gull=SQUAWK!` for an error or a
  degraded app. Serious mode drops the field; `-serious` also applies to
  `serve`.

### Changed
- `seagull serve` no longer exits on SIGHUP; SIGHUP now reloads the config.

## v0.2.1 - 2026-12-19

### Fixed
- **ssh:// docker hosts can be observed**: the Engine API client now dials
  through the docker CLI's ssh connection helper (`ssh <host> docker system
  dial-stdio`), the same ssh the compose commands run through. Before, every
  observe of an `ssh://` host failed. The error text masks the URL's
  userinfo. ssh hosts need key auth for the user running seagull and their
  host keys in `known_hosts` ahead of time (no prompts).
- **Periodic polls record only what changed**: a poll that applies nothing
  and finds the same pending diff, warnings and error as the previous pass
  writes no event and no daemon log line. Recorded: applied changes, a new or
  changed pending diff, warning set or error (recovery included), the first
  status after start, and Sync or Health transitions. Manual checks, syncs
  and lifecycle actions always record.
- **Scenario volumes no longer leak**: the docker conformance suite removes
  each project's named volumes at teardown and fails if a scenario volume
  remains. Production destroy still keeps named volumes.
- **Ports without a host IP no longer recreate forever**: `"8080:80"` is
  reported by the daemon as `0.0.0.0` and/or `::`; any all-interfaces
  binding now matches it. Explicit host IPs still compare exactly, `"80"`
  ignores the ephemeral host port, and port ranges, `/udp` and long-syntax
  ports expand to the same entries.

## v0.2.0 - 2026-12-19

### Added
- **Headless daemon**: `seagull serve` runs the controller without a terminal
  and serves the TUI's backend as HTTP+JSON on a unix socket
  (`<state dir>/seagull.sock`, mode 0600, no TCP). `seagull --attach [socket]`
  runs the TUI against it; several TUIs may attach at once. One server per
  socket path (flock); a stale socket is cleaned up, any other file at the
  path is refused.
- **Daemon logging**: `seagull serve` logs one line per event to stderr
  (journald under systemd) with `-log-format text|json` and `-log-level`;
  git fetch failures and host unreachable/recovered transitions are logged.
  The in-process TUI stays silent.
- **Persistent event history**: per-app history in
  `<state dir>/events/`, capped at 200 per app and reloaded on start.
- **Sync changes in the event modal**: a sync event records what it applied
  (field changes, creates, removes, starts; redacted, at most 50, persisted
  within 64 KiB per line), its summary counts them, and the event modal lists
  them under CHANGES.
- State dir override via `SEAGULL_STATE_DIR` or systemd's `STATE_DIRECTORY`.
- **systemd unit** (`deploy/systemd/seagull.service`): runs `seagull serve`
  as a dedicated `seagull` user in the docker group, state in
  `/var/lib/seagull`, restart on failure, hardened. Install and migration
  steps in `deploy/systemd/README.md`.
- **Front-end / back-end split**: the TUI talks only to `internal/client`
  (`local`, `fake`, `remote`), enforced by a boundary test (AGENTS rule 10).
- **Overview dashboard**: startup screen with one card per host (apps,
  sync/health counts, containers, pending changes, last event).
- **Screens in the top bar**: Overview plus one chip per host; APPS and
  EVENTS follow the chosen scope.
- **Main panel tabs** (Detail, Diff, Events, Host, Ops, Container) with a
  fixed button bar: Sync, Refresh, Actions, Pause.
- **Field-level diff**: a `FIELD  CURRENT → DESIRED` table per change.
  Env and label changes show keys only, never values; command/entrypoint
  argv secrets are masked.
- **Compose tab**: the compose file as deployed (aliases and merges
  expanded, `${VAR}` interpolated, read from git at the synced revision),
  secrets masked; `v` shows the raw committed file; YAML highlight, `/`
  search, `~` drift markers that jump to the Diff tab. Also over the attach
  API (`GET /v1/apps/{app}/compose`).
- **Container drill-down**: image, state, health, uptime, restarts, ports,
  volumes, networks and the last log lines, with live follow (`L`).
- **Image metadata** in the container view: id, digest, created, size,
  entrypoint/cmd (masked), ports, OCI labels first (secret-named labels
  masked), env names only. Read from the image the container actually runs,
  after the project check. Also `GET /v1/apps/{app}/containers/{name}/image`.
- **Event detail modal**, **toasts** and an **operation log** (Ops tab).
- **Live updates**: the controller pushes changes; a spinner shows
  reconciles in flight.
- **Command palette** (`ctrl+p` or `:`), **fuzzy app filter** (`/`) with
  status chips (`f`), **runtime theme switch** (`T`).
- **Narrow layout** below 80 columns: one panel at a time, down to 40×16.
- Nerd Font icon set (with unicode fallback), Catppuccin Macchiato default
  theme, rounded panels, centered footer shortcuts.

### Changed
- **Docker contexts are no longer followed**: seagull and the compose
  subprocess both use the host's endpoint, from `hosts[].docker` in the seagull
  config or else `DOCKER_HOST`, defaulting to the local socket. `DOCKER_CONTEXT`
  and `docker context use` are ignored. To target a remote daemon, set `docker:`
  on its host entry (for example `ssh://user@host`).
- **Remote hosts refuse checkout binds**: on an `ssh://` or `tcp://` docker
  endpoint, a service with a relative bind source (`./nginx.conf:...`) or an
  absolute source inside the checkout fails the plan with a sync error naming
  the service and path. The remote daemon would mount an empty or stale file.
  Use the data-root `/srv/seagull/<app>/...` or a config/secret. Named volumes,
  absolute paths outside the checkout and local hosts are unaffected.
- **Data-root moves to `/srv/seagull`**: the convention for bind-mounted app
  data is `/srv/seagull/<app>/...`, outside the state dir. systemd's
  `StateDirectory=` re-owns `/var/lib/seagull` recursively, which would break
  container data owned by other uids. A bind under the state dir that is not
  in the app's own checkout (`data/`, `events/`, another app's checkout) is
  reported as a warning in the app's status and event summary; it is not
  drift. Committed files in the app's checkout are not reported.
  Existing hosts: move the data by hand, see `deploy/systemd/README.md`.
- **Renamed orcops to seagull**: module `github.com/lthiagol/seagull`,
  binary `bin/seagull` (`cmd/seagull`), state dir `/var/lib/seagull` /
  `~/.local/state/seagull` / `$XDG_STATE_HOME/seagull`, socket
  `seagull.sock`, env `SEAGULL_STATE_DIR` and `SEAGULL_ICONS`, unit
  `seagull.service` (user `seagull`), default config `seagull.yaml`.
  Migration: on start (TUI and serve) an existing `…/orcops` state dir is
  renamed to `…/seagull` when the new one does not exist yet (refused across
  filesystems or while an orcops serve still runs; left alone with a warning
  when both exist); `ORCOPS_STATE_DIR` and `make run` with `orcops.yaml` still
  work with a deprecation warning. A system install moves by hand (new user,
  `mv /var/lib/orcops /var/lib/seagull`, chown of the top dir only, new unit):
  see `deploy/systemd/README.md`.
- **Mascot**: a pixel-art seagull with a hat at the bottom of the APPS panel
  (big or small by free rows, theme colours, none under 80 columns), the
  anchor glyph in the logo chip, `MINE! <app> is back in line` when a sync heals an
  app (beak open while it shows) and `SQUAWK!` on failed actions.
  `tui.serious: true`, `-serious` or the palette's "Toggle serious mode"
  keep the bird but use plain texts.
- Migrated to bubbletea v2 / lipgloss v2 / bubbles v2.
- Render and mouse hit-testing share one layout geometry; every screen is
  checked for exact width and closed boxes at several terminal sizes.
- At 80 columns the active tab keeps its label; other tabs go icon-only only
  when the row does not fit, then scroll with ‹/›.
- Footer and modal hints drop by priority to keep a 2-cell margin.
- Top bar: the Overview chip is filled only while the dashboard shows; with
  an app open it becomes an outlined scope chip. The narrow top bar names the
  open app, and long app/host names are cut with `…` so `disconnected`
  always stays visible.
- `sync.ConfigChanges` is the single comparison behind both the diff and
  the mock runtime; `ConfigDiff` reason strings are unchanged.

### Security
- A repo URL that is neither a local path, scp-style nor a URL with a scheme
  and host (`https://u:pa/ss@host/x`, `https://u:p#w@host/x`) fails config
  load. The error names only the app and never echoes the URL.
- Repo URL credentials (user, token or password) are stripped from every
  git error, log line, event and history entry.
- Command/entrypoint argv in diffs is masked with a conservative cut-off:
  from the first secret-looking marker in an argument (secret-named
  `NAME=`/`--name=`/`Name:`, a secret flag and its value, URL credentials,
  `-u`/`--user` with `user:pw`, `Authorization`) the rest becomes `***`.
  When only a secret changed, the diff shows `(secret changed)`.
- The argv masking (diff, Compose tab, image metadata) also covers packed
  password flags of known tools (`mysql`/`mariadb`/`mysqldump`/`mysqladmin`/
  `mariadb-dump -pVALUE`, `redis-cli`/`valkey-cli -a VALUE`; mysql's `-P`
  port stays visible), `Cookie`/`Set-Cookie` headers, secret flags wrapped in
  punctuation (`(--password x)`, `--password;x`), and a quoted `-u "us er:pw"`.
- Log text and every string received over the attach socket are stripped of
  ANSI/OSC sequences, C0/C1 controls and Unicode format characters (bidi).
- Docker log reads only touch containers of the app's own project (by
  inspected ID), with tail clamped to 1–1000, lines cut at 4096 bytes and a
  10 s read deadline.
- Socket setup never changes permissions on directories it did not create,
  refuses group/world-writable parents, and binds in a private directory
  before moving the socket into place.

### Fixed
- `bin/` build outputs are no longer tracked; restored dropped `.gitignore`
  entries.

## v0.1.0

First release: git → diff → reconcile loop for docker hosts (local socket
or `ssh://`), drift detection over compose-specified fields, bind-mounted
file change detection, lifecycle actions (stop/start/pause/restart), the
TUI with Catppuccin/Dracula themes.
