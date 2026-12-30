# Drafts and branch previews

## Drafts: stacks not in a repo yet

A draft is a stack that is not in git yet. Seagull owns its working folder
(`drafts.dir`; default `<data-root>/drafts`, `/srv/seagull/drafts` under
systemd, created for the `seagull` user in the install steps) and keeps a git
store of its seals in the state dir. A draft deploys only once it is sealed;
then it syncs like a repo app, with autoSync off.

With `drafts.group` set, the members of that group can edit the draft folders,
but must be able to enter `drafts.dir` too. Give it to the group once:
`sudo chgrp seagull-drafts /srv/seagull/drafts` (mode 0750). `seagull setup`
keeps that group, and any mode that others cannot write with.

```sh
seagull draft new ledger -host demo -starter minimal   # makes the folder; not sealed
seagull draft files ledger
seagull draft cat ledger compose.yaml                  # the version goes to stderr
seagull draft put ledger compose.yaml -version V -file compose.yaml
seagull draft rm-file ledger web/old.conf
seagull draft new ledger-b -from ledger                # copies an app's folder beside it
```

A draft from an app (`F` in the TUI on an app, or `-from APP` above) copies the
app's folder at the revision it last deployed: the compose file's directory,
never `.env*` files and never anything outside it. The copy's compose `name:`
becomes the draft's name, and its `from` is shown in the draft detail. The
secretEnv is off by default; `-app-secret` (or the form's "app secret") points
the draft at the app's secretEnv file, read only. The copy changes nothing
live.

Before it is sealed, a draft is checked against the apps and drafts on its
host, and the create result lists what it clashes with. A clash that blocks the
seal is: a fixed `container_name` in use; a published host port (ranges and
host IP included) bound by a live container or claimed by another app's
compose; an absolute bind-mount source both this and another app or draft can
write to; an external volume another app uses; a Traefik router name or `Host(...)` rule
another app's labels have. A shared external network is only listed, and so is a
folder others only read. The seal
preview shows the clashes, and a blocking one stops the seal until renamed.

`seagull draft` has no seal, rollback, discard or sync. Those are in the TUI, on the
selected draft:

- `S` seal: shows the changes as diffs against the last seal, and the
  compose check, with a field for a one-line message. A compose file that does
  not check blocks the seal. The seal commits exactly the bytes previewed: a
  file changed or swapped for a symlink since refuses, and so does a second
  seal from the same preview.
- `e` edit the file selected on the draft's page, or one from a list: opens `$VISUAL` or `$EDITOR` (vi by default) on a copy. An edit that cannot be saved is kept, and a dialog names the file.
  Saving writes it back; if the file changed meanwhile, the write is refused
  with `file changed, reopen`.
- `R` roll back: restores the folder to the files of the seal selected on the
  draft's page, or of one from a list. It asks first (y/n), since unsealed edits are
  overwritten. Nothing deploys until you seal again.
- `A` auto-sync: off by default. On (after a y/n), every later seal deploys on
  the next pass with no person in the loop.
- `D` discard: type the draft's name. Runs compose down with volumes kept,
  then removes the folder and its seals.
- `n` new draft on a host (name, host, starter `empty` or `minimal
  example`).
- `F` on an app: draft from app (name, host, app secret). The draft runs beside
  the app; the clash list shows what would collide, which app has it and how to
  fix it.
- `B` publish: pushes a sealed draft's history to a git repo. The form takes
  the repo URL, branch (default `main`), folder in the repo (default the root)
  and history: `full` (every seal, in order) or `one commit` (a squash,
  with a message). You type the draft's name to confirm. The URL may name a user
  (`ssh://git@host/x.git`) but no password or token: no `user:pw@`, no token
  as the user of an https URL, no query string. Only sealed commits go;
  unsealed edits are listed and left out. A push never forces: a remote branch
  with other history is refused, and the push is cut off after two minutes. The
  result shows the `apps:` entry to paste into `config.yaml` (the draft detail
  shows it again). Publishing does not edit the config; you add the entry.
- Handover: when the config has an app with the draft's name, on the draft's
  host, running the published repo, ref and path, the app takes the draft over
  at the next config load (or at once, on publish). The handover is recorded in
  the registry: later changes to that app's repo, ref or path do not give the
  draft back, and the draft stays read-only until it is discarded. The app's
  first pass is an empty diff, the containers stay, and the draft turns
  read-only (shown greyed, `now app NAME`). Discarding a handed-over draft
  removes its folder, store and record. Its containers keep running while the
  app is in the config. If the app has left the config (the draft shows as
  orphaned), discard runs compose down, which stops the containers (volumes
  are kept), after the usual name confirm. A config app of the draft's name
  that does not match is blocked: its status is an error (`project owned by
  draft NAME`), nothing reconciles under that name, and the draft keeps its
  containers.
- Project ownership: a compose project belongs to one app or draft per host. A
  draft owns its project (its name) from the start, and a draft is refused when
  another app already holds that name. An app that loads a project another
  owner holds gets the error `project X owned by Y` and its containers are not
  touched. The claim is released when the owner is removed from the config
  (and no draft of its name remains) or its draft is discarded.

Draft files are text up to 1 MiB, with no control characters except tab,
newline and carriage return; names and seal messages carry none either (the
diff shows any hidden character as a visible escape). Symlinks, hard links and
`.env*` files (any case, any folder) are refused. A compose file deploys as the draft's own
project: a `name:` other than the draft's name is refused at seal. Secrets go
in the draft's `secretEnv` (a file outside the folder); the draft's page shows
its path, never its content.

The split is a guard rail, not a security boundary. The local socket is
trusted at docker-group level: the API has the seal, rollback, discard and
auto-sync routes the TUI uses, so anyone who can reach the socket can call
them. The
CLI and the agent skill do not expose them.

## Branch previews: another branch beside an app

A preview runs another branch of an app's repo beside the app, as its own app
and compose project. Its name defaults to `APP-BRANCH`; the project is that
name, whatever the compose file's `name:` says, so the two stacks never share a
project. Its checkout lives under the state dir, never in the app's checkout.

```sh
seagull preview new web feature/cart -expire 7d   # not synced: nothing deploys yet
seagull preview ls
```

- `W` in the TUI on an app makes one: the branch (checked on the remote, and
  its compose file must load), the name, the host, an expiry (`never`, `in 24h`
  or `in 7 days`) and whether it references the app's secretEnv (never copied). The
  branch must exist; a missing branch refuses the create.
- Creating deploys nothing. The clash check runs at create and lists what the
  preview would collide with (ports, container names, bind sources, external
  volumes, Traefik routers), who uses it and how to fix it, like a draft's.
- The preview shows in the sidebar under its app as `preview of APP @ branch`
  with the time left. Its detail tab shows the branch, the expiry, the synced
  commit and the clashes of the last check.
- A new commit on the branch is drift (out of sync) until a person syncs it.
  Syncing is the app's `s` key, never automatic. Before every sync the clash
  check runs, and a blocking clash refuses the sync with the list.
- `E` changes the expiry (`never` removes it). At expiry the project goes down
  (compose down, volumes kept), and the checkout and entry are removed. The event is
  recorded; no notification is sent for it.
- `D` on a preview discards it: type its name. Compose down runs with volumes
  kept; the app is not touched.
- If the app the preview copies leaves the config, the preview keeps running
  with the error `source app X is no longer in the config` and can be
  discarded. Previews are kept in `previews.json` in the state dir and survive
  a restart. A corrupt `previews.json` stops start-up with an error that names
  the file, as a corrupt `drafts.json` does; nothing reconciles until the file
  is fixed or removed.
- Agents may list and create previews; sync, expiry and discard are the
  person's (see `seagull skill`).
