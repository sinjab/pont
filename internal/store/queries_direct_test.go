package store

// `--no-groups` is documented as one-to-one chats only. It used to be
// `chat_jid NOT LIKE '%@g.us'`, which is "not a group" — a different set:
// the status thread (status@broadcast), broadcast lists (@broadcast) and
// newsletters/channels (@newsletter) all passed the filter.

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestListMessagesNoGroupsIsDirectChatsOnly(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.CloseQuietly() })

	chats := []struct{ jid, name string }{
		{"15550100001@s.whatsapp.net", "Alice Demo"}, // direct, phone thread
		{"90055500000001@lid", "Bob Demo"},           // direct, LID thread
		{"120363000555000001@g.us", "Alpha Group"},   // group
		{"status@broadcast", "Status"},               // the account's own status thread
		{"123456789@newsletter", "A Channel"},        // newsletter / channel
		{"120363000555000002@broadcast", "A List"},   // broadcast list
	}
	for i, c := range chats {
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, c.jid, c.name); err != nil {
			t.Fatalf("insert chat %s: %v", c.jid, err)
		}
		id := "S" + strings.Repeat("0", i)
		if _, err := db.Messages.Exec(
			`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
			id, c.jid, c.jid, "msg "+id, queryFixtureTime(t, "2026-10-05T10:01:00Z")); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	direct, err := db.ListMessages(ListMessagesOptions{NoGroups: true})
	if err != nil {
		t.Fatalf("NoGroups: %v", err)
	}
	for _, m := range direct {
		if !strings.HasSuffix(m.ChatJID, "@s.whatsapp.net") && !strings.HasSuffix(m.ChatJID, "@lid") {
			t.Errorf("--no-groups returned %s (chat %s): not a direct chat", m.ID, m.ChatJID)
		}
	}
	if len(direct) != 2 {
		t.Errorf("--no-groups returned %d rows, want the 2 direct ones", len(direct))
	}

	groups, err := db.ListMessages(ListMessagesOptions{OnlyGroups: true})
	if err != nil {
		t.Fatalf("OnlyGroups: %v", err)
	}
	if len(groups) != 1 || groups[0].ChatJID != "120363000555000001@g.us" {
		t.Errorf("--groups returned %v, want only the group", msgIDs(groups))
	}
}
