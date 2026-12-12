---
name: whatsapp
description: Query WhatsApp chats, messages, contacts, groups. Send, forward, react, post statuses (stories). Use when the user asks about their WhatsApp messages, wants to search history, send messages, post a status, or manage chats.
---

# whatsapp-cli Skill

Query and manage WhatsApp data via the `whatsapp` CLI.

## Prerequisites

- Install CLI: `curl -fsSL https://raw.githubusercontent.com/eddmann/whatsapp-cli/main/install.sh | sh`
- Authenticate: `whatsapp auth login` (scan QR code)

## Quick Context

Get aggregated WhatsApp data in one call:

```bash
whatsapp context                    # Connection status + recent chats with messages
whatsapp context --chats 10         # More recent chats
whatsapp context --messages 20      # More messages per chat
```

Messages come from a local database. Run `whatsapp sync` to fetch latest messages if history seems stale.

## Commands

Run `whatsapp --help` or `whatsapp <command> --help` to discover all options.

### Chats & Messages

```bash
whatsapp chats [--query NAME] [--groups] [--limit N]
whatsapp messages <JID> [--timeframe today] [--type image] [--limit N]
whatsapp messages --all [--groups | --no-groups] [--timeframe today] [--after RFC3339] [--before RFC3339] [--type image] [--limit N]   # newest first across all chats (local read); --no-groups = direct chats only (@s.whatsapp.net / @lid threads)
whatsapp search "keyword" [--chat JID] [--timeframe this_week]
```

### Send, Forward, React, Status

```bash
whatsapp send <JID> "message" [--file photo.jpg] [--reply-to MSG_ID]
whatsapp forward <TO_JID> <MSG_ID> --from <SOURCE_JID>
whatsapp react <MSG_ID> "thumbsup" --chat <JID>
whatsapp status post [--file photo.jpg] [--caption TEXT]   # post an image/video status (story); or: whatsapp status post "TEXT"
whatsapp status text <TEXT> [--background "#RRGGBB"|NAME]  # text status, optionally on a colour
```

### Groups

```bash
whatsapp groups [JID]               # List or get info
whatsapp groups join <CODE>         # Join via invite
whatsapp groups leave <JID>
```

### Other

```bash
whatsapp contacts [--query NAME] [--sync]
whatsapp whois <phone|jid> [--online] [--save-avatar DIR]   # who is behind a number; offline by default (--online connects without syncing; pont records learned LID↔phone pairs and whatsmeow also updates session.db — see `pont whois --help`)
whatsapp alias [JID NAME] [--remove]                        # deprecated: use your contact store + whois
whatsapp download <MSG_ID> --chat <JID>
whatsapp export <JID> [--output file.json]
whatsapp sync [--follow]
whatsapp doctor [--connect]
```

## JID Types

| Type       | Format                   | Example                     |
| ---------- | ------------------------ | --------------------------- |
| Individual | `<phone>@s.whatsapp.net` | `1234567890@s.whatsapp.net` |
| Privacy LID | `<digits>@lid` | `987600000101@lid` (same account as a phone JID; its digits are NOT a phone number) |
| Group      | `<id>@g.us`              | `123456789-987654321@g.us`  |

Use `whatsapp chats` to look up JIDs.

## Timeframe Presets

`last_hour`, `today`, `yesterday`, `last_3_days`, `this_week`, `last_week`, `this_month`

## Message Types

`text`, `image`, `video`, `audio`, `document`, `sticker`

## Data Units

| Field      | Format                                     |
| ---------- | ------------------------------------------ |
| timestamp    | ISO8601 with its UTC offset (e.g., `2025-12-15T10:30:00Z`, `2026-12-03T01:01:57+04:00`). `--after`/`--before` take any offset and are compared as instants. |
| jid          | WhatsApp JID (see JID Types above)         |
| is_from_me   | boolean                                    |
| is_forwarded | optional boolean: `true` forwarded, `false` original (protocol ContextInfo.IsForwarded); absent = pre-v7 legacy row |

## Common Patterns

```bash
# Find a chat and read messages
whatsapp chats --query "John" | jq -r '.[0].jid'
whatsapp messages 1234567890@s.whatsapp.net --timeframe today

# Search and reply
whatsapp search "meeting" --timeframe this_week
whatsapp send <JID> 'See you there!' --reply-to <MSG_ID>

# Filter with jq
whatsapp messages <JID> | jq '[.[] | select(.is_from_me==false)]'

# Export for analysis
whatsapp export <JID> --output chat.json
```

## Auth Status

```bash
whatsapp auth status    # Check if authenticated
whatsapp auth login     # QR code auth
whatsapp auth logout    # Clear session
```

## Exit Codes

- 0 = Success
- 1 = General error (check stderr)
- 2 = Usage error (missing/invalid arguments, flags, or RFC3339 timestamps)
