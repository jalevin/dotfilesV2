---
name: telegram
description: >
  Message Jeff on his phone via Telegram, including asking a question that
  blocks until he answers. Use when he says "ping me", "notify me when this is
  done", "text me", "let me know when it finishes", "ask me on my phone", or
  when a long-running task completes and he is not at the terminal. Also use to
  get approval before a destructive or irreversible action, or to unblock a
  decision while he is away.
allowed-tools: "Bash(tg:*)"
---

# Telegram

This machine has its own Telegram bot, and the `tg` command is on PATH.
Credentials come from Jeff's login Keychain, so there is no setup to do. Just
run it.

Every message is prefixed with `[ComputerName]`, and the body is HTML-escaped,
so piping raw log output is safe. Bodies over about 3500 characters are
truncated.

## When to use it

Good reasons:

- a long run finished, failed, or needs attention while he is away
- confirmation before something destructive or irreversible
- a decision is blocking progress and he is not at the terminal

Don't send routine chatter. A ping is an interruption on his phone. If the
answer can wait for him to look at the session, let it wait.

## Notify: one-way, always works

```bash
tg notify "migration finished: 412 rows"
some-long-command 2>&1 | tg notify        # body from stdin
tg notify -t "deploy" "prod-05 is green"  # bold title line
```

This needs nothing running and never blocks. Prefer it.

## Ask and wait: two-way

This needs the broker (`tg brokerd`), which Jeff starts by hand. Check first:

```bash
tg status    # "broker: running (pid N)" or "broker: not running"
```

**If the broker is not running, or `tg await` times out (exit 2), stop waiting
and ask him in the session instead.** Don't retry, and don't start the broker
yourself.

Approval buttons (prefer these; a tap can't be misdirected):

```bash
id=$(tg notify --button "Yes=yes" --button "No=no" -t "approve?" "Deploy prod-05?")
[ "$(tg await "$id" --timeout 300)" = "yes" ] && echo approved
```

Free-text question:

```bash
id=$(tg notify --force-reply "Which region?")
region=$(tg await "$id" --timeout 300)
```

**Always pass `--timeout`, and give the shell tool call a longer timeout than
that.** The default is `0`, which waits forever and hangs the session until he
happens to reply. If the tool kills `tg await` with SIGKILL before its own
timeout, the question is never closed: a late reply gets a 👍 on his phone and is
never read. (`tg await` closes the question on SIGINT, SIGTERM, and SIGHUP.) For
example, use `--timeout 240` with a tool timeout of 300 seconds.

`--button` and `--force-reply` print the sent message id. Pass it to
`tg await <id>`, and you get back only the reply to that message, so several
sessions can ask at once without crossing wires. Only Jeff's own replies are
routed. Telegram caps button data at 64 bytes; `tg notify` rejects anything
longer.

What Jeff sees: a routed typed reply gets a 👍, and a tapped question's buttons
collapse to "✓ <label>". If he sends a plain message instead of swiping to
reply, or answers after your `tg await` gave up, the bot tells him it was not
routed. So a timeout means he didn't answer in time, not that the answer was
lost. Don't ask the same question again over Telegram.

## Notes

- `tg --help` lists every subcommand. The broker's terminal logs each routed
  or dropped reply with the reason.
- Full details: `~/projects/dotfiles/telegram/README.md`.
