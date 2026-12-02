package store

import (
	"path/filepath"
	"testing"
)

// TestFTSTriggersStayCurrentOnUpdate: an UPDATE of messages.content
// must retire the OLD terms from the FTS index. Red-first proven Nov
// 23 2026 (pont caption consult R1, codex lane + router in-memory
// probe): the messages_au/messages_ad triggers issued the FTS5
// external-content 'delete' command WITHOUT content, which deletes an
// EMPTY document — the previously indexed terms survived, so search
// matched stale text (and the caption-heal upsert path would too).
func TestFTSTriggersStayCurrentOnUpdate(t *testing.T) {
	dir := t.TempDir()
	db := openT(t, filepath.Join(dir, "m.db"))

	if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES ('h@lid','H')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Messages.Exec(`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me)
		VALUES ('F1','h@lid','h','captionneedle','2026-11-23T12:00:00Z',0)`); err != nil {
		t.Fatal(err)
	}

	// Sanity: the fresh term is searchable before the update.
	if !ftsMatches(t, db, "captionneedle") {
		t.Fatal("precondition: fresh term should match before update")
	}

	if _, err := db.Messages.Exec(`UPDATE messages SET content='replacementneedle' WHERE id='F1'`); err != nil {
		t.Fatal(err)
	}

	if ftsMatches(t, db, "captionneedle") {
		t.Fatal("stale term still matches after content update — FTS delete trigger loses old content")
	}
	if !ftsMatches(t, db, "replacementneedle") {
		t.Fatal("new term does not match after content update")
	}

	// DELETE must retire terms too.
	if _, err := db.Messages.Exec(`DELETE FROM messages WHERE id='F1'`); err != nil {
		t.Fatal(err)
	}
	if ftsMatches(t, db, "replacementneedle") {
		t.Fatal("term still matches after row delete — FTS delete trigger loses old content")
	}
}

func ftsMatches(t *testing.T, db *DB, term string) bool {
	t.Helper()
	rows, err := db.Messages.Query(
		`SELECT COUNT(*) FROM messages JOIN messages_fts ON messages.rowid = messages_fts.rowid WHERE messages_fts MATCH ?`, term)
	if err != nil {
		t.Fatalf("fts query %q: %v", term, err)
	}
	defer func() { _ = rows.Close() }()
	var n int
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	return n > 0
}
