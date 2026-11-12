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
make can-release                    # Full CI (lint + test)
make build-meta                     # Build metactl (FB/IG sibling)
make build-teams                    # Build teamsctl (Teams sibling)
make test-teams                     # Test the teams sibling
```

Sibling modules (`meta/`, `teams/`) build/test standalone (`cd meta|teams && go build ./...`); no CGO for `teams/`. `teams/` is the fastest feedback loop in the repo (CGO-free) — useful for agents prioritizing verification.

## Architecture

```
cmd/pont/main.go                   # Entry point (binary: dist/pont)

internal/
├── cli/                            # Cobra commands, config, output, temporal parsing
├── store/                          # SQLite + FTS5 database, models (Chat, Message, Contact)
└── whatsapp/                       # WhatsApp client (connection, sync, messaging, media)

meta/                               # FB/IG sibling module (binary: dist/metactl)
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
        result, err := client.SendTextMessage(jid, message)
        if err != nil {
            return err
        }
        return Output(result)
    })
}
```

### Testing

Pont-core tests use `go test -tags sqlite_fts5` (sibling modules run plain `go test ./...`). Manual testing: `./dist/pont doctor` and `./dist/pont auth status`.

Hard rules for agents: never touch the operator's live session/message store on
this machine — tests must use temp dirs (`--data-dir`/`PONT_DATA_DIR` or
`t.TempDir()`); merge whatsmeow version bumps only after the live smoke test
passes (`scripts/smoke-test.sh` on the dedicated smoke device — green CI cannot
see the WhatsApp network). Pont core's watch JSONL envelope is contract-frozen by
`internal/cli/watch_envelope_test.go` goldens (regenerate deliberately with
`go test -tags sqlite_fts5 ./internal/cli/ -update`).

The `teams/` module must not touch the live teams-cli installation or its
runtime state (`~/.local/bin/teams-cli`, `~/.teams-cli/`) and must make no
live Teams network calls from builds, tests, or dev loops; live smoke is
operator-gated (phase 2), and teamsctl dev runtime state stays under
`teams/dev-state/`.
teamsctl may terminate only processes whose full cmdline provably matches its own launch shape (exact port flag AND exact profile argument, span-end proven — end-of-cmdline or a closed allowlist of follow-up spans: --no-first-run, --headless=new, about:blank; a bare "-" prefix is NOT proof); pattern-based or wildcard kills are forbidden.

teams test fixtures live in `teams/testdata/` and are enforced synthetic by
`internal/scrub` — new fixtures must pass that scanner (single-char-repeat
GUIDs, no real names/emails/hosts, no unscanned base64 payloads).
CDP-lane tests must never touch live port 9341 or any real Chrome — the cdp package exposes the process-touching paths as testable seams (listPortHolders, terminateHolder, killChromeFn, pagelessHolder, readCmdline, spawnDirect/spawnOpen); production kill/terminate/list code runs exclusively through them — test
the detection/decision logic through seams and httptest servers (recovery
code can terminate processes; a test reaching the live lane could kill the
operator's Chrome).

### Data Units

Invalid `--tz`/`--since` values are usage errors: exit 2 (0 ok, 1 runtime).
All timestamps ISO8601 UTC, stored/emitted; teams table renders may convert via `--tz` (raw `--json` fields and cached indexes stay UTC — do not "fix" the zone render back to hardcoded UTC). JIDs: `phone@s.whatsapp.net` (individual), `id@g.us` (group).
