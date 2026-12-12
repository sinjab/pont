package store

// The read side filled a LID sender's name through
// `LEFT JOIN lid_mappings l ON m.sender = l.lid` — bare digits against the
// LID key, at all three read sites (OldestMessageForChat, ListMessages,
// SearchMessages). messages.sender holds bare digits for PHONE senders
// too, so a phone sender whose digits equaled somebody else's LID was
// shown with that person's name. The join applies only to a row that
// states its sender is a LID: sender_jid (migration v3) ending in @lid, or
// a sender stored as a full @lid JID. A legacy bare sender with no
// sender_jid states nothing, and nothing is guessed from its digits.

import (
	"testing"
)

func TestLIDNameJoinAppliesOnlyWhenTheRowStatesALID(t *testing.T) {
	db := fixtureDB(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec: %v", err)
		}
	}

	// tDirect's phone digits are also an unrelated account's LID.
	const (
		digits      = "216300000001"
		chatLID     = "120363000000000201@g.us"
		chatLIDFull = "120363000000000202@g.us"
		chatLegacy  = "120363000000000203@g.us"
	)
	for _, chat := range []string{chatLID, chatLIDFull, chatLegacy} {
		exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, chat, chat)
	}
	exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?, ?, 'Unrelated Person', ?)`,
		digits, "15550000009", queryFixtureTime(t, "2026-10-01T08:00:00Z"))

	cases := []struct {
		id, chat, sender, senderJID, term, wantName string
	}{
		// a phone sender — sender_jid states the phone server
		{"J-PHONE", tDirect, digits, digits + "@s.whatsapp.net", "collidephone", "<none>"},
		// the LID with the very same digits — bare sender, sender_jid states @lid
		{"J-LID", chatLID, digits, digits + "@lid", "collidelid", "Unrelated Person"},
		// full-form @lid sender with NULL sender_jid against a bare l.lid row
		{"J-LID-FULL", chatLIDFull, digits + "@lid", "", "collidelidfull", "Unrelated Person"},
		// a legacy bare sender: nothing states which server the digits belong to
		{"J-LEGACY", chatLegacy, digits, "", "collidelegacy", "<none>"},
	}
	chatByID := map[string]string{}
	termByID := map[string]string{}
	want := map[string]string{}
	for _, r := range cases {
		var senderJID any
		if r.senderJID != "" {
			senderJID = r.senderJID
		}
		exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, 0)`,
			r.id, r.chat, r.sender, senderJID, r.term+" body", queryFixtureTime(t, "2026-09-29T08:00:00Z"))
		chatByID[r.id] = r.chat
		termByID[r.id] = r.term
		want[r.id] = r.wantName
	}

	nameOf := func(m Message) string {
		if m.SenderName == nil {
			return "<none>"
		}
		return *m.SenderName
	}
	byID := func(msgs []Message) map[string]Message {
		out := map[string]Message{}
		for _, m := range msgs {
			out[m.ID] = m
		}
		return out
	}

	sites := map[string]func(id string) (Message, bool){
		"ListMessages": func(id string) (Message, bool) {
			msgs, err := db.ListMessages(ListMessagesOptions{})
			if err != nil {
				t.Fatalf("ListMessages: %v", err)
			}
			m, ok := byID(msgs)[id]
			return m, ok
		},
		"SearchMessages": func(id string) (Message, bool) {
			term := termByID[id]
			hits, err := db.SearchMessages(SearchMessagesOptions{Query: term})
			if err != nil || len(hits) != 1 {
				t.Fatalf("SearchMessages(%q): %d hits, err=%v", term, len(hits), err)
			}
			return hits[0], true
		},
		"OldestMessageForChat": func(id string) (Message, bool) {
			m, err := db.OldestMessageForChat(chatByID[id])
			if err != nil {
				t.Fatalf("OldestMessageForChat(%s): %v", chatByID[id], err)
			}
			if m.ID != id {
				t.Fatalf("OldestMessageForChat(%s) returned %s, want %s", chatByID[id], m.ID, id)
			}
			return m, true
		},
	}

	for site, get := range sites {
		for id, wantName := range want {
			m, ok := get(id)
			if !ok {
				t.Errorf("%s: missing %s", site, id)
				continue
			}
			if got := nameOf(m); got != wantName {
				t.Errorf("%s: %s (sender %q) sender_name = %q, want %q", site, id, m.Sender, got, wantName)
			}
		}
	}

	// If lid_mappings holds both bare and full-JID rows for the same LID,
	// the join must still emit each message once (no row fan-out).
	exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?, ?, '', ?)`,
		digits+"@lid", "15550000009", queryFixtureTime(t, "2026-10-01T08:00:00Z"))
	msgs, err := db.ListMessages(ListMessagesOptions{ChatJID: chatLIDFull})
	if err != nil {
		t.Fatalf("ListMessages(chatLIDFull): %v", err)
	}
	if len(msgs) != 1 || nameOf(msgs[0]) != "Unrelated Person" {
		t.Fatalf("dual lid_mappings rows: got %d messages (%+v), want 1 named 'Unrelated Person'", len(msgs), msgs)
	}
}
