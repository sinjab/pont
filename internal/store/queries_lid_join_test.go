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
	const digits = "216300000001"
	exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?, ?, 'Unrelated Person', ?)`,
		digits, "15550000009", queryFixtureTime(t, "2026-10-01T08:00:00Z"))

	for _, r := range []struct{ id, chat, senderJID, term string }{
		// a phone sender — sender_jid states the phone server
		{"J-PHONE", tDirect, digits + "@s.whatsapp.net", "collidephone"},
		// the LID with the very same digits — sender_jid states @lid
		{"J-LID", tGroup, digits + "@lid", "collidelid"},
		// a legacy bare sender: nothing states which server the digits belong to
		{"J-LEGACY", tGroup, "", "collidelegacy"},
	} {
		var senderJID any
		if r.senderJID != "" {
			senderJID = r.senderJID
		}
		exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, 0)`,
			r.id, r.chat, digits, senderJID, r.term+" body", queryFixtureTime(t, "2026-09-29T08:00:00Z"))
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
			term := map[string]string{"J-PHONE": "collidephone", "J-LID": "collidelid", "J-LEGACY": "collidelegacy"}[id]
			hits, err := db.SearchMessages(SearchMessagesOptions{Query: term})
			if err != nil || len(hits) != 1 {
				t.Fatalf("SearchMessages(%q): %d hits, err=%v", term, len(hits), err)
			}
			return hits[0], true
		},
	}
	// OldestMessageForChat anchors on tDirect's earliest row, which is J-PHONE.
	sites["OldestMessageForChat"] = func(id string) (Message, bool) {
		if id != "J-PHONE" {
			return Message{}, false
		}
		m, err := db.OldestMessageForChat(tDirect)
		if err != nil {
			t.Fatalf("OldestMessageForChat: %v", err)
		}
		return m, true
	}

	want := map[string]string{"J-PHONE": "<none>", "J-LID": "Unrelated Person", "J-LEGACY": "<none>"}
	for site, get := range sites {
		for id, wantName := range want {
			m, ok := get(id)
			if !ok {
				continue
			}
			if got := nameOf(m); got != wantName {
				t.Errorf("%s: %s (sender %q) sender_name = %q, want %q", site, id, m.Sender, got, wantName)
			}
		}
	}
}
