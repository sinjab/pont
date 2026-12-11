package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// migrations are numbered, run exactly once, and tracked via PRAGMA
// user_version (P1, rewrite-consult Oct 11 2026). Migration 1 adopts any
// pre-versioning schema, creates the chat-timestamp index, and performs the
// one-time FTS rebuild that Open() used to run on EVERY open — a write lock
// per read against 87k messages.
type migration struct {
	version int64
	name    string
	fn      func(execer) error
}

// execer is satisfied by both *sql.DB and *sql.Tx.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

var migrations = []migration{
	{
		version: 1,
		name:    "adopt baseline + chat-timestamp index + one-time FTS rebuild",
		fn: func(db execer) error {
			if err := baselineSchema(db); err != nil {
				return err
			}
			if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp DESC)`); err != nil {
				return fmt.Errorf("create idx_messages_chat_ts: %w", err)
			}
			// One-time rebuild: rows written before the FTS triggers existed,
			// or desynced by historical INSERT OR REPLACE churn, get reindexed.
			if _, err := db.Exec(`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`); err != nil {
				return fmt.Errorf("fts rebuild: %w", err)
			}
			return nil
		},
	},
	{
		version: 2,
		name:    "watch event journal (durable replay for watch consumers)",
		fn: func(db execer) error {
			_, err := db.Exec(`CREATE TABLE IF NOT EXISTS watch_events (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				ts TIMESTAMP NOT NULL,
				kind TEXT NOT NULL,
				payload TEXT NOT NULL
			)`)
			if err != nil {
				return fmt.Errorf("create watch_events: %w", err)
			}
			return nil
		},
	},
	{
		version: 3,
		name:    "sender full-JID column (new records only; legacy rows stay NULL)",
		fn: func(db execer) error {
			// sender stores only the user component - a LID user and a phone
			// user with the same digits are ambiguous. sender_jid captures the
			// full JID for NEW records; legacy rows stay NULL rather than
			// guessed (never pretend historical identifiers can be
			// reconstructed reliably).
			if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN sender_jid TEXT`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column name") {
					return fmt.Errorf("add sender_jid: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: 4,
		name:    "quoted-reply columns (reply_to_id + reply_to_text snapshot; new records only, legacy rows NULL)",
		fn: func(db execer) error {
			// A quoted reply carries its target in the protocol's
			// ContextInfo; persisting reply_to_id (+ a text snapshot of
			// the quoted message) makes every stored reply self-describing
			// even when the quoted original was phone-sent, lives in
			// another chat, or predates the store. New records only -
			// legacy rows stay NULL (same never-guess rule as sender_jid).
			for _, col := range []string{`reply_to_id TEXT`, `reply_to_text TEXT`} {
				if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN ` + col); err != nil {
					if !strings.Contains(err.Error(), "duplicate column name") {
						return fmt.Errorf("add %s: %w", col, err)
					}
				}
			}
			return nil
		},
	},
	{
		version: 5,
		name:    "true media reference columns (direct_path + media_key_timestamp; new records only, legacy rows NULL)",
		fn: func(db execer) error {
			// Forwarding media re-sends the row's media reference.
			// direct_path is the protocol's OWN signed reference from the
			// uploader; without it, forwards had to SYNTHESIZE a path by
			// stripping the URL's ?oh= auth token — an invalid reference
			// that directPath-first clients (Android) fail to download
			// permanently ("Couldn't download / ask that it be resent",
			// proven Oct 25 2026). media_key_timestamp rides the same
			// capture. New records only — legacy rows stay NULL and
			// forward URL-only (DirectPath empty, never synthesized).
			for _, col := range []string{`direct_path TEXT`, `media_key_timestamp INTEGER`} {
				if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN ` + col); err != nil {
					if !strings.Contains(err.Error(), "duplicate column name") {
						return fmt.Errorf("add %s: %w", col, err)
					}
				}
			}
			return nil
		},
	},
	{
		version: 6,
		name:    "vcard column (raw contact-card payload; new records only, legacy rows NULL)",
		fn: func(db execer) error {
			// Contact cards arrived as content "👤 <display name>" only —
			// the raw vCard body (with the shared phone numbers) was
			// dropped at ingest, so a card's number was unreachable from
			// the store (proven Oct 26 2026: a contact's writer card had to
			// be read off the phone). vcard persists the protocol's own
			// vCard payload verbatim; the display line stays in content.
			// New records only — legacy rows keep NULL and heal on
			// re-ingest (backfill) through the upsert's non-empty-guard.
			if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN vcard TEXT`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column name") {
					return fmt.Errorf("add vcard: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: 7,
		name:    "is_forwarded column (protocol ContextInfo.IsForwarded; new records only, legacy rows NULL)",
		fn: func(db execer) error {
			// Forwarded vs original was INVISIBLE in the store: the
			// protocol sets ContextInfo.IsForwarded on every forward,
			// but ingest dropped it — so a forwarded voice note was
			// indistinguishable from the sender's own words (proven
			// Nov 11 2026: an MP's voice note forwarded by a partner
			// had to be attributed by content analysis alone).
			// is_forwarded persists the protocol's own flag:
			// 1 = forwarded, 0 = original (a positive protocol fact),
			// NULL = pre-v7 legacy rows (never-guess rule). The tri-
			// state survives re-ingest: the upsert guard overwrites
			// only when the fresh event carries the field.
			if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN is_forwarded INTEGER`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column name") {
					return fmt.Errorf("add is_forwarded: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: 8,
		name:    "FTS delete triggers carry old content (stale-term fix + index rebuild)",
		fn: func(db execer) error {
			// The messages_au / messages_ad triggers issued the FTS5
			// external-content 'delete' command WITHOUT content, which
			// deletes an EMPTY document — previously indexed terms
			// survived every content update/delete, so search kept
			// matching stale text (red-first proven Nov 23 2026,
			// caption consult R1: in-memory probe + fts_trigger_test).
			// Rebuild the index so already-accumulated stale terms die.
			for _, stmt := range []string{
				`DROP TRIGGER IF EXISTS messages_au`,
				`DROP TRIGGER IF EXISTS messages_ad`,
				`CREATE TRIGGER messages_ad AFTER DELETE ON messages BEGIN
					INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.rowid, old.content);
				END;`,
				`CREATE TRIGGER messages_au AFTER UPDATE ON messages BEGIN
					INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.rowid, old.content);
					INSERT INTO messages_fts(rowid, content) VALUES (new.rowid, new.content);
				END;`,
				`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`,
			} {
				if _, err := db.Exec(stmt); err != nil {
					return fmt.Errorf("v8 fts trigger fix: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: 9,
		name:    "lid pair provenance (lid_mappings.source + phone lookup index; additive, no row rewritten)",
		fn: func(db execer) error {
			// A LID<->phone pair is only as useful as the trust a reader can
			// place in it. source records where pont learned the pair (a
			// live message's SenderAlt/RecipientAlt, history sync, a group
			// participant list, a whois --online check). Rows that predate
			// this column keep NULL — read as "legacy", never guessed.
			// Additive only: the fabricated chat shells and stored sender
			// names are a separate, gated cleanup and are not touched here.
			if _, err := db.Exec(`ALTER TABLE lid_mappings ADD COLUMN source TEXT`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column name") {
					return fmt.Errorf("add lid_mappings.source: %w", err)
				}
			}
			if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_lid_mappings_phone ON lid_mappings(phone)`); err != nil {
				return fmt.Errorf("create idx_lid_mappings_phone: %w", err)
			}
			return nil
		},
	},
}

// migrateDB applies pending migrations, each in its own transaction with
// user_version advanced inside the same transaction as the schema change.
func migrateDB(db *sql.DB) error {
	var current int64
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&current); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("migration %d begin: %w", m.version, err)
		}
		if err := m.fn(tx); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, m.version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("set user_version=%d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %d commit: %w", m.version, err)
		}
	}
	return nil
}
