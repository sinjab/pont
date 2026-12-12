# AGENTS.md

This file provides guidance to AI coding agents when working with code in this repository.

## Project Overview

pont is a terminal-messaging CLI family: `pont` (WhatsApp, this module), `meta/`→`metactl` (FB/IG), `teams/`→`teamsctl` (Teams personal chats) — each sibling owns its README (`meta/README.md`, `teams/README.md`); this file covers the pont core. Machine-readable output (JSON, JSONL, CSV, TSV, human tables).

## Development Commands

```bash
make build                          # Build binary (requires CGO)
make run CMD="chats --limit 5"      # Run CLI command
make test                           # Run all tests
make lint                           # Check linting
make fmt                            # Format code
make vet                             # go vet across every module (part of can-release)
make can-release                    # Full CI (lint + vet + test)
make build-meta                     # Build metactl (FB/IG sibling)
make build-teams                    # Build teamsctl (Teams sibling)
make test-teams                     # Test the teams sibling
make set-version VERSION=x.x.x      # Stamp the version (the release workflow's build job runs this)
```

## Release lane

`.github/workflows/release.yml` fires on a `v*.*.*` tag push (tags are pushed only by the life repo's release gate) or `workflow_dispatch`. Jobs: `verify` (== `make can-release`) → 3-OS build → GitHub release → tap bump on `sinjab/homebrew-tap` via the `TAP_SSH_KEY` write deploy key (auth stays deploy-key-scoped — never widen it to a user token). Invariants (verified Dec 2 2026): the `Bump formula` step stays idempotent (`git diff --quiet` → green no-op; a re-run for a shipped tag must never go red on a clean tree), and same-ref runs serialize via `concurrency: release-<ref>` with `cancel-in-progress: false`.

Sibling modules (`meta/`, `teams/`) build/test standalone (`cd meta|teams && go build ./...`); no CGO for `teams/`. `teams/` is the fastest feedback loop in the repo (CGO-free) — useful for agents prioritizing verification.

## Architecture

```
cmd/pont/main.go                   # Entry point (binary: dist/pont)

internal/
├── cli/                            # Cobra commands, config, output, temporal parsing
├── store/                          # SQLite + FTS5 database, models (Chat, Message, Contact)
└── whatsapp/                       # WhatsApp client (connection, sync, messaging, media)

meta/                               # FB/IG sibling module (binary: dist/pont-meta)
teams/                              # Teams sibling module (binary: dist/teamsctl, CGO-free)
```

Pont core requires Go 1.26+, CGO enabled, SQLite with FTS5 (the teams module is deliberately CGO-free). FFmpeg optional for audio.

### Key Pattern

Commands use shared helpers for database and client setup:

```go
// Database-only (chats, messages, search)
func runChats(cmd *cobra.Command, args []string) error {
    return WithDB(func(db *store.DB) error {
        chats, err := db.ListChats(store.ListChatsOptions{...})
        if err != nil {
            return err
        }
        return Output(chats)  // Auto-serialized based on --format
    })
}

// With WhatsApp connection (send, sync)
func runSend(cmd *cobra.Command, args []string) error {
    return WithConnection(func(db *store.DB, client *whatsapp.Client) error {
        result, err := client.SendText(recipient, text, replyToMessageID)
        if err != nil {
            return err
        }
        return Output(result)
    })
}
```

### Testing

Pont-core tests use `go test -tags sqlite_fts5` (sibling modules run plain `go test ./...`). Manual testing: `./dist/pont doctor` and `./dist/pont auth status`.

Hard rules for agents. **pont core:** never touch the operator's live session/message store on
this machine — tests must use temp dirs (`--data-dir`/`PONT_DATA_DIR` or
`t.TempDir()`); merge whatsmeow version bumps only after the live smoke test
passes (`scripts/smoke-test.sh` on the dedicated smoke device — green CI cannot
see the WhatsApp network). Pont core's watch JSONL envelope is contract-frozen by
`internal/cli/watch_envelope_test.go` goldens (regenerate deliberately with
`go test -tags sqlite_fts5 ./internal/cli/ -update`).
- **Identities are never resolved by digits.** A LID mapping is read only through a
  LID address or a verified pair (`internal/whatsapp/identity.go`); the read-side join
  applies only to rows that state a LID (`lidNameJoin`, `internal/store/queries.go`);
  traffic counts are isolated by address class (`IdentityTraffic`,
  `internal/store/identity.go`); bare and full spellings of one LID are one claim
  (`lookupIdentity`).
- **A command that connects only to look something up** uses `WithConnectionNoSync`
  (no auto-sync, no chat-name backfill).
- **Usage errors exit 2** (`internal/cli/exit.go`): errors returned before `RunE` and
  `&usageError`-wrapped errors (bad `--after`/`--before`/`--timeframe`, mutually
  exclusive flags).
- **In-process Cobra CLI tests:** reset every package-level flag variable in
  `resetFlagGlobals()` (`internal/cli/contract_test.go`) AND the cobra-owned flag
  values (`resetAllCommandFlags()` — the implicit `--help` stays set otherwise), as
  `runMessagesCmd` / `runFixtureCmd` do — and call `resetAllCommandFlags()` in
  `t.Cleanup`; it clears `pflag.SliceValue` flags via `Replace(nil)`, never `Set("[]")`.
- **Timestamps:** pont core `messages.timestamp` is stored as TEXT in the machine's
  UTC offset (`time.Unix(...)` in `internal/whatsapp/sync.go`) and compared/ordered
  as an instant (`julianday()` on both sides, `internal/store/queries.go`); a
  time-window test may bind any offset and should include a mixed-offset case
  (`internal/store/queries_offset_test.go`); parsed `--after`/`--before` bounds are
  normalized to UTC before binding (SQLite's `julianday()` returns NULL past ±14h),
  comparisons are millisecond-precise, and `OldestMessageForChat` + `ListChats` order
  the same way.
- **This machine / fixtures:** in the DSH sandbox the default GOCACHE is not
  writable — run go with the ABSOLUTE `GOCACHE="$PWD/teams/dev-state/gocache"` and lint
  with `GOLANGCI_LINT_CACHE="$PWD/teams/dev-state/golangci-lint-cache"`. Fixtures are
  synthetic (reserved NANP 555-0100–0199, fake LIDs, invented names);
  `internal/store/hygiene_test.go` fails on the known leaks — it holds SHA-256 hashes of
  the normalized values (plus prefix-only guards where a hash cannot express the rule),
  never a decodable form; add a new leak as a hash.

**teams:** the `teams/` module must not touch the live teams-cli installation or its
runtime state (`~/.local/bin/teams-cli`, `~/.teams-cli/`) and must make no
live Teams network calls from builds, tests, or dev loops; live smoke is
operator-gated (phase 2), and teamsctl dev runtime state stays under
`teams/dev-state/`.
Teamsctl may terminate only processes whose full cmdline provably matches its own launch
shape (exact port flag AND exact profile argument, span-end proven — end-of-cmdline
or a closed allowlist of follow-up spans: --no-first-run, --headless=new,
about:blank; a bare "-" prefix is NOT proof); pattern-based or wildcard kills are
forbidden.

teams test fixtures live in `teams/testdata/` and are enforced synthetic by
`internal/scrub` — new fixtures must pass that scanner (single-char-repeat
GUIDs, no real names/emails/hosts, no unscanned base64 payloads).
CDP-lane tests must never touch live port 9341 or any real Chrome — the cdp package exposes the process-touching paths as testable seams (listPortHolders, terminateHolder, killChromeFn, pagelessHolder, readCmdline, spawnDirect/spawnOpen); production kill/terminate/list code runs exclusively through them — test
the detection/decision logic through seams and httptest servers (recovery
code can terminate processes; a test reaching the live lane could kill the
operator's Chrome).

Workflow edits: this Mac has no `actionlint` and no GNU `sed`; BSD `sed -E` rejects ERE backreferences, so release.yml's seds run only on the ubuntu runners — validate workflow edits with PyYAML and reproduce sed logic locally with `perl -i -pe`/`gsed`.

### Data Units

Invalid `--tz`/`--since` values are usage errors: exit 2 (0 ok, 1 runtime).
Pont-core timestamps are ISO8601 with their UTC offset as stored/emitted (compared/ordered as instants via `julianday()`); teams timestamps are ISO8601 UTC, where table renders may convert via `--tz` (raw `--json` fields and cached indexes stay UTC — do not "fix" the zone render back to hardcoded UTC). JIDs: `phone@s.whatsapp.net` (individual), `digits@lid` (privacy LID — messages often live HERE not on the phone JID), `id@g.us` (group).

## Message content & ingest invariants

- `messages.content` carries BOTH plain text AND image/video/document
  captions. There is no caption column. `media_type` is the ONLY
  classification axis — never infer media identity from content
  emptiness, and never branch on `content == ""` to detect media.
- `extractTextContent` (internal/whatsapp/helpers.go) is the single
  text extractor; it feeds live ingest, history sync,
  `DescribeMessage` (watch) and reply snapshots — any change shows up
  on all four. Review those paths together.
- Envelope wrappers (document-with-caption, ephemeral, view-once
  v1/v2/v2ext, edited) are unwrapped by `unwrapMessage` inside every
  extractor. Live events arrive already unwrapped by whatsmeow;
  history-sync payloads do NOT.
- `pont backfill` is a fetch-OLDER lane: it anchors BEFORE the chat's
  OLDEST stored row (`OldestMessageForChat`, ORDER BY julianday(timestamp) ASC NULLS LAST
  LIMIT 1). It cannot re-ingest recent gaps — those heal only when a
  fresh sync re-delivers the message (the upsert fills content and
  the FTS v8 triggers retire the old terms).
- Ingest fixes need one test through the real call site (history
  ingest, watch output), not just the helper. The watch-envelope
  golden builds its struct by hand — field-presence changes from
  `DescribeMessage` slip past it.
- Downstream consumers do NOT automatically inherit extractor
  changes. VERIFIED Nov 23 2026: pont-gateway does NOT import this
  library — its Real engine drives the pont CLI as a SUBPROCESS
  (exec.Command + PONT_DATA_DIR), and an embedded whatsmeow engine
  exists as an alternative that normalizes events WITHOUT message
  bodies. Propagation to the gateway = rebuild its image with the new
  pont binary; its store is separate from the CLI's.
