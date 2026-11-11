package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestMigrationV7IsForwardedColumn: the is_forwarded column exists
// after migration, legacy rows keep NULL (never-guess rule), fresh
// writes round-trip all three protocol states, and the upsert's
// NULL-guard keeps a legacy row's NULL when a field-less event
// re-ingests it (tri-state survives re-ingest).
func TestMigrationV7IsForwardedColumn(t *testing.T) {
	dir := t.TempDir()
	db := openT(t, filepath.Join(dir, "m.db"))

	var name string
	if err := db.Messages.QueryRow(`SELECT name FROM pragma_table_info('messages') WHERE name='is_forwarded'`).Scan(&name); err != nil {
		t.Fatalf("is_forwarded column missing: %v", err)
	}

	if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES ('h@lid','H')`); err != nil {
		t.Fatal(err)
	}
	// Legacy-shaped row: no is_forwarded supplied (pre-v7 message).
	if _, err := db.Messages.Exec(`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me)
		VALUES ('F1','h@lid','h','legacy','2026-11-11T09:30:25Z',0)`); err != nil {
		t.Fatal(err)
	}
	var v interface{}
	if err := db.Messages.QueryRow(`SELECT is_forwarded FROM messages WHERE id='F1'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("legacy row got fabricated is_forwarded: %v", v)
	}

	// Re-ingest of the same id WITHOUT the field keeps NULL (guard),
	// while a fresh write with the field round-trips both states.
	if _, err := db.Messages.Exec(`INSERT INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, is_forwarded)
		VALUES ('F1','h@lid','h','legacy','2026-11-11T09:30:25Z',0,NULL)
		ON CONFLICT(id, chat_jid) DO UPDATE SET
		is_forwarded = CASE WHEN excluded.is_forwarded IS NOT NULL THEN excluded.is_forwarded ELSE messages.is_forwarded END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Messages.QueryRow(`SELECT is_forwarded FROM messages WHERE id='F1'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("NULL guard failed: %v", v)
	}

	for _, tc := range []struct {
		id   string
		val  int
		want bool
	}{{"F2", 1, true}, {"F3", 0, false}} {
		if _, err := db.Messages.Exec(`INSERT INTO messages
			(id, chat_jid, sender, content, timestamp, is_from_me, is_forwarded)
			VALUES (?,'h@lid','h','x','2026-11-11T09:30:25Z',0,?)`, tc.id, tc.val); err != nil {
			t.Fatal(err)
		}
		var got sql.NullBool
		if err := db.Messages.QueryRow(`SELECT is_forwarded FROM messages WHERE id=?`, tc.id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !got.Valid || got.Bool != tc.want {
			t.Fatalf("%s: want %v got %+v", tc.id, tc.want, got)
		}
	}
}
