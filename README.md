# luabot

A scriptable Matrix bot built on [ragecore](https://github.com/dknr/ragecore).
All application logic lives in Lua scripts (`scripts/*.lua`); the Go side
exposes only generic primitives — no feature-specific functionality.

## Go API (generic only)

- `on_message(fn)` / `on_event(fn)` — register handlers. `evt` is a table:
  `{type, room_id, sender, id, body, formatted_body, state_key, membership, timestamp, msgtype, reply_to}`
  (`membership` is set for `m.room.member` events, e.g. `"invite"`; `timestamp` is milliseconds; `reply_to` is the event ID of the replied-to/threaded message, or `""`).
- `bot.reply(evt, opts)` — threaded reply. `opts`: `body`, `formatted_body`,
  `format` (`"html"`), `msg_type` (`"text"`, `"notice"`, `"emote"`).
- `bot.send(room_id, text | opts)`, `bot.react(room_id, event_id, emoji)`,
  `bot.join(room_id)`. `bot.upload(data, filename, content_type)` → MXC URI
  and `bot.send_image(evt, mxc, filename, content_type)` for embedded images.
  `bot.send` returns the sent event's ID. `bot.download(evt [, opts])` fetches
  an event's media (decrypting encrypted `file` media) and returns
  `data, content_type`.
  `bot.typing(room_id, on, timeout_sec)` sets the typing indicator.
  `bot.defer(fn [, evt])` runs `fn` later on the script's single worker
  (serialized with dispatch), so slow work doesn't stall the sync loop;
  passing `evt` pins it until the job finishes. `bot.user_id` is the bot's
  own user ID.
- `http.get(url, opts)` and `http.post(url, body, opts)` →
  `{status, final_url, body, headers}` or `nil, err`. `opts`: `timeout`
  (seconds, default 10), `max_bytes` (default 5 MiB), `allow_hosts`
  (redirects leaving the list are rejected), `headers`.
- `url.parse(s)` → `{scheme, host, hostname, port, path, query, fragment}`
  (`query` maps keys to arrays of values); `url.build(parts)` → string.
- `json.encode(v)`, `json.decode(s)`. `base64.encode(data)` → standard base64.
- `image.dimensions(data)` → `{width, height}`. `image.resize(data, max_width, max_height [, quality])` → fit-box scaled `data, content_type` (never upscales; original bytes returned when already in bounds).
- `markdown.render(md)` → Matrix HTML (GFM).
- `log.debug/info/warn/error(...)`.

Standard libraries: base, `string`, `table`, `math` only — no `os`/`io`/`debug`.
Scripts are loaded text-only and run protected; a failing handler is logged
and never crashes the sync loop. Each `.lua` file gets its own Lua state.
**SIGHUP reloads all scripts** (a failed reload keeps the running set).

⚠️ Shopify/go-lua's `string` library has **no pattern matching**
(`gmatch`/`gsub`/`match` unimplemented; `find` is plain-only). Scripts must
scan with `string.find(..., true)` and `string.sub`. See `scripts/linkbot.lua`.

## Ships with

- `scripts/linkbot.lua` — link previews for `github.com` and `x.com`
  (whitelist, tracking-param stripping, Open Graph fetch/render, all in Lua).
- `scripts/ping.lua` — `!ping` → `pong` smoke test.
- `scripts/join.lua` — accepts room invites only from users in the
  `luabot.join.whitelist` config section (see below).
- `scripts/gork.lua` — mention-driven chat against an OpenAI-compatible
  `/chat/completions` endpoint (`luabot.gork` config section: `llm` +
  `gork`), per-room history with inactivity timeout, markdown replies.
  Also triggers on replies to its own messages and on `gork.trigger_words`,
  and folds downloaded `m.image`/`m.file` media into history as multimodal
  user turns (resized to `llm.max_image_dimension`, max 3 per room).

## Build / run

```sh
make build   # go build -tags goolm -o luabot .
make test
./luabot -config config.json -scripts scripts
```

## Debug harness

Run one script in isolation against a synthetic message — real `http`/`url`/`json`,
`bot.*` calls printed to stdout instead of sent. No login or config needed:

```sh
./luabot -debug-script scripts/linkbot.lua \
  -debug-message "https://x.com/NASA/status/1546621144358391808"
```

Config is the standard ragecore JSON (`homeserver`, `user`, `password`,
optional `recovery_key`, `database`, `pickle_key`), plus an optional
top-level `"luabot"` object mapping script filename stems to that
script's config section, exposed to the script as the Lua global `config`
(only its own section — never other scripts' sections or credentials):

```json
"luabot": { "join": { "whitelist": ["@dknr:caos.one"] } }
```

A missing section means an empty `config` table (fail-closed: `join.lua`
joins nothing). See `config.json.example`. SIGHUP re-reads the `luabot`
sections and reloads scripts; connection settings need a restart.
A systemd unit is in `contrib/luabot.service`
(binary `/usr/local/bin/luabot`, config `/etc/luabot/config.json`,
scripts `/etc/luabot/scripts`, working dir `/var/lib/luabot`).
