package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestIdentityTrafficSeparatesPhoneAndLIDWithSameDigits verifies that
// IdentityTraffic matches by address class: a phone query must never count
// rows whose sender_jid ends in @lid (even when bare digits match), and a
// LID query must never count @s.whatsapp.net rows. A legacy bare-digits
// group row with NULL sender_jid states no class and is not guessed.
func TestIdentityTrafficSeparatesPhoneAndLIDWithSameDigits(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(db.CloseQuietly)

	const (
		digits     = "12025550102"
		phoneJID   = digits + "@s.whatsapp.net"
		lidJID     = digits + "@lid"
		groupPhone = "120363000000000101@g.us"
		groupLID   = "120363000000000102@g.us"
		groupFull  = "120363000000000103@g.us"
		groupAmb   = "120363000000000104@g.us"
	)

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	for _, chat := range []string{phoneJID, lidJID, groupPhone, groupLID, groupFull, groupAmb} {
		exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, chat, chat)
	}

	t0 := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(1 * time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)

	// Phone sender in groupPhone (at t1)
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		"P1", groupPhone, digits, phoneJID, "phone in group", t1)
	// Unrelated LID with identical digits in DM (at t2) and groupLID (at t3)
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		"L1", lidJID, digits, lidJID, "lid dm", t2)
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		"L2", groupLID, digits, lidJID, "lid in group", t3)
	// Legacy full-form LID sender (sender_jid NULL) in groupFull (at t0)
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, NULL, ?, ?, 0)`,
		"L3", groupFull, lidJID, "legacy full lid in group", t0)
	// Legacy bare-digits sender (sender_jid NULL) in groupAmb (at t0) — states no address class
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, NULL, ?, ?, 0)`,
		"A1", groupAmb, digits, "ambiguous legacy bare row", t0)

	// Phone query (even if caller passes both bare and full forms) must see ONLY P1.
	phoneTraffic, err := db.IdentityTraffic([]string{digits, phoneJID})
	if err != nil {
		t.Fatalf("IdentityTraffic(phone): %v", err)
	}
	if phoneTraffic.MessageCount != 1 {
		t.Errorf("phone MessageCount = %d, want 1 (must not count same-digit LID rows)", phoneTraffic.MessageCount)
	}
	if phoneTraffic.LastMessageTime == nil || !phoneTraffic.LastMessageTime.Equal(t1) {
		t.Errorf("phone LastMessageTime = %v, want %v", phoneTraffic.LastMessageTime, t1)
	}
	if !reflect.DeepEqual(phoneTraffic.SharedGroups, []string{groupPhone}) {
		t.Errorf("phone SharedGroups = %v, want [%s]", phoneTraffic.SharedGroups, groupPhone)
	}

	// LID query must see ONLY L1, L2, L3 (never P1, never A1).
	lidTraffic, err := db.IdentityTraffic([]string{digits, lidJID})
	if err != nil {
		t.Fatalf("IdentityTraffic(lid): %v", err)
	}
	if lidTraffic.MessageCount != 3 {
		t.Errorf("lid MessageCount = %d, want 3 (must not count same-digit phone rows)", lidTraffic.MessageCount)
	}
	if lidTraffic.LastMessageTime == nil || !lidTraffic.LastMessageTime.Equal(t3) {
		t.Errorf("lid LastMessageTime = %v, want %v", lidTraffic.LastMessageTime, t3)
	}
	if !reflect.DeepEqual(lidTraffic.SharedGroups, []string{groupLID, groupFull}) {
		t.Errorf("lid SharedGroups = %v, want [%s %s]", lidTraffic.SharedGroups, groupLID, groupFull)
	}
}
