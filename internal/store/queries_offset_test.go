package store

// messages.timestamp is TEXT in the driver's format, written with whatever
// UTC offset the machine had: sync.go binds time.Unix(...) — local time —
// so a row synced on a +04:00 machine reads `2026-12-02 23:30:00+04:00`.
// Window bounds and ORDER BY compared that text. Text compares wall-clock
// digits, not instants: the row above filtered and sorted as if it were
// 23:30 UTC — four hours late — against a caller's `...Z` bound, and rows
// written under different offsets sorted by wall clock, not by time.
//
// The fixtures bind a time.Time in a fixed zone, exactly as production
// does; the driver then writes the row with that offset.

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// newOffsetDB opens a store with one chat.
func newOffsetDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.CloseQuietly() })
	if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, tDirect, "Offset Fixture"); err != nil {
		t.Fatalf("insert chat: %v", err)
	}
	return db
}

// insertAt stores a message at ts — a time.Time in whatever zone the
// caller parsed it (production shape), or a raw string for malformed rows.
func insertAt(t *testing.T, db *DB, id string, ts any) {
	t.Helper()
	if _, err := db.Messages.Exec(
		`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 0)`,
		id, tDirect, tDirect, "offset "+id, ts); err != nil {
		t.Fatalf("insert %s: %v", id, err)
	}
}

func TestListMessagesWindowComparesInstantsNotText(t *testing.T) {
	db := newOffsetDB(t)
	//              stored as                     instant (UTC)
	insertAt(t, db, "O1", queryFixtureTime(t, "2026-12-02T22:30:00+04:00")) // 18:30Z — before the window
	insertAt(t, db, "O2", queryFixtureTime(t, "2026-12-02T23:30:00+04:00")) // 19:30Z — inside
	insertAt(t, db, "O3", queryFixtureTime(t, "2026-12-02T20:30:00Z"))      // 20:30Z — inside
	insertAt(t, db, "O4", queryFixtureTime(t, "2026-12-02T19:30:00-07:00")) // Dec 3 02:30Z — after the window

	window, err := db.ListMessages(ListMessagesOptions{
		After:  "2026-12-02T19:00:00Z",
		Before: "2026-12-03T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if got := strings.Join(msgIDs(window), " "); got != "O3 O2" {
		t.Errorf("UTC window over mixed-offset rows = [%s], want [O3 O2] (O1 is 18:30Z, O4 is 02:30Z next day)", got)
	}

	// A bound stated in the rows' own offset gives the same answer.
	localWindow, err := db.ListMessages(ListMessagesOptions{
		After:  "2026-12-02T23:00:00+04:00",
		Before: "2026-12-03T04:00:00+04:00",
	})
	if err != nil {
		t.Fatalf("local window: %v", err)
	}
	if got := strings.Join(msgIDs(localWindow), " "); got != "O3 O2" {
		t.Errorf("+04:00 window over mixed-offset rows = [%s], want [O3 O2]", got)
	}
}

// TestListMessagesInclusiveBoundsAcrossOffsets: >= and <= are inclusive on
// the INSTANT. A row and a bound that name the same moment in different
// offsets are equal — text comparison put them four hours apart.
func TestListMessagesInclusiveBoundsAcrossOffsets(t *testing.T) {
	db := newOffsetDB(t)
	insertAt(t, db, "B-UTC", queryFixtureTime(t, "2026-12-02T19:30:00Z"))        // stored in UTC
	insertAt(t, db, "B-LOCAL", queryFixtureTime(t, "2026-12-03T01:30:00+04:00")) // stored in +04:00

	after, err := db.ListMessages(ListMessagesOptions{After: "2026-12-02T23:30:00+04:00"})
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	if len(after) != 2 {
		t.Errorf("--after 23:30+04:00 (19:30Z) returned %v, want both rows — B-UTC is the very instant of the bound", msgIDs(after))
	}
	before, err := db.ListMessages(ListMessagesOptions{Before: "2026-12-02T21:30:00Z"})
	if err != nil {
		t.Fatalf("before: %v", err)
	}
	if len(before) != 2 {
		t.Errorf("--before 21:30Z returned %v, want both rows — B-LOCAL (01:30+04:00) is the very instant of the bound", msgIDs(before))
	}
}

// TestListMessagesOrdersMixedOffsetRowsChronologically: newest first means
// by instant. A row whose timestamp parses as no instant has no place in
// that order: it sorts after every dated row and is never inside a window
// (unknown time is not guessed into a position).
func TestListMessagesOrdersMixedOffsetRowsChronologically(t *testing.T) {
	db := newOffsetDB(t)
	//               stored as                     instant (UTC)
	insertAt(t, db, "T-A", queryFixtureTime(t, "2026-12-03T01:00:00+04:00")) // Dec 2 21:00Z
	insertAt(t, db, "T-B", queryFixtureTime(t, "2026-12-02T22:00:00Z"))      // Dec 2 22:00Z
	insertAt(t, db, "T-C", queryFixtureTime(t, "2026-12-02T18:00:00-05:00")) // Dec 2 23:00Z
	insertAt(t, db, "T-UNDATED", "not-a-time")

	all, err := db.ListMessages(ListMessagesOptions{})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if got := strings.Join(msgIDs(all), " "); got != "T-C T-B T-A T-UNDATED" {
		t.Errorf("order = [%s], want [T-C T-B T-A T-UNDATED] (by instant, the undated row last)", got)
	}

	window, err := db.ListMessages(ListMessagesOptions{After: "2026-12-01T00:00:00Z", Before: "2026-12-31T00:00:00Z"})
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if got := strings.Join(msgIDs(window), " "); got != "T-C T-B T-A" {
		t.Errorf("window = [%s], want [T-C T-B T-A]: a row with no instant is never inside a window", got)
	}
}

// TestSearchMessagesWindowAndOrderAreOffsetAware: search shares the
// window bounds and the newest-first order, and an unparseable bound is
// the same loud usage error it is for ListMessages — never a silently
// unfiltered search.
func TestSearchMessagesWindowAndOrderAreOffsetAware(t *testing.T) {
	db := newOffsetDB(t)
	insertAt(t, db, "S1", queryFixtureTime(t, "2026-12-02T22:30:00+04:00")) // 18:30Z
	insertAt(t, db, "S2", queryFixtureTime(t, "2026-12-02T23:30:00+04:00")) // 19:30Z
	insertAt(t, db, "S3", queryFixtureTime(t, "2026-12-02T20:30:00Z"))      // 20:30Z
	insertAt(t, db, "S4", queryFixtureTime(t, "2026-12-02T19:30:00-07:00")) // Dec 3 02:30Z

	hits, err := db.SearchMessages(SearchMessagesOptions{
		Query:  "offset",
		After:  "2026-12-02T19:00:00Z",
		Before: "2026-12-03T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("search window: %v", err)
	}
	if got := strings.Join(msgIDs(hits), " "); got != "S3 S2" {
		t.Errorf("search UTC window = [%s], want [S3 S2]", got)
	}

	all, err := db.SearchMessages(SearchMessagesOptions{Query: "offset"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if got := strings.Join(msgIDs(all), " "); got != "S4 S3 S2 S1" {
		t.Errorf("search order = [%s], want [S4 S3 S2 S1] (by instant)", got)
	}

	for flag, value := range map[string]string{"after": "2026-12-02 19:00:00", "before": "yesterday"} {
		opts := SearchMessagesOptions{Query: "offset"}
		if flag == "after" {
			opts.After = value
		} else {
			opts.Before = value
		}
		rows, err := db.SearchMessages(opts)
		var invalid *InvalidTimeFilterError
		if !errors.As(err, &invalid) || invalid.Flag != flag || invalid.Value != value {
			t.Errorf("search with unparseable --%s: err=%v rows=%d, want *InvalidTimeFilterError naming the flag and value", flag, err, len(rows))
		}
	}
}

// TestWindowBoundsNormalizeExtremeOffsetsToUTC: RFC3339 permits offsets up
// to +/-23:59, whereas SQLite's julianday() rejects offsets beyond +/-14:00
// with NULL (which would silently turn the window empty). Normalizing parsed
// bounds to UTC before binding ensures every valid RFC3339 bound works.
func TestWindowBoundsNormalizeExtremeOffsetsToUTC(t *testing.T) {
	db := newOffsetDB(t)
	insertAt(t, db, "E1", queryFixtureTime(t, "2026-12-02T18:30:00Z")) // before window
	insertAt(t, db, "E2", queryFixtureTime(t, "2026-12-02T20:00:00Z")) // inside
	insertAt(t, db, "E3", queryFixtureTime(t, "2026-12-03T01:00:00Z")) // after window

	// 2026-12-03T10:00:00+15:00 == 2026-12-02T19:00:00Z
	// 2026-12-02T09:00:00-15:00 == 2026-12-03T00:00:00Z
	const (
		afterExtreme  = "2026-12-03T10:00:00+15:00"
		beforeExtreme = "2026-12-02T09:00:00-15:00"
	)
	rows, err := db.ListMessages(ListMessagesOptions{After: afterExtreme, Before: beforeExtreme})
	if err != nil {
		t.Fatalf("ListMessages extreme offsets: %v", err)
	}
	if got := strings.Join(msgIDs(rows), " "); got != "E2" {
		t.Errorf("ListMessages with +/-15:00 bounds = [%s], want [E2]", got)
	}

	hits, err := db.SearchMessages(SearchMessagesOptions{Query: "offset", After: afterExtreme, Before: beforeExtreme})
	if err != nil {
		t.Fatalf("SearchMessages extreme offsets: %v", err)
	}
	if got := strings.Join(msgIDs(hits), " "); got != "E2" {
		t.Errorf("SearchMessages with +/-15:00 bounds = [%s], want [E2]", got)
	}
}

// TestWindowBoundsMillisecondPrecision verifies the documented millisecond
// resolution of julianday()-based window comparisons and ordering.
func TestWindowBoundsMillisecondPrecision(t *testing.T) {
	db := newOffsetDB(t)
	insertAt(t, db, "MS1", queryFixtureTime(t, "2026-12-02T19:30:00.100Z"))
	insertAt(t, db, "MS2", queryFixtureTime(t, "2026-12-02T23:30:00.101+04:00")) // 19:30:00.101Z (1ms later)
	insertAt(t, db, "MS3", queryFixtureTime(t, "2026-12-02T19:30:00.102Z"))       // 1ms later again

	rows, err := db.ListMessages(ListMessagesOptions{
		After:  "2026-12-02T19:30:00.101Z",
		Before: "2026-12-02T19:30:00.101Z",
	})
	if err != nil {
		t.Fatalf("millisecond window: %v", err)
	}
	if got := strings.Join(msgIDs(rows), " "); got != "MS2" {
		t.Errorf("millisecond window = [%s], want [MS2]", got)
	}

	all, err := db.ListMessages(ListMessagesOptions{})
	if err != nil {
		t.Fatalf("millisecond order: %v", err)
	}
	if got := strings.Join(msgIDs(all), " "); got != "MS3 MS2 MS1" {
		t.Errorf("millisecond order = [%s], want [MS3 MS2 MS1]", got)
	}
}

// TestOldestMessageForChatOrdersByInstantNotText: backfill anchors before the
// earliest instant in the chat, even when rows carry mixed UTC offsets or an
// undated row is present.
func TestOldestMessageForChatOrdersByInstantNotText(t *testing.T) {
	db := newOffsetDB(t)
	//               stored as                     instant (UTC)
	insertAt(t, db, "OLD-1", queryFixtureTime(t, "2026-12-02T22:30:00+04:00")) // 18:30Z — truly oldest
	insertAt(t, db, "OLD-2", queryFixtureTime(t, "2026-12-02T19:00:00Z"))      // 19:00Z
	insertAt(t, db, "OLD-3", queryFixtureTime(t, "2026-12-02T14:30:00-05:00")) // 19:30Z — earliest wall-clock text!
	insertAt(t, db, "OLD-UNDATED", "not-a-time")

	oldest, err := db.OldestMessageForChat(tDirect)
	if err != nil {
		t.Fatalf("OldestMessageForChat: %v", err)
	}
	if oldest.ID != "OLD-1" {
		t.Errorf("OldestMessageForChat = %s (ts=%v), want OLD-1 (18:30Z)", oldest.ID, oldest.Timestamp)
	}
}

// TestListChatsOrdersChatsAndLastMessageByInstant: both chat ordering and the
// per-chat last_message/last_sender subselects compare instants, not text.
func TestListChatsOrdersChatsAndLastMessageByInstant(t *testing.T) {
	db := newOffsetDB(t)
	const chatOther = "12025550199@s.whatsapp.net"

	// tDirect has an earlier UTC instant (21:00Z) with a LATER wall-clock text (Dec 3 01:00+04:00).
	// chatOther has a later UTC instant (23:00Z) with an EARLIER wall-clock text (Dec 2 18:00-05:00).
	if _, err := db.Messages.Exec(`UPDATE chats SET last_message_time = ? WHERE jid = ?`,
		queryFixtureTime(t, "2026-12-03T01:00:00+04:00"), tDirect); err != nil {
		t.Fatalf("update tDirect: %v", err)
	}
	if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?, ?, ?)`,
		chatOther, "Other Chat", queryFixtureTime(t, "2026-12-02T18:00:00-05:00")); err != nil {
		t.Fatalf("insert chatOther: %v", err)
	}

	// Within chatOther, M-NEW (23:00Z) has earlier wall-clock text than M-OLD (21:00Z).
	if _, err := db.Messages.Exec(
		`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 0)`,
		"M-OLD", chatOther, "sender-old", "older msg", queryFixtureTime(t, "2026-12-03T01:00:00+04:00")); err != nil {
		t.Fatalf("insert M-OLD: %v", err)
	}
	if _, err := db.Messages.Exec(
		`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 1)`,
		"M-NEW", chatOther, "sender-new", "newer msg", queryFixtureTime(t, "2026-12-02T18:00:00-05:00")); err != nil {
		t.Fatalf("insert M-NEW: %v", err)
	}

	chats, err := db.ListChats(ListChatsOptions{})
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(chats) != 2 || chats[0].JID != chatOther || chats[1].JID != tDirect {
		t.Fatalf("ListChats order = %+v, want [%s, %s]", chats, chatOther, tDirect)
	}
	if chats[0].LastMessage == nil || *chats[0].LastMessage != "newer msg" ||
		chats[0].LastSender == nil || *chats[0].LastSender != "sender-new" ||
		chats[0].LastIsFromMe == nil || !*chats[0].LastIsFromMe {
		t.Errorf("chatOther last message = (%v, %v, %v), want ('newer msg', 'sender-new', true)",
			chats[0].LastMessage, chats[0].LastSender, chats[0].LastIsFromMe)
	}
}
