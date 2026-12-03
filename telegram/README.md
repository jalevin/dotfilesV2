# Telegram agent notifications

Let local agents (and any script) message my phone via Telegram, and ask me
questions that block until I answer.

## Model

- **One bot per machine.** Create a separate bot per computer so the sender I
  see on my phone tells me which machine is talking. The code here is identical
  on every machine; only the local Keychain contents differ.
- **Creds live in the macOS login Keychain**, never in this repo:
  - `telegram-bot-token`: the bot token (secret, per-machine)
  - `telegram-chat-id`: my Telegram numeric user id (same on every machine)

  Generic Keychain items aren't iCloud-synced, so a machine's token never
  leaves that machine.
- **Agents get it for free.** Agents run as my user, so they can call `tg`
  directly: no Vault re-auth, no 1Password unlock, and it works while I'm AFK.

## Layout

```
telegram/                        <- this package (top-level repo dir, NOT deployed)
├── tg                           <- wrapper: builds tg.go when it changes, then execs it
├── tg.go                        <- notify, await, brokerd, status, setup
├── tg_test.go                   <- tests against a fake Bot API
├── bot-profile-640x640.png      <- bot avatar   (BotFather /setuserpic)
├── bot-description-640x360.png  <- intro banner  (BotFather description photo)
└── README.md
~/.local/bin/tg -> telegram/tg   (via [dotfiles])
```

`tg.go` is a single stdlib-only Go program, like `tasks/update.go`. The
wrapper builds it into `~/.cache/tg/tg` whenever the source is newer than the
binary (about a second), and otherwise just execs the cached binary. It doesn't
use `go run`, because `go run` turns every non-zero exit into 1, and callers
rely on `tg await` exiting 2 on timeout. The build goes to a temp file and is
renamed into place, so a running broker keeps working while the binary is
replaced.

```sh
cd telegram && go test tg.go tg_test.go
```

## Per-machine setup

1. In Telegram, `@BotFather` → `/newbot`. Pick a unique, non-descriptive
   username ending in `bot` (e.g. `jl_relay_bot`). Optional hardening:
   `/setjoingroups` → Disable, keep `/setprivacy` on. Set the avatar with
   `/setuserpic` (upload `bot-profile-640x640.png`).
2. Get my numeric user id from `@userinfobot`.
3. Message the new bot once. A bot can't DM you until you've talked to it.
4. Store the creds: `tg setup` (prompts for the token and chat id, validates
   the token, sends a test message).

## Sending

```sh
tg notify "build finished"              # message from args
long-running-cmd 2>&1 | tg notify       # message from stdin
tg notify -t "deploy" "prod is green"   # optional bold title line
```

Every message is prefixed with `[ComputerName]`. The body is HTML-escaped, so
arbitrary log output is safe to pipe in. It is truncated at 3500 characters to
stay under Telegram's 4096 limit.

## Asking and waiting (`tg brokerd` + `tg await`)

A bot allows only one `getUpdates` consumer, so concurrent sessions can't each
poll. Instead, one broker owns polling and routes each reply to the session
that sent the original message, keyed by the id of the message being replied
to:

- **Buttons:** `tg notify --button LABEL=data` attaches an inline keyboard. A
  tap yields a `callback_query`, routed by `callback_query.message.message_id`
  (payload = the button's data).
- **Force-reply:** `tg notify --force-reply` makes my typed reply link back via
  `message.reply_to_message.message_id` (payload = the text). This only works
  if I swipe-reply to that message.

Both print the sent `message_id`. The session then runs `tg await <id>` for
*its* reply, so a session only ever receives replies to messages it sent.

```
one bot ── tg brokerd (single poller, allowlisted to my user id)
                │ routes by replied-to message_id
   ┌────────────┼─────────────┐
 replies/17   replies/42   replies/99      (~/.local/state/telegram/replies/)
   │            │             │
 session A    session B    session C   ── each blocks on tg await <its id>
```

Start the broker once per machine, by hand, and leave it running:

```sh
tg brokerd     # foreground; logs every routed and dropped reply
tg status      # is it running? how many questions and replies are waiting?
```

Then each session, independently:

```sh
# button approval
id=$(tg notify --button "Yes=yes" --button "No=no" -t "approve?" "Deploy prod-05?")
[ "$(tg await "$id" --timeout 300)" = "yes" ] && echo approved

# open-ended question
id=$(tg notify --force-reply "Which region? reply below")
region=$(tg await "$id" --timeout 300)
```

### What the broker does

- **Single instance.** It takes an exclusive `flock` on
  `~/.local/state/telegram/brokerd.pid`. A second `tg brokerd` exits with
  "already running (pid N)". The kernel drops the lock when the process dies,
  so a leftover file never blocks a restart. `tg await` and `tg status` probe
  the lock rather than checking whether the file exists.
- **Allowlist.** Only updates from my own user id are routed. It fails closed
  if the stored id is missing or not a positive number.
- **Feedback on the phone.**
  - A routed typed reply gets a 👍.
  - A routed tap shows "Received: <label>", and the buttons collapse to
    "✓ <label>".
  - A plain message (not a swipe-reply) gets a hint.
  - A reply to a question whose `tg await` already returned gets "that question
    already timed out" or "was already answered".
- **Question markers.** `tg notify` writes `replies/<id>.pending` for a
  question. `tg await` replaces it with `<id>.closed` ("answered" or "timed
  out") when it returns, including when it is stopped by SIGINT, SIGTERM, or
  SIGHUP. The broker refuses replies only to closed ids.
- **Logging.** Every dropped update is logged with its reason, and every API
  error with Telegram's description (a 409 means another process is polling the
  same bot). Polling backs off up to 60s. Reply text and the token are never
  logged.
- **Cleanup.** Reply, `.pending`, and temp files older than 24h are swept at
  startup and hourly, matching Telegram's ~24h retention of undelivered
  updates. `.closed` markers are kept for 30 days, because a reply to an old
  question arrives as a fresh update and the marker is what refuses it.
- **Offset.** The ack offset persists to `~/.local/state/telegram/offset`, so a
  restart doesn't replay old messages.

Notes:

- `callback_data` is capped at 64 bytes by Telegram; `tg notify` rejects
  longer button data.
- `tg await --timeout 0` (the default) waits forever. Agents should always pass
  a timeout.

## Rotating a token

Reissue via `@BotFather` (`/revoke`), then re-run `tg setup` on that machine
(the Keychain items are updated in place).
