# pont-teams — Microsoft Teams personal chats for pont (`teamsctl`)

A sibling Go module in the pont family (same pattern as `meta/` →
`metactl`): Microsoft Teams personal chats for the operator's tenant,
riding Teams' undocumented **chatsvc** API. This is a native-Go port of
the unofficial `teams-cli` fork (integration branch `e08b507`) with
full command parity — no Node, no Playwright, no CGO. The browser
lanes (token harvest, Fluid fetches, SharePoint interception) ride
**raw CDP on a real Google Chrome**.

Binary name `teamsctl` is provisional (follows the `metactl` family
convention) — pending operator confirmation.

## Build / test

From the pont repo root:

```bash
make build-teams    # → dist/teamsctl
make test-teams     # go test ./... inside teams/
```

Or directly: `cd teams && go build ./... && go test ./...`
(if the default Go build cache is unavailable, set
`GOCACHE="$PWD/dev-state/gocache"`).

## Command map (parity with the fork)

| command | what |
|---|---|
| `login [--headed]` | harvest ic3/search/presence tokens from a logged-in Chrome profile via CDP. Default lane is headless (`--headless=new` — silent harvest from an existing session); `--headed` for an interactive sign-in. Refuses to save an expired harvest (see auth laws). |
| `logout` | removes tokens AND the browser profile — destructive to the auto-login lane (warning printed first). To refresh tokens, re-run `login` or `mv` the tokens file aside instead. |
| `chats [-n N] [--tz Z] [--json]` | conversation list; refreshes the chat index (`last_chats.json`, always UTC). `--tz <IANA-name>` renders the table Time column in a zone (e.g. `Asia/Dubai`); invalid zone = usage error, exit 2. `--json` = raw API objects (system `48:` feeds included). |
| `messages <chat> [-n N] [--since E] [--tz Z] [--json]` | thread read. `--since <epoch-ms>` emits only messages with `originalarrivaltime` **>=** the epoch (boundary inclusive; table + `--json`) — the first-ingest history-flood guard (a first pull on an old DM registered 40 historical ids as NEW, Nov 12 2026; pass the ledger cursor). Empty (`--since ""` / `--since=`), non-numeric, and seconds-scale values (< 1e11) are usage errors (exit 2, with a multiply-by-1000 hint for seconds). `--tz` renders table times in a zone. `--json` is **NEWEST-first**, raw objects, ids/`content`/`originalarrivaltime`/`properties`/attachments/emotions intact (always UTC) — the verification tool for every structured send/edit/react. Table output is chronological, own messages show a blank sender. |
| `send <chat> [msg]` `--html H` \| `--html-file F` \| `--dry-run` | plain mode wraps in a single `<p>` (single-line only); HTML is posted **verbatim** (caller owns structure + escaping). Dry-run prints the exact body, sends nothing. |
| `dm <user> <msg>` | open/use a 1:1 (people search by name/email, or an `8:orgid:` MRI directly), send a plain opener; prints the resolved thread id for follow-up `send --html-file`. |
| `members <chat>` | thread roster (verify a thread before first use — a "Chat with X" title can be a group). |
| `find <query>` | people search (MRI lookup). |
| `edit <chat> <msgId> [text\|--html…]` | replace one of YOUR messages in place (204-empty tolerated; verify by readback). |
| `delete <chat> <msgId>` | soft-delete one of YOUR messages (leaves a tombstone row). |
| `react <chat> [like\|heart\|laugh\|surprised] --msg <id> [--remove]` | REST PUT on the message's `/properties?name=emotions` sub-resource + readback verify. Card messages with no searchable text are refused, as in the fork. No browser fallback (the fork's Playwright fallback and its `search` command — broken on this tenant — are the two deliberate parity gaps). |
| `media <chat> [id] -o <f>` | voice note / image download (AMS object URL with the ic3 Bearer; content-type-aware extension). |
| `file <chat> [match] -o <f>` | file attachment download (pre-authed tempauth URL; 403 = expired → sender re-shares). |
| `send-voice <chat> <file.mp4> [-d s]` | native voice note: AMS session registration → `sharing/audio` object → `/content/audio` upload → itemid-bound audio-card message. |
| `send-file <chat> <file> [--caption c] [--link-scope org\|anon] [--dry-run]` | OneDrive upload into *Microsoft Teams Chat Files* → share link → file-card message; staged receipts with partial-failure reporting; 250 MB single-PUT cap. |
| `fluid <chat> <msgid> [-o f]` | fetch FluidEmbedCard content (live code-blocks/Loop components that never render into chatsvc HTML) via the CLI profile's SSO hop. |
| `watch [chat] [-i s]` | JSONL event stream (see below). |
| `activity [-f notifications\|mentions\|calllogs] [-n N]` | activity feed. |
| `recordings <chat> [-n N]` | list meeting recordings shared in a thread. |
| `transcript <chat> [idx] [-f vtt\|grouped\|json] [-o p]` | download + convert a recording's transcript (Stream → VTT/grouped). |

Not ported: `search` (message search is broken on the target tenant —
the fork's command returns nothing there; the browser lane stays
canonical for it).

## Watch JSONL events

One JSON object per line on stdout:

```json
{"event":"started","chat":"19:…","interval":3}
{"event":"message","chat":"19:…","id":"1794000000000","time":"2026-11-10 07:52","sender":"Test Person One","body":"تم","flags":["media"]}
{"event":"error","chat":"19:…","error":"…"}
{"event":"stopped","chat":"19:…"}
```

`flags` carries the marker classes (`media`, `file`, `image`, `fluid`,
`tombstone`) so ledger-side pipelines can route rows without re-parsing
content.

## Auth model

- Tokens are harvested from a real Chrome (launched via
  `open -na "Google Chrome" --args --remote-debugging-port=<port>
  --user-data-dir=<profile> --no-first-run [--headless=new] about:blank`,
  then CDP navigate + evaluate): MSAL v2 `accesstoken` entries in
  `localStorage`, matched by audience (`ic3.teams.office.com`,
  `outlook.office.com/search`, `presence.teams.microsoft.com`) + the
  AMS region from the `DISCOVER-REGION-GTM` key.
- Tokens live ~1h. Every command auto-refreshes headlessly via the
  profile before reporting "no valid token".
- **Stale-holder self-heal (Nov 12 2026):** a refresh can leave a
  page-less headless Chrome corpse holding the debug port (~24h
  recurrence; every command then failed "cdp attach: no page target").
  Refresh-time attach now inspects the port holder: a process whose
  cmdline carries BOTH our exact `--remote-debugging-port` and
  `--user-data-dir=<profile>` argv ARGUMENTS is our own stale instance —
  terminated and replaced by a fresh launch, then the attach retries.
  The profile match only counts when the argument provably ends at the
  path (the next cmdline span must be one teamsctl itself emits after
  the profile flag — `--no-first-run`, `--headless=new`, `about:blank`
  — or end-of-line; a foreign `/tmp/x other` or `/tmp/x --other`
  profile renders as continuation spans and classifies foreign), and
  Chrome child processes (`--type=…`, which inherit the browser argv)
  classify foreign too. A holder that does not match (foreign server,
  unidentifiable cmdline) is NEVER killed — the error names its PID +
  full cmdline. A failed or garbled `lsof` inspection fails CLOSED:
  recovery refuses to relaunch onto a port it could not inspect
  (exit-1-with-no-output from lsof is the clean "no holders" miss).
  A profile path containing whitespace cannot be proven from `ps`
  output (it joins argv with spaces, no boundaries) — it is refused
  with an error naming the rename fix AT LAUNCH, before any spawn
  (the root fix: attach could succeed while the deferred cleanup kill
  refused on the same unprovability, orphaning the Chrome), and the
  classification/cleanup lanes refuse the same way. The post-run
  cleanup kill is gated the same way (only proven-own MAIN holders on
  the port+profile die; renderer children never hold the listen
  socket) and additionally kills the retained launched PID —
  re-verified against the launch shape first — covering the
  launched-but-not-yet-listening orphan `lsof` cannot see. A page-less
  signature is re-probed after ~500 ms before recovery fires, so a
  still-booting fresh launch is not mistaken for a corpse; the
  direct-binary launch lane reaps its Chrome child on exit (no
  zombie).
- **Expired-harvest law:** `login` checks `ic3.expires_on` before
  writing and refuses to save an already-expired harvest (the silent
  stale-profile trap), pointing at the recovery: `mv` the tokens file
  aside (kept as `tokens-expired-<date>.json`) + re-harvest with
  `--headed`.
- The AMS voice lane's `<orgid>` path segment is derived from the ic3
  JWT's `oid` claim at runtime — no tenant values in source.
- SharePoint/OneDrive tokens are per-host, cached under
  `tokens.json → sharepoint.<host>`; when missing they are intercepted
  off `/_api/` requests by driving the profile to the host (SSO hop).

## State files

Default state dir: `~/.config/teamsctl` (override: `--state-dir` or
`TEAMSCTL_STATE_DIR`; Chrome profile override: `--profile`; CDP port:
`--cdp-port` / `TEAMSCTL_CDP_PORT`, default 9341).

| file | shape |
|---|---|
| `tokens.json` | mirrors the fork's `~/.teams-cli/tokens.json` shape: `{"ic3":{"secret","expires_on"},"search":{…},"presence":{…},"region":"amer","sharepoint":{"<host>":{…}}}` — `expires_on` accepts string or number form. Saved atomically (temp file + rename), 0600 on every save. |
| `last_chats.json` | mirrors the fork's `~/.teams-cli/last_chats.json` shape: array of `{short_id,name,type,preview,time,id}` — the resolver's index. |
| `browser-profile/` | the CDP Chrome profile (the harvest/session lane). |
| `tokens-expired-<date>.json` | tokens moved aside by the recovery recipe. |

**Shadow-phase isolation (phase 2):** do NOT point `--state-dir` at the
live fork's `~/.teams-cli` — teamsctl writes (`last_chats.json`,
refreshed tokens) and `logout` would remove the shared profile dir
(never run it against shared state). Instead copy the state INTO an
isolated dir first (`mkdir -p ~/.config/teamsctl-shadow && cp
~/.teams-cli/tokens.json ~/.teams-cli/last_chats.json
~/.config/teamsctl-shadow/`) and run the shadow diff read-only from
there; the file SHAPES are compatible, so diffing `--json` output
against `teams-cli --json` output works across the two states.

During development all runtime state stays under `teams/dev-state/`
(gitignored).

## Engineering laws encoded (don't rediscover)

1. **Chat-id resolution:** `:`-bearing full ids pass through untouched;
   exact short-id match deduped by full id; suffix fallback ≥4 chars
   against the DISPLAY id column only (short ids and the id body after
   prefix/`@` strip); ambiguity across distinct threads lists candidates
   and fails — never guesses. Display-id prefixes churn between `chats`
   runs, so record full ids.
2. **`clientmessageid` must fit signed int64** — sampled exactly in
   big.Int over [10^18, 2^63−1]; no float64 anywhere.
3. **chatsvc headers:** beyond the Bearer, every request carries
   `x-ms-test-user: False`, `x-ms-migration: True`,
   `behavioroverride: redirectAs404`, and the constant `clientinfo`
   (lifted verbatim from the fork bundle; the DELETE/react/AMS lanes
   ride the worker `clientinfo` variant). Bearer alone → 911.
4. **Token TTL ~1h**, silent refresh, expired-harvest refusal (above).
5. **Timestamps render UTC by default** in `chats`/`messages` tables
   (the API's `originalarrivaltime` is UTC). `--tz <IANA-name>`
   converts the TABLE render only (e.g. `--tz Asia/Dubai` replaces
   hand-converted +4); `--json` keeps the raw field, and the
   `last_chats.json` index stays canonical UTC. Invalid zone names are
   usage errors (exit 2).
6. **Forwarded messages** carry `properties.forwardTemplateId` +
   `amsreferences` — raw properties are preserved verbatim in `--json`
   for caller-side attribution.
7. **Tombstones** (empty content + `properties.deletetime`) surface as
   `[deleted — tombstone id …]` rows; never crash, never hide.
8. **`--dry-run` never sends**; every send prints its Arrival id (the
   receipt IS the message id). A 2xx send with NO receipt is an
   "indeterminate write outcome" error — re-read and verify by id,
   never blind re-send. A value flag with no value (`--html
   --dry-run`) is a loud usage error, never a swallowed flag.
9. **Plain text is HTML-escaped** in the plain send/edit path (a
   literal `<b>` renders as text, not markup) — a deliberate,
   documented divergence from the fork, which posts plain content
   unescaped. `--html` stays verbatim either way. Edit builds its body
   with the same shared builder as its dry-run: what dry-run prints is
   exactly what the wire carries (single wrap, escaped once).
10. **The ic3 Bearer goes only to AMS hosts**
    (`*.asyncgw.teams.microsoft.com`, `*.asm.skype.com`) — media URLs
    come from chat messages, so any other host (and any redirect out
    of the allowlist) is refused before contact. Transport errors are
    printed with URL query strings redacted (tempauth lives there).
11. **A first pull on an old thread is a history flood** — the API
    returns full history with no new/old marker, so a ledger-side
    first ingest registers every historical id as NEW (39–40 manual
    dispositions: Nov 9 2026, Nov 12 2026 ×2). Ingest with
    `messages --since <epoch-ms>` (the ledger cursor; boundary
    inclusive) — absent/unparseable arrival times are kept, only
    provably-old history drops.

## JSON compatibility contract (shadow phase)

`messages <chat> --json` and `chats --json` print the **TOP-LEVEL
ARRAY of raw API items** (2-space indented, no HTML-escaping of
content) — the exact shape of the fixtures in `teams/testdata/` (the
redacted copies the tests pin): same key names, same nesting, ids as
exact strings, newest-first, merged across all fetched pages with the
`-n` limit applied after the merge. Two layers prove it: golden
command tests (fixture array → API envelope → mock server → CLI output
→ compared item-by-item against the fixture) and
`internal/api/models_test.go` (fixture → typed models → re-serialize →
key-by-key deep compare), so typed consumers lose nothing — including
explicit `null`s and present-but-empty arrays.

## Verification status (phase 1 = build only)

Unit-tested offline: resolver laws (incl. churn), int64 ids, payload
building/escaping, token expiry laws, fixture round-trips, header laws
(mock server), AMS/OneDrive wire shapes, transcript converters, table
rendering.

**Not yet live-verified** (phase 2, operator-gated, read-only first):

- [ ] `login` harvest against the real tenant (headed, operator present)
- [ ] `chats` + `chats --json` — diff vs `teams-cli chats --json` output
- [ ] `messages <full-id> --json` — id-diff vs `teams-cli messages` on
      the same thread (newest-first order, key parity, tombstone rows)
- [ ] `members`, `find` — compare rows against the fork
- [ ] `media`/`file` download on a real message (byte-compare)
- [ ] CDP port 9341 free + Chrome headless launch/kill cycle,
      including the stale page-less holder recovery (own corpse →
      replaced; foreign holder → named, never killed) and the
      own-shape-gated cleanup kill (foreign holder on the port
      survives; own main holder dies; no zombie after exit);
      a whitespace-bearing `--profile` errors before any spawn
- [ ] only after the read-only diffs are green: the send lanes, on the
      operator-designated test thread, one command at a time
- [ ] `recordings`/`transcript` against a real recording (the
      SharePoint token-interception lane is implemented but unproven
      live; treat as the lowest-confidence surface)

## Layout (the metactl pattern)

```
teams/
├── go.mod                      # own module, one dep (coder/websocket), no CGO
├── cmd/teamsctl/main.go        # entry point
├── internal/
│   ├── config/                 # paths + lifted wire constants
│   ├── cdp/                    # raw Chrome DevTools Protocol client
│   ├── auth/                   # token store, expiry laws, harvest, SP intercept
│   ├── api/                    # chatsvc/search/stream clients + models + send/ams/onedrive
│   ├── format/                 # table rows, extractors, recordings, emotions
│   ├── resolver/               # chat-id resolution laws + index cache
│   ├── transcript/             # VTT/grouped converters (pure)
│   └── cli/                    # command surface
└── testdata/                   # redacted live-shape fixtures (JSON contract)
```
