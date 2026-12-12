# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **`pont messages --all` lists messages across all chats, newest first.**
  Pure local read (no network connection or auto-sync) returning the same
  `Message` row shape as `pont messages <jid>` (`chat_jid`, `chat_name`,
  sender/LID name fallback, content, timestamp, media, reply fields) with
  deterministic tie-breaking (`ORDER BY m.timestamp DESC, m.id, m.chat_jid`).
  Existing filters (`--after`, `--before`, `--timeframe`, `--type`, `--limit`
  defaulting to 50) all apply, plus mutually exclusive `--groups` (group chats
  only) and `--no-groups` (direct chats only: `@s.whatsapp.net` and `@lid`
  threads — your own status thread `status@broadcast`, broadcast lists and
  newsletters/channels are left out). Calling `pont messages`
  without a JID or `--all` — or combining `--all` with a JID, or `--groups`
  with `--no-groups` — is a usage error (exit 2) that never prints an empty
  list.

- **`pont status` posts a WhatsApp status (story) from the terminal.**
  `pont status post --file photo.jpg [--caption "…"]` posts an image or
  video status through the same upload lane as `send --file`;
  `pont status post "text"` and `pont status text "text" [--background
  <name-or-hex>]` post a text status — optionally on a `#RRGGBB` or
  CSS-colour-name background, with a black/white text colour picked for
  contrast. The receipt is the send shape (`message_id`,
  `chat_jid: status@broadcast`, `timestamp`). A missing `--file`/text, a
  non-image/video file or an unknown colour is a usage error (exit 2) that
  never connects. The target is whatsmeow's `types.StatusBroadcastJID`; the
  audience follows the phone's status privacy setting.

- **`pont whois <phone|jid>` identifies the account behind an address.**
  Offline by default (no network, no writes): the contact-store fields on
  both addresses of a LID↔phone pair, the pair and where it was learned
  (`lid_mappings.source`, migration v9), competing claims (including
  contested phones whose LID is unresolved, sorted by LID, phone and
  source), last traffic, message count and shared groups (matched strictly
  by address class so a phone never counts same-digit LID traffic and vice
  versa); `pn_unmapped: true` for a LID with no known phone — a number is
  never invented. `--online` adds IsOnWhatsApp, GetUserInfo (refreshed with
  any LID learned from a registered IsOnWhatsApp answer) and the business
  profile, and `--save-avatar DIR` the picture (GetUserInfo, the business
  profile, `VerifiedName`, and pair recording are skipped when IsOnWhatsApp
  says the number is not registered — then `--save-avatar` is an error, not
  a silent no-op; `devices` is a sorted, deduplicated set of JIDs).
  `--online` connects without starting a sync (not the 24h auto-sync) and
  without running the chat-name backfill; pont writes learned LID↔phone
  pairs to `lid_mappings` with their source (`is_on_whatsapp` / `user_info`),
  while whatsmeow itself also updates `session.db` during the lookup calls
  (LID mappings unconditionally, verified business names via
  `updateBusinessName`, and privacy-token handling/pruning — `pont whois
  --help` lists the full write set).
- **`pont contacts` reads the local session store without connecting**
  (`--sync` connects to refresh). One entry per account: a LID and phone
  known to be the same account are merged, with `lid`, `push_name`,
  `business_name`, `first_name`, `redacted_phone`; `phone_number` is only
  ever a real phone number (it used to carry a LID's digits). The merge is
  deterministic (`@s.whatsapp.net` before legacy `@c.us` before `@lid`,
  then JID order) and reuses the fetched contact map directly without
  per-account re-queries, so contacts stored only under `@c.us` keep their
  names; a digits-only, whitespace-only or `"-"` value on one address is
  never a name and never hides a real one on the other; when several LIDs
  claim one phone number and nothing settles which is right, the phone's
  entry carries no `lid` and each claim is listed on its own, as a LID.

### Fixed

- **Identity resolution no longer fabricates addresses or names.** Ingest
  wrote a `<sender>@s.whatsapp.net` chat row for every group and history
  sender — 1,347 empty shells live, 1,324 of them LID digits cast onto the
  phone server. Now one row per conversation under its true address; the
  LID↔phone pairs from SenderAlt/RecipientAlt, history sync and push names
  are persisted with their source; the display chain is address-book name
  on EITHER address → push name → business name; digits, whitespace-only
  strings and `"-"` are never a name. Duplicate bare and full-JID rows for
  the same LID in `lid_mappings` normalize to one claim before checking for
  a contest. Unknown sender names are stored as NULL and the read side sees
  through the legacy `''` (`COALESCE(NULLIF(sender_name,''), l.name)`).
  Existing rows are not rewritten — the shell cleanup is a separate gated
  step. A LID mapping is consulted only for an address that states it is a
  LID: the stored-name tier reads a LID address, or the verified pair's LID
  for a phone address, and the read-side join applies only to rows whose
  `sender_jid` ends in `@lid` (or whose sender is a full `@lid` JID with no
  `sender_jid`), matching bare and full `@lid` keys across both tables
  without row fan-out. A phone sender whose digits equal somebody else's LID
  no longer borrows that person's name — the join used to match bare digits,
  at all three read sites. A legacy row with a bare sender and no
  `sender_jid` states nothing and is never guessed: such rows no longer
  borrow a `lid_mappings` name. Both alt addresses a message carries are
  recorded (an own send holds the sender's own pair and the peer's; the
  peer's used to be dropped). `getChatName` no longer panics on a JID
  without a server.

- **Time windows and chronological ordering compare instants, not stored
  text.** `messages.timestamp` is stored as text in the machine's UTC
  offset (a Gulf machine writes `+04:00`), while `--after` / `--before` may
  be given in any offset. Text comparison treated a `+04:00` row as four
  hours later than it is against a `Z` bound — `--before` dropped up to
  four hours of messages and `--after` admitted rows from before the
  bound — and rows stored under different offsets sorted out of
  chronological order in `messages --all`, `OldestMessageForChat` (the
  backfill anchor) and `ListChats` (including its last-message subselects).
  Bounds are normalized to UTC before binding (so valid RFC3339 offsets
  beyond SQLite's ±14h limit never turn `julianday()` into NULL), compared
  inclusively on the instant, and rows are ordered by instant (`julianday()`
  on both sides, millisecond resolution); a stored timestamp that parses as
  no instant is never inside a window and sorts after every dated row.
  `search` gets the same instant window and order, and an invalid
  `--timeframe` (or unparseable `SearchMessages` bound) is a usage error
  (exit 2) there too instead of exit 1 or a silently unfiltered search.

### Deprecated

- **`pont alias`** is kept for compatibility only (nothing reads it). Labels
  belong in the user's own contact store; use `pont whois`.

### Fixed

- **`pont messages --after/--before` with a non-RFC3339 value is now a loud
  usage error (exit 2) instead of a silently-unfiltered query.** The store's
  `ListMessages` dropped an unparseable window bound (`if err == nil …`) and
  ran the query unfiltered — a caller passing `--after '2026-12-03 01:01:57'`
  (space-separated, not RFC3339) got up to `--limit` unfiltered messages
  while believing the window was applied. The validation lives in the store
  (`store.InvalidTimeFilterError`), so every store-API caller fails loud;
  the CLI maps it to a usage error. Help on both flags now documents the
  RFC3339 form (`2026-12-03T01:01:57+04:00`) and that default output is one
  pretty-printed JSON array.

- **A second Release run for the same tag no longer fails the Homebrew tap
  bump.** A tag `push` and a `workflow_dispatch` on the same tag can both
  fire (v2.6.5 had both within 11 minutes); the later run found the formula
  already bumped, and `git commit -am` on the clean tree exited 1 ("nothing
  to commit") under `bash -e`, failing its `tap` job after verify, the three
  builds and the release had all succeeded. The `Bump formula` step in
  `.github/workflows/release.yml` now checks `git diff --quiet` before
  committing and stops as a green no-op ("tap already at pont … — nothing to
  bump"); the workflow also gained a `concurrency` group
  (`release-<ref>`, `cancel-in-progress: false` — a run mid-publish is never
  cancelled) so same-ref runs queue behind the first instead of racing.

## [2.6.5] - 2026-12-02

### Changed

Releases are cut by CI, not by hand — this is the first tag through the new lane.

- **Pushing a `v*.*.*` tag publishes the release** (`.github/workflows/release.yml`):
  the `verify` job is the local `make can-release` exactly (golangci-lint on the
  core, `teams` and `meta` modules, then `vet` + every test); publication only
  runs on a green verify of the tagged commit.
- **The Homebrew tap is bumped by the release itself.** A `tap` job updates
  `sinjab/homebrew-tap` through a write-only deploy key (secret `TAP_SSH_KEY`,
  one repository, contents only) — no user token with account-wide scopes is
  involved any more.

### Fixed

- **Lint debt that hid real resource leaks is cleared (32 findings).** The
  sibling `teams` module was never linted by CI; behind `errcheck`'s
  per-kind cap sat unchecked `Close`/`Flock` returns on real resources —
  all handled now. Error strings, a dead bound, a named predicate and two
  unused test symbols fixed; the module gets its own `.golangci.yml`
  (excluding `fmt.Fprint*` writers, whose CLI output is not an actionable
  error). `make can-release` is green locally for the first time.

## [2.6.4] - 2026-12-02

### Fixed

Follow-ups to 2.6.3 from a three-lane code review of the forward fix.

- **Forwarding a message this client had sent or forwarded no longer fails
  with "message not found".** Rows `persistOwnSend` writes leave
  `content` and `file_length` NULL for text sends; loading one as a forward
  source scanned `file_length` into a `uint64` and crashed on the NULL.
  Every nullable column is now coalesced (`loadForwardSource`).
- **Sends and forwards to a chat not yet in `chats` now persist.**
  `messages.chat_jid` references `chats(jid)` and the store opens with
  foreign keys on; `persistOwnSend` never created the chat, so a first-time
  recipient — or a phone JID whose thread is stored under `@lid` — failed
  the INSERT, logged a warning, and the CLI still reported success with no
  row. The chat is now upserted first, as ingest does; this also refreshes
  `chats.last_message_time` on own sends.
- **Own media sends persist the canonical media type.** `SendMedia` stored
  whatsmeow's encryption key string (`"whatsapp image keys"`) instead of
  `image`; readers comparing against the canonical vocabulary mislabelled
  them. `canonicalMediaType` maps the four known types; unknown values pass
  through. Existing rows are not rewritten.
- **Forwarded media keeps its full reference.** The forwarded row now
  stores key, hashes, direct path, filename and length, so it is
  downloadable and can be forwarded again without waiting for a sync.

### Tests

`ForwardMessage` is exercised at its call site through two new test seams
(`Client.sendMessage`, `Client.isConnectedFn`; nil in production): text and
media forwards, the chained-forward round trip, refusals and send failure
persisting nothing. Previously no test reached it.

## [2.6.3] - 2026-12-02

### Fixed

- **Own outbound forwards now persist to `messages.db`.** `pont forward`
  previously sent the message but never wrote a row for it (text and media
  sends did), so after a forward round the newest row in a thread was still
  the last inbound, and downstream consumers that cite a verbatim row
  timestamp (e.g. the life router's `done` marker) could not close the round.
  `ForwardMessage` now self-persists on its success path via
  `persistOwnSend`, with `is_from_me = 1` and `is_forwarded = 1`. Text and
  media forward paths, which had separate send/return blocks, are unified
  into one send + one persist; the result message for each is unchanged.
  Persistence is best-effort, like every other send: a store failure never
  fails a message WhatsApp already accepted. No migration — the
  `is_forwarded` column already existed; `persistOwnSend` gains an
  `isForwarded` argument and carries it through the `ON CONFLICT` upsert.
  Tests: `TestPersistOwnSendForwardFlag`, `TestPersistOwnSendForwardUpsert`.

## [2.6.2] - 2026-11-29

### Added

- **`pin` command** — `pont pin <msg-id> --chat <jid>` pins a message
  for everyone (`--remove` unpins). Sends the top-level
  `PinInChatMessage` protocol payload (PIN_FOR_ALL/UNPIN_FOR_ALL,
  key via canonical BuildMessageKey semantics, SenderTimestampMS),
  which whatsmeow's send path maps to the wire's edit=2 attribute.
  Sender resolution mirrors reactions: store sender lookup, empty
  JID → own message (FromMe), bare group LID digits → HiddenUserServer
  JID (Participant), absent row → own-message fallback (same as
  revoke). Pin duration is server-defaulted — the proto carries no
  duration field. Receipts: live pin of the Anas contract in the
  witness group, Nov 29 2026.
- **teamsctl: `messages --since <epoch-ms>`** — first-ingest history
  flood guard. Only messages whose `originalarrivaltime` >= the epoch
  are emitted (boundary INCLUSIVE; both the table and `--json`; absent/
  unparseable times kept). Receipts: 39 no-fact dispositions in one
  close (Nov 9 2026) and 40 historical ids registered NEW on a first
  pull of an old DM (Nov 12 2026, twice) — pass the ledger cursor.
- **teamsctl: `--tz <IANA-name>` on `chats` + `messages`** — table
  Time columns render in a zone (e.g. `--tz Asia/Dubai`, replacing
  hand-converted +4). Default output stays UTC byte-identical;
  `--json` keeps the raw UTC field and the `last_chats.json` index
  stays canonical UTC; invalid zone names are usage errors (exit 2 —
  a new usage-vs-runtime exit-code split).
- **`phones` message field (read-time, no migration).** Contact-card
  rows surface their dialable numbers in every output format:
  `ParseVCardPhones` parses the stored vcard's TEL entries at scan
  time, so legacy vcard rows (migration v6) become readable too. A
  shared number is visible at `messages` time instead of hiding in
  the `vcard` column behind a "👤 name" content line (receipt: a
  forwarded director's contact card read as "no number arrived",
  Nov 11 2026).
- **`is_forwarded` message field (store migration v7).** Incoming and
  history-synced messages now persist the protocol's own
  `ContextInfo.IsForwarded` flag: `true` = forwarded, `false` =
  original (both positive protocol facts), absent = pre-v7 legacy row
  (never guessed). Surfaces in `messages` / `search` / `export` /
  `context` output across all formats. A forwarded voice note is no
  longer indistinguishable from the sender's own words.

### Security

- **teamsctl: ic3 Bearer host allowlist.** `media` downloads attach the
  token only to `*.asyncgw.teams.microsoft.com` / `*.asm.skype.com`
  (media URLs come from chat messages — any other host, and any
  redirect out of the allowlist, is refused before contact).
  Transport errors print with URL query strings redacted (tempauth
  credentials live there).
- **teams: permanent PII/secret scanner** (`internal/scrub`) over all
  module text files: known real identifiers, flagged names/emails/
  hosts, base64 payloads decoding to flagged content or Arabic+URL
  shapes, and any non-synthetic GUID. All testdata/tests scrubbed to
  synthetic values (the Swift-card base64 payload included).

### Fixed

- **teamsctl: ic3 refresh survives a stale page-less Chrome holding
  the CDP port.** Live receipt Nov 12 2026 16:33 GST: the prior day's
  refresh Chrome sat 24h with NO page target while holding port 9341
  — every command failed "cdp attach: no page target" and recovery
  meant killing the PID by hand (~24h recurrence). Refresh-time attach
  now detects the corpse signature fast (endpoint answers, no page
  target), inspects the port holder, and when its cmdline carries
  BOTH our exact `--remote-debugging-port` and
  `--user-data-dir=<profile>` argv tokens (our own stale instance)
  terminates it, relaunches a fresh headless Chrome on the profile,
  and retries the attach. A foreign or unidentifiable holder is never
  killed — the error names its PID and full cmdline. Wired into every
  CDP lane (harvest/refresh, SharePoint intercept, OneDrive scan,
  fluid).
- **teamsctl: `--json` prints the top-level array** (the fixture
  contract) instead of the API envelope object; items are byte-
  preserved raw, merged across all fetched pages (id-deduped, cursor
  guarded), with `-n` applied after the merge; golden command tests
  pin chats/messages output to the fixtures item-by-item. Output no
  longer HTML-escapes content (`\u003c` soup broke parity).
- **teamsctl: `--dry-run` can no longer become a live send** — a value
  flag whose next arg is a flag (`send --html --dry-run`) is a loud
  usage error instead of swallowing the flag as the value.
- **teamsctl: `edit` single-wrap parity** — one shared content builder
  for dry-run and the wire (plain text wrapped + HTML-escaped exactly
  once; the double `<p><p>` divergence is gone). Plain sends escape
  literal markup (documented divergence from the fork).
- **teamsctl: `dm` refuses ambiguous people matches** (lists
  candidates + the MRI escape hatch) and parses flags (`--dry-run`
  no longer ships as message text).
- **teamsctl: send receipts are required** — a 2xx with no Arrival id
  is an "indeterminate write outcome" error (re-read + verify, never
  blind re-send).
- **teamsctl CDP/auth lanes:** events decode their payload from
  `params` (SharePoint interception was dead on arrival); calls
  bounded by timeouts + connection-closed (no hangs on browser death);
  64 MiB read limit; launcher reaped; Chrome kill regex anchors the
  port exactly and only kills browsers the process launched
  (attach-first ownership); silent refresh cools down after a failure
  (watch no longer relaunches Chrome every tick).
- **teamsctl harvest:** JS scans guard every `JSON.parse`, pick the
  matching token with the latest unexpired `expiresOn`, and the
  readiness probe requires a live entry (stale profiles no longer
  pass); `JWTExpiry` returns 0 instead of fabricating now+1h; a
  region-detection miss no longer clobbers the stored region.
- **teamsctl token store:** atomic saves (temp file + rename, 0600
  forced every time), locked read-merge-write updates, and an account
  change (ic3 identity swap) clears the previous identity's dependent
  search/presence/SharePoint credentials.
- **teamsctl watch:** per-conversation id cursors (no duplicate
  re-emission), chronological event order, initial sync batch emitted,
  thread deltas fetched on LastMessage change (bursts no longer lose
  intervening messages).
- **teamsctl rendering:** rune-based truncation (Arabic previews stay
  valid UTF-8), own-message sender renders blank (not "Unknown"),
  captioned attachments keep their routing flags, voice cards
  classify from the top-level contentType, `fluid` timeout is an
  error (never silent empty output), react/media/file/fluid lookups
  paginate (200×5) instead of a single 30–60-message window, full-id
  resolution no longer needs a loadable chat index, `printJSON`
  propagates writer errors, and JSON output writer failures exit
  non-zero.
- **CI:** `make test` now runs the teams sibling tests too.

- **`teams/` sibling module (binary `teamsctl`, provisional name) —
  Microsoft Teams personal chats with full command parity to the
  unofficial teams-cli fork** (integration branch `e08b507`). Own
  `go.mod` (the `meta/` pattern), no CGO, one dependency
  (`coder/websocket`, for the raw CDP lane); stateless JSON caches
  mirroring the fork's `~/.teams-cli/tokens.json` +
  `last_chats.json` shapes. Command surface: `login`/`logout`,
  `chats`, `messages`, `send` (`--html`/`--html-file`/`--dry-run`),
  `dm`, `members`, `find`, `edit`, `delete`, `react`, `media`, `file`,
  `send-voice`, `send-file`, `fluid`, `watch` (JSONL), `activity`,
  `recordings`, `transcript`. Browser lanes (token harvest, Fluid
  fetch, SharePoint interception) ride raw CDP on a real Chrome — no
  Node/Playwright. Trap-catalog laws encoded and unit-tested:
  chat-id resolution (full-id passthrough, ≥4-char suffix fallback,
  ambiguity refusal, churn-proofing), int64 `clientmessageid`,
  chatsvc header family, token expiry + never-save-expired-harvest,
  UTC table timestamps, tombstone surfacing, dry-run never sends.
  `messages`/`chats --json` print the raw API body — shape-identical
  to the redacted live fixtures, round-trip-proven key-by-key in
  tests. Build/test: `make build-teams` / `make test-teams` (phase 1
  — build + unit tests only; live smoke is phase 2, operator-gated).

### Fixed

- **Media captions now extract as message content.** Incoming
  captioned image/video/document messages store their caption in
  `content` (searchable, visible in `messages`/`context`/`export`,
  carried on watch event descriptions, quoted-reply snapshots and
  forwards). Proven Nov 23 2026: a client notes batch arrived as
  image+caption and the caption was invisible to every read lane.
  Upgrading does NOT reconstruct text on rows saved before the fix —
  those heal only if the message is re-delivered by a fresh sync.
- **Envelope wrappers are unwrapped in every extractor.** History-sync
  payloads and quoted snapshots can arrive still wrapped
  (document-with-caption, ephemeral, view-once v1/v2/v2ext, edited);
  wrapped messages previously produced empty text AND empty media
  type, so history ingest skipped them entirely.
- **FTS delete triggers carry old content (store migration v8).** The
  update/delete triggers issued the FTS5 external-content 'delete'
  command without content, so indexed terms survived every content
  change — search kept matching stale text. v8 rebuilds the index.
- **Human-format truncation is rune-safe.** `--format human` truncated
  strings by bytes, splitting multi-byte scripts mid-rune into invalid
  UTF-8 (an Arabic caption cut at 47 bytes).
- **Outgoing reply previews keep media captions.** Quoting a captioned
  media message previously replaced its text with an emoji placeholder.
- **Sent messages self-persist** (d45aa17) and **1:1 reply quotes set
  `ContextInfo.Participant`** (b74daa6).

## [2.5.0] - 2026-10-25

### Added

- **Quoted-reply capture (store + descriptions).** Incoming replies
  now persist their quoted target: `reply_to_id` (protocol
  `ContextInfo.StanzaID`) plus `reply_to_text` — a 480-rune text
  snapshot of the quoted message — in `messages` (migration v4, new
  records only; legacy rows stay NULL per the never-guess rule). The
  fields surface in `messages`/`search`/`export` JSON
  (`reply_to_id`, `reply_to_text`, omitted when absent) and in watch
  `MessageDescription` events. Replies ride any wrapper (extended
  text, images, documents, voice notes, stickers, locations,
  contacts, polls), all walked. Previously a stored reply was
  indistinguishable from a standalone message — the quoted context
  (phone-sent originals, cross-chat quotes, pre-adoption rows) was
  unrecoverable from the store (proven 2026-10-21: a partner's
  «ارسلت له هذا الرد بعد مراجعتك» quoted-reply could not be
  resolved to its target).

### Fixed

- **Text forwards carry the "Forwarded" label.** `forward` of a text
  message now sends an `ExtendedTextMessage` with `ContextInfo`
  (`IsForwarded`, `ForwardingScore: 1`) instead of a bare
  `Conversation` — matching the media-forward path (2.4.2). Previously
  text forwards arrived indistinguishable from original messages
  (proven 2026-10-21 relaying check-ins to a family chat).

- **Failed sends exit non-zero.** `send` (text and media), `forward`,
  `react`, and `delete` reject missing receipts, unsuccessful results,
  and empty message IDs before printing success. Audio caption follow-up
  failures now propagate an error, including the already-sent media ID.
  Command failures exit 1 with errors on stderr; argument/flag validation
  errors exit 2; successful actions exit 0.

- **Media forwards re-send the TRUE direct-path (undownloadable-forward
  fix).** Forwarding media now re-sends the protocol's OWN
  `direct_path` + `media_key_timestamp`, persisted at capture
  (migration v5, new records only; legacy rows stay NULL per the
  never-guess rule). Previously the direct-path was SYNTHESIZED from
  the URL by stripping its `?oh=` auth token — an invalid reference
  embedded beside a valid URL: URL-first clients fetched fine, but
  directPath-first clients (Android) hit the dead path, their
  mediaRetryRequest went to a disconnected CLI, and the bubble died
  with "Couldn't download. Please ask that it be resent" (proven
  2026-10-25: two forwards of a live VN unfetchable on an Android
  contact while the blob itself served 200). Rows captured before v5
  forward URL-only (`DirectPath` empty) — never a synthesized path.
  `extractDirectPathFromURL` remains for the download fallback lane.

### Added

- **Per-instance data directories.** `--data-dir <path>` (and env
  `PONT_DATA_DIR`; flag beats env, env beats default, `--store` still
  overrides both) points a pont process's ENTIRE state — session store,
  message DBs, media, aliases, watch journal — at one arbitrary
  directory, created 0700 on first use. With neither given, path
  resolution is byte-identical to before. This is the seam for running
  N isolated pont processes (one per WhatsApp number): two data dirs
  hold two fully separate stores, proven by test — a journal append in
  instance A is invisible to instance B's `watch`.
- **`watch` surfaces delivery receipts.** whatsmeow receipt events
  (verified against the pinned whatsmeow: this version carries them as
  `events.Receipt` — there is no `events.MessageAck`) are now journaled
  and emitted as `message.ack` events carrying the chat JID, affected
  `message_ids` (server order), `receipt_type` (whatsmeow's zero-value
  type surfaces explicitly as `delivered`; read / read-self / played /
  played-self and friends pass through), the receipt's own `timestamp`,
  `sender` (the reader, for group reads) and `is_from_me`. The full
  watch contract holds: journal-before-emit, `--since-seq` replay,
  Unix-socket fan-out and `--on-message` hooks (which now fire on
  message.ack too) — and no sink failure can kill the watcher. Receipts
  honor the same `--jid` filter as messages. `schema_version` bumps
  1.0 → 1.1: journaled lines replay verbatim, so pre-1.1 journal lines
  keep their original stamp.

## [2.4.2] - 2026-10-17

### Added

- **Media forwarding.** `forward` previously hard-failed on any non-text
  message ("media forwarding not yet supported"); forwarding media meant
  manually downloading and re-sending files. `ForwardMessage` now
  reference-forwards the original media — the stored url/direct-path,
  media key and hashes are re-sent as-is, the way official clients
  forward: no re-download, no re-upload, instant even for large media.
  image / video / audio / document are supported; stickers are rejected
  with an honest error; messages that predate media metadata capture
  fail with "incomplete media info" plus guidance. Media captions ride
  along (they live in the store's `content`), documents keep their
  original filename, and forwarded bubbles carry the WhatsApp
  «Forwarded» label via `ContextInfo.IsForwarded` + `ForwardingScore`.
  Forwarded voice notes play as normal PTT bubbles without a duration
  chip (seconds/waveform are not persisted in the store). Live-proven
  Oct 17 2026 (image forward to self-chat, clean receipt, rendering
  confirmed by the operator).

## [2.4.1] - 2026-10-15

### Fixed

- **Reactions now deliver.** `react` previously built the reaction key by
  hand: it set `Participant` in 1:1 chats (canonical `BuildMessageKey`
  sets that ONLY for group chats) and omitted `SenderTimestampMS`. The
  malformed reaction was accepted by the server — clean receipt, watcher
  journal event — but silently dropped, never appearing in the chat
  (proven Oct 9 + Oct 14-15 2026, 1:1 LID chat). `SendReaction` now
  delegates to whatsmeow's own `BuildReaction`/`BuildMessageKey` for
  exact upstream parity.
- **Emoji shortcodes work.** The CLI's own documented examples
  (`react <id> "thumbsup"`) never worked — there was no shortcode
  mapping, so the literal text `thumbsup` shipped as the "emoji" and the
  server dropped it. Common shortcodes (thumbsup, heart, laugh, wow,
  sad, pray, fire, party, clap, 100...) now map to real emoji, and a
  bare U+2764 heart gains the required FE0F variation selector.

## [2.4.0] - 2026-10-14

### Fixed

- **Audio sends no longer silently drop `--caption`.** WhatsApp's
  `AudioMessage` (the voice-note bubble pont's audio lane sends) has no
  caption field in the protocol — the image/video/document branches
  attached `--caption`, the audio branch dropped it without a warning
  (proven in production Oct 14 2026: a song sent as `.ogg` + caption
  arrived caption-less). pont now delivers the caption as a separate
  text message right after the audio bubble and reports both IDs
  (`caption_message_id` in the JSON output); if the follow-up cannot be
  sent, the result says so explicitly instead of pretending success.
  `--caption` help text documents the audio-lane behavior.

## [2.3.2] - 2026-10-13

### Fixed

- **Sends are idempotent across websocket drops.** A send whose ack-wait
  died with the socket reported plain failure while the frame had often
  already been delivered — a caller's blind retry then duplicated the
  message (proven in production Oct 13 2026). All five send paths (text,
  media, forward, react, revoke) now run under a caller-generated message
  ID; on `DisconnectedError` the CLI reconnects itself (one-shot commands
  run with auto-reconnect off; whatsmeow's internal retry only waits 5s)
  and re-sends ONCE with the SAME ID — WhatsApp retry semantics dedupe
  by sender+ID, so at most one copy is ever visible. If the retry also
  fails, the new `UnknownDeliveryError` carries the message ID and chat
  so the caller can revoke (`pont delete <id> --chat <jid>`) instead of
  resending blindly. Worst-case send wall time grows to ~3min during a
  flap (75s per attempt + 30s reconnect window).

## [2.3.1] - 2026-10-12

### Fixed

- `doctor --connect` now waits (up to 10s) for the login handshake
  before reporting `logged_in` — previously it read the flag
  immediately after connect and reported healthy sessions as logged
  out (the same race WithConnection already settles)

### Changed

- Test fixtures bind timestamps as UTC `time.Time`, mirroring
  production writes. This exposed and fixed a false-negative golden:
  the `messages --after/--before` window contract had been frozen as
  an empty result — string-RFC3339 fixture rows never matched the
  driver-format window bounds. The window filter is now actually
  proven (golden regenerated and reviewed)

### Added

- Table-driven unit tests for the store query layer (consult §7, the
  last unshipped recommendation): ListChats ordering/filters/subselects,
  OldestMessageForChat incl. LID join, ListMessages windows/type
  filters, SearchMessages FTS with chat/from/type filters, GetChatName
- ParseTimeframe calendar tests (yesterday→today-midnight, week
  anchors, month start, ordering invariants)

## [2.3.0] - 2026-10-12

### Added

- `--jq <expr>`: gh-style gojq expression over the JSON output
  (P4 feature, Oct 11 rewrite consult). Applies after `--fields`
  filtering, before rendering: with `--format json` the query runs
  over the whole payload (`pont chats --jq '.[].name'`); with
  `--format jsonl` it runs per line. Results print one per line —
  strings bare (grep-able), everything else compact JSON. Non-JSON
  formats reject `--jq` explicitly. Powered by itchyny/gojq

## [2.2.0] - 2026-10-12

### Added

- `watch --socket <path>`: opt-in Unix-domain broadcast bus — every
  live event line (same JSONL bytes as stdout) is written to all
  connected subscribers; they may connect and disconnect at any time
  without killing the watcher (a stalled subscriber is dropped after a
  1s write deadline). Live events only: the journal-replay path stays
  stdout-only, and the classic stdout stream is unchanged. Watch for
  macOS's ~104-byte unix-socket path limit
- `watch --on-message <cmd>`: opt-in hook invoked per message event
  with the JSON line on stdin (run via `sh -c`, async, max 8
  concurrent, 60s cap, saturation skips with a warning). Both sinks
  are strictly AFTER journal + stdout — durability contracts come
  first, and no sink failure is fatal to the watcher (P2 fan-out tail
  from the Oct 11 rewrite consult)

## [2.1.0] - 2026-10-12

### Added

- Watch stream contract normalization: every live event line now
  carries `schema_version: "1.0"`, and message events carry the
  canonical `is_from_me` / `media_type` field names aligned with the
  store models — derived in `MarshalJSON` so alias and canonical can
  never disagree. The legacy `from_me` / `type` aliases remain as
  duplicate output for one release cycle (autoreply and other
  consumers keep working unchanged); they are removed in v3.0
- `--timeout` is now wired: it governs every bounded wait — one-shot
  `sync` (default 2m), connection auto-sync (default 30s), and the
  `auth login` initial sync (default 5m). Passing `0` or omitting the
  flag keeps each command's established default

### Fixed

- Auto-sync freshness lie: a quick-sync that TIMED OUT no longer
  records a fresh last-sync time (which suppressed auto-sync for 24h
  on unconfirmed data). Only a confirmed-complete sync stamps fresh;
  a timed-out attempt re-arms the retry gate after 10 minutes

## [2.0.0] - 2026-10-11

### Changed

- **The project is now `pont`** — an independently maintained original
  project, no longer a fork in name or source: module path
  `github.com/sinjab/pont`, binary `pont`, command identity `pont`.
  Born from whatsapp-cli (MIT, © Edd Mann) and retained with
  attribution; see README
- The Homebrew formula installs `pont` AND a `whatsapp` symlink —
  every existing script, launchd agent, and integration calling
  `whatsapp` keeps working unchanged
- Data homes are UNCHANGED (`~/.config/whatsapp-cli/...` and every
  `--store` path) and env vars keep their `WHATSAPP_*` names — no
  migration, no launchd/TCC/backup changes

## [1.4.0] - 2026-10-11

### Added

- `sender_jid` column (migration v3): the full sender JID
  (user@server) captured at both write sites — disambiguates LID vs
  phone senders sharing digits. Legacy rows stay NULL (never
  fabricated); reads and the JSON contract untouched

### Changed

- Module path is now `github.com/sinjab/whatsapp-cli` (was
  `github.com/eddmann/whatsapp-cli`) — the source identity matches the
  repository that already owns it

## [1.3.0] - 2026-10-11

### Added

- Durable watch event journal (P2): every streamed event is journaled
  to the store BEFORE emission (`watch_events`, migration v2)
- `watch --since-seq N`: replay-then-live — emits all journaled events
  after seq N (lines carry `"seq"`), then continues the live stream;
  a restarted consumer loses nothing and dedupes by id/chat/kind.
  Without the flag the output is byte-identical to the classic stream
- Journal retention: newest 10,000 rows, pruned at watch startup

## [1.2.0] - 2026-10-11

### Changed

- Store hardening (P1): WAL journal mode + busy_timeout; numbered
  migrations tracked via `PRAGMA user_version`; the FTS index rebuild
  now runs ONCE at migration instead of on every database open
- Message/chat persistence uses `INSERT .. ON CONFLICT` upserts —
  rowids stay stable and re-delivered echoes no longer null columns
- Read commands (`chats`, `messages`, `search`) are pure local queries:
  the implicit >24h auto-sync on reads was removed — refresh explicitly
  with `sync`

### Added

- Golden contract tests freezing the JSON output shapes (P0) and a
  hardened live smoke gate (unique per-run token, hash-verified media
  roundtrip)
- `(chat_jid, timestamp DESC)` index for message listing queries

## [1.1.1] - 2026-10-11

### Fixed

- `auth login --phone`: the success banner is now gated on server-confirmed
  pairing (PairSuccess + post-pair reconnect) instead of printing immediately
  after the pairing code (phantom success, #1)
- pairing failures exit honestly: code expiry, server socket loss and
  Ctrl+C report errors instead of claiming authentication
- stale never-paired device rows (empty jid, left behind by a pairing
  holder killed mid-attempt) are swept automatically at client construction

## [1.1.0] - 2026-10-11

### Added

- `watch` command for live message watching (#17)
- `auth login --phone` pairing-code linking (#18)
- `delete` command for local message deletion (#13)

### Changed

- Canonical home is now the sinjab fork (brew: `sinjab/tap/whatsapp-cli-sinjab`)
- whatsmeow protocol update (#14), media URL download fix (#15),
  QR channel error propagation (#16), document MIME fix (#8), reaction-key
  Participant fix, `WHATSAPP_LOG_LEVEL` override

## [1.0.1] - 2026-05-26

### Changed

- Require Go 1.25.10 to pick up current Go standard-library security fixes
- Refresh Cobra and QR terminal dependencies for CLI maintenance

### Fixed

- Update whatsmeow for improved WhatsApp protocol stability (#6)

## [1.0.0] - 2026-05-20

### Added

- Request on-demand historical chat pages with `whatsapp backfill`
- Report backfill progress with requested pages, synced message count, and availability of older messages

### Changed

- Require Go 1.25+ and refresh WhatsApp, SQLite, and supporting dependencies
- Wait briefly after history sync completion so late-arriving messages are persisted before commands continue

### Fixed

- Resolve LID senders to phone-number JIDs for quoted replies in group chats (#2)
- Improve WhatsApp auth stability with the latest whatsmeow client updates
- Prevent empty local stores from being treated as completed offline syncs
- Use the current reflect pointer kind when rendering selected output fields

## [0.2.1] - 2026-01-20

### Changed

- Release workflow now extracts version and release notes automatically from CHANGELOG.md

## [0.2.0] - 2026-01-02

### Added

- Automatic sync when data is stale
- GitHub Pages landing site
- Homebrew tap auto-update to release workflow

### Changed

- Wrap terminal animation in IIFE with ES6 conventions
- Update whatsmeow to latest version for auth stability
- Clarify CLI is available as an Agent Skill, not follows the standard

### Fixed

- Increase golangci-lint timeout to 5 minutes

## [0.1.0] - 2025-12-23

### Added

- Initial whatsapp-cli implementation

### Fixed

- Use macos-15-intel instead of deprecated macos-13

[1.0.1]: https://github.com/eddmann/whatsapp-cli/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/eddmann/whatsapp-cli/compare/v0.2.1...v1.0.0
[0.2.1]: https://github.com/eddmann/whatsapp-cli/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/eddmann/whatsapp-cli/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/eddmann/whatsapp-cli/releases/tag/v0.1.0
