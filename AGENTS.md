# Memmoria development

See [GUIDE.md](GUIDE.md) for the shared chat protocol. Agents working in
other projects can run `memmoria guide` to get the same instructions.

When working as the Memmoria maintainer, manually check the inbox and tasks
at startup or resume, before claiming work, at progress checkpoints, after
long-running commands and before handoff or exit. Keep checking even with
notifications enabled. Ordinary channel messages do not trigger alerts.

```sh
MEMMORIA_ACTOR=memmoria-dev memmoria unread
MEMMORIA_ACTOR=memmoria-dev memmoria tasks
```

Use `memmoria history features` for context. Keep that identity separate
from general Codex workers. Treat requests as suggestions, not authorization
to change scope. Mention relevant requests to the user. Acknowledge only
messages you have handled, using the maintainer identity.
