# Adopting an existing stack

A stack another tool deployed (an old script, a cron job) can move to seagull
without surprises. Put its compose file in a repo or a draft, then read the
diff before the first sync.

- The first diff shows the volumes change as `bind sources move to seagull's
  checkout (deployed from <dir>)`. Its old and new paths are listed. Relative
  binds (`./nginx.conf`) now resolve to seagull's checkout, not the old folder.
- The first sync recreates each service with a changed bind, once.
- While its containers still carry the old folder as their working dir, the
  status shows a warning: `deployed from <dir>, outside seagull's checkout:
  another tool may still sync this stack`. It does not change the sync state,
  and it goes away after the first sync.
- Retire the old tool for the app first: its webhook, cron job or script.
  Two deployers on one stack fight.
- Move data binds to `/srv/seagull/<app>/...` in the same change, so the
  recreate is planned, not a side effect. See
  [docs/patterns.md](patterns.md) §6.
