# The TUI

Every key, the layout and what the screens show. In the TUI, `?` lists the keys and `^p`
runs any command by name.

## Keys

### Moving around

| Key | What it does |
|---|---|
| `tab` | next panel: sidebar, main, then the panels beside or below it (`shift+tab` goes back) |
| `j/k` | move in the panel with the focus |
| `enter` | open what is selected |
| `esc` | go back, or close |
| `←/→` | in APPS: switch between the Overview and one host |
| `0` | the Overview |
| `h/l` | collapse or open a host in the sidebar |
| `d` | the Docker page, with all that is on the hosts, and back |
| `^p` (or `:`) | go to an app or a host, or run any command by name, on the app that was selected when it opened |
| `/` | fuzzy filter on app names: `enter` keeps it, `esc` clears it |
| `f` | show all, problems, updates or paused |

### On an app

| Key | What it does |
|---|---|
| `1-6` | its parts: detail, activity, diff, host, log, compose |
| `v` | in the compose file: rendered or raw |
| `s` | sync: apply the diff |
| `r` | refresh: fetch git and check now |
| `a` | actions: restart, stop, pause, start, unpause, those that can run now. Stop asks first. Stop and pause also pause reconciliation |
| `P` | resume a paused app |
| `A` | auto-sync on or off |
| `i` | how often git is fetched |
| `X` | remove the app from the config |
| `F` `W` | make a draft, or a preview of a branch, from it: see [Drafts and branch previews](drafts-and-previews.md) |

`j/k` selects a container and `enter` opens its fields, command and log (`L` follows,
`pgup/pgdn` scroll), with its CPU, memory, network and disk use while it runs: one reading
every 5 s, only while that page is open.

`5` with no app open lists all operations. `enter` on an event or an operation opens it in
full: `n`/`p` the next and previous one, `enter` its app, `s` syncs again after a failed sync.

### seagull and the screen

| Key | What it does |
|---|---|
| `I` | add an app |
| `U` | check for newer images |
| `C` | git credentials |
| `,` | setup checklist |
| `o` | orphans |
| `-`/`+` | height of the panels below |
| `[`/`]` | width of the sidebar |
| `T` | next theme |
| `m` | mouse on or off |
| `x` | close the message |
| `?` | every key, with those that work on the page bright (`/` searches them) |
| `q` | quit |

With the mouse, `^p` and `?` on the bottom bar take clicks. A message that does not fit the
top bar is cut: click it, or run "Read the last message" from `^p`, for all of it.

## Layout

- **Top bar**: the hosts, with how many apps need something. A lost server shows there too.
- **Sidebar**: the apps grouped by host, and a seagull.
- **Main panel**: the Overview, which lists what needs attention first, or one app in tabs.
- **Events**: always visible, across all hosts. A column on the right from 220x50, a quarter
  of the height from 120x50, and a few rows below that.
- **Bottom bar**: the keys that work everywhere. Each panel shows its own keys at the right of
  its bottom border, only those that do something now; `j/k` and `enter` are on the one with
  the focus.

Under 80 columns the TUI shows one panel at a time. The default theme is Catppuccin Macchiato,
and the icons need a Nerd Font (`icons: unicode` does without). `tui.serious: true` or
`-serious` drops the MINE!/SQUAWK! jokes.

## New apps

New apps should start with `autoSync: false` — review the diff in the TUI,
then turn it on with `A`. `I` in the TUI adds an app with the same checks as
`seagull app add`: enter checks it, and enter again saves what was checked. `X`
removes a config app (type its name to confirm).

## Sync history

Every sync or check someone asks for is recorded per app —
time, action, result, summary — and shows as the app's activity. seagull's own checks
are recorded only when they find something new.

## Orphans

The orphan report (`o`) lists compose-labelled networks and volumes
that no configured app owns (removed stacks leave both behind), with the time
of the scan. Read-only by design — cleanup is always an explicit, separate
action. Stale checkouts
under `repos/` are seagull's own cache: the background scan removes one once
no configured app or preview owns it and no container bind-mounts it; one
a container still binds stays and is listed as kind `checkout`.
