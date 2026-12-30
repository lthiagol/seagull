# Agent skill: `seagull skill`

`seagull skill` prints a skill document for coding agents (how to use seagull,
its commands, the local API and the TUI keys, with safety rules first). It
writes nothing; pipe it into a session or read it. `seagull skill install`
writes it as `seagull/SKILL.md` into an agent's skills dir:

```sh
seagull skill install claude            # ~/.claude/skills/seagull/SKILL.md
seagull skill install all -project      # ./.claude, ./.opencode, ./.grok, ./.pi skill dirs
seagull skill uninstall all             # removes only files seagull generated
```

Agents: `claude` (`~/.claude/skills`), `opencode` (`$XDG_CONFIG_HOME` or
`~/.config/opencode/skills`), `grok` (`$GROK_HOME/skills` or `~/.grok/skills`),
`pi` (`~/.pi/agent/skills`); `all` installs into each one's own dir. An
existing file is never overwritten without `-force`, and `-force` replaces only
a file seagull generated (marked `generated-by: seagull`). Symlinks are never
written through. Top-level `seagull --help` ends with a line pointing agents
at `seagull skill`.
