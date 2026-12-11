package store

// Table-driven unit tests for the query layer (rewrite-consult §7, the
// last unshipped recommendation, Oct 12 2026): the contract goldens
// freeze the CLI surface; these freeze the SQL beneath it — filters,
// windows, ordering, joins, subselects, FTS search. Fixture rows go in
// via raw SQL (FTS triggers keep the index synced on insert).
import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	tDirect = "216300000001@s.whatsapp.net"
	tGroup  = "120300000002@g.us"
	tLID    = "987600000003@lid"
	tEmpty  = "971500000004@s.whatsapp.net"
)

func fixtureDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.CloseQuietly() })

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec: %v", err)
		}
	}

	// Timestamps bind as UTC time.Time — mirrors production writes and
	// the driver-format window bounds (string inserts would lexically
	// mismatch the parsed bounds; that gap hid a false-negative window
	// golden in the CLI contract fixture).
	mustTime := func(s string) time.Time {
		tv, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatalf("fixture time %q: %v", s, err)
		}
		return tv
	}

	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		tDirect, "Yusra Fixture", mustTime("2026-10-01T09:00:00Z"))
	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		tGroup, "Family Fixture", mustTime("2026-10-01T10:00:00Z"))
	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		tEmpty, "Empty Fixture", nil)
	exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?,?,?,?)`,
		tLID, "971500000009", "Kareem Fixture", mustTime("2026-10-01T08:00:00Z"))

	type row struct {
		id, chat, sender, senderName, content, ts, media any
	}
	rows := []row{
		{"M1", tDirect, tDirect, nil, "oldest direct text", "2026-09-30T08:00:00Z", nil},
		{"M2", tDirect, tDirect, nil, "newest direct text", "2026-10-01T09:00:00Z", nil},
		{"M3", tGroup, tLID, nil, "marhaba from lid sender", "2026-10-01T10:00:00Z", nil},
		{"M4", tGroup, tDirect, "Named Sender", "picture time", "2026-10-01T09:30:00Z", "image"},
		{"M5", tGroup, tDirect, "Named Sender", nil, "2026-10-01T09:45:00Z", "video"},
	}
	for _, r := range rows {
		var isFromMe int
		if r.id == "M2" {
			isFromMe = 1
		}
		exec(`INSERT INTO messages (id, chat_jid, sender, sender_name, content, timestamp, is_from_me, media_type)
			VALUES (?,?,?,?,?,?,?,?)`,
			r.id, r.chat, r.sender, r.senderName, r.content, mustTime(r.ts.(string)), isFromMe, r.media)
	}
	return db
}

func TestListChatsOrderingAndSubselects(t *testing.T) {
	db := fixtureDB(t)
	chats, err := db.ListChats(ListChatsOptions{})
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(chats) != 3 {
		t.Fatalf("want 3 chats, got %d", len(chats))
	}
	// group has the newest message; the EMPTY chat (nil last_message_time) sorts last
	if chats[0].JID != tGroup || chats[2].JID != tEmpty {
		t.Errorf("ordering: [%s, %s, %s], want group first, empty last", chats[0].JID, chats[1].JID, chats[2].JID)
	}
	top := chats[0]
	if top.LastMessage == nil || *top.LastMessage != "marhaba from lid sender" {
		t.Errorf("last_message subselect: %v", top.LastMessage)
	}
	if top.LastIsFromMe == nil || *top.LastIsFromMe {
		t.Errorf("last_is_from_me subselect: %v", top.LastIsFromMe)
	}
	if !top.IsGroup {
		t.Errorf("group flag not set for @g.us")
	}
}

func TestListChatsFilters(t *testing.T) {
	db := fixtureDB(t)

	byName, err := db.ListChats(ListChatsOptions{Query: "yusra"})
	if err != nil || len(byName) != 1 || byName[0].JID != tDirect {
		t.Errorf("query filter (case-insensitive name): %d chats, err=%v", len(byName), err)
	}

	groups, err := db.ListChats(ListChatsOptions{OnlyGroups: true})
	if err != nil || len(groups) != 1 || groups[0].JID != tGroup {
		t.Errorf("only-groups filter: %d chats, err=%v", len(groups), err)
	}

	limited, err := db.ListChats(ListChatsOptions{Limit: 1})
	if err != nil || len(limited) != 1 {
		t.Errorf("limit: %d chats, err=%v", len(limited), err)
	}
}

func TestOldestMessageForChat(t *testing.T) {
	db := fixtureDB(t)

	m, err := db.OldestMessageForChat(tDirect)
	if err != nil {
		t.Fatalf("OldestMessageForChat: %v", err)
	}
	if m.ID != "M1" {
		t.Errorf("oldest = %s, want M1", m.ID)
	}
	if m.ChatName == nil || *m.ChatName != "Yusra Fixture" {
		t.Errorf("chat_name join: %v", m.ChatName)
	}

	// group oldest is M4 (09:30Z, before M3's 10:00Z)
	g, err := db.OldestMessageForChat(tGroup)
	if err != nil {
		t.Fatalf("OldestMessageForChat(group): %v", err)
	}
	if g.ID != "M4" {
		t.Fatalf("group oldest = %s, want M4", g.ID)
	}
	if g.SenderName == nil || *g.SenderName != "Named Sender" {
		t.Errorf("stored sender_name: %v", g.SenderName)
	}

	// LID sender with no stored sender_name resolves through lid_mappings
	grp, err := db.ListMessages(ListMessagesOptions{ChatJID: tGroup})
	if err != nil {
		t.Fatalf("ListMessages(group): %v", err)
	}
	for _, m := range grp {
		if m.ID == "M3" {
			if m.SenderName == nil || *m.SenderName != "Kareem Fixture" {
				t.Errorf("LID join sender_name on M3: %v", m.SenderName)
			}
		}
	}

	if _, err := db.OldestMessageForChat(tEmpty); err != sql.ErrNoRows {
		t.Errorf("empty chat: want ErrNoRows, got %v", err)
	}
}

func TestListMessagesFiltersAndWindow(t *testing.T) {
	db := fixtureDB(t)

	// chat filter + DESC ordering
	inChat, err := db.ListMessages(ListMessagesOptions{ChatJID: tGroup})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(inChat) != 3 || inChat[0].ID != "M3" || inChat[2].ID != "M4" {
		t.Errorf("chat filter/order: ids %v", msgIDs(inChat))
	}

	// after/before window (RFC3339)
	window, err := db.ListMessages(ListMessagesOptions{
		After:  "2026-10-01T09:00:00Z",
		Before: "2026-10-01T09:40:00Z",
	})
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	if len(window) != 2 { // M2 (09:00Z) + M4 (09:30Z)
		t.Errorf("window: ids %v, want [M4 M2]", msgIDs(window))
	}

	// type filters: text excludes media; image matches M4 only
	texts, _ := db.ListMessages(ListMessagesOptions{Type: "text", ChatJID: tGroup})
	if len(texts) != 1 || texts[0].ID != "M3" {
		t.Errorf("type=text: ids %v", msgIDs(texts))
	}
	images, _ := db.ListMessages(ListMessagesOptions{Type: "image", ChatJID: tGroup})
	if len(images) != 1 || images[0].ID != "M4" {
		t.Errorf("type=image: ids %v", msgIDs(images))
	}

	// is_from_me mapping
	for _, m := range inChat {
		if m.ID == "M3" && m.IsFromMe {
			t.Errorf("M3 flagged from_me")
		}
	}
	direct, _ := db.ListMessages(ListMessagesOptions{ChatJID: tDirect})
	if !direct[0].IsFromMe || direct[0].ID != "M2" {
		t.Errorf("M2 should be from_me")
	}
}

// TestListMessagesEqualTimestampDeterministic verifies that equal-timestamp
// messages across chats come back in deterministic m.id order independent of
// insertion order (ORDER BY m.timestamp DESC, m.id).
func TestListMessagesEqualTimestampDeterministic(t *testing.T) {
	tiedAt := queryFixtureTime(t, "2026-10-05T12:00:00Z")
	type row struct {
		id, chat string
	}
	makeDB := func(rows []row) *DB {
		t.Helper()
		db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { db.CloseQuietly() })
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?), (?, ?)`,
			"15550100001@s.whatsapp.net", "Alice Demo", "120363000555000001@g.us", "Alpha Group"); err != nil {
			t.Fatalf("insert chats: %v", err)
		}
		for _, r := range rows {
			if _, err := db.Messages.Exec(
				`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
				r.id, r.chat, "15550100001@s.whatsapp.net", "tie", tiedAt); err != nil {
				t.Fatalf("insert %s: %v", r.id, err)
			}
		}
		return db
	}

	dbFwd := makeDB([]row{
		{"ID-A", "120363000555000001@g.us"},
		{"ID-B", "15550100001@s.whatsapp.net"},
		{"ID-Z", "120363000555000001@g.us"},
	})
	dbRev := makeDB([]row{
		{"ID-Z", "120363000555000001@g.us"},
		{"ID-B", "15550100001@s.whatsapp.net"},
		{"ID-A", "120363000555000001@g.us"},
	})

	for name, db := range map[string]*DB{"forward": dbFwd, "reverse": dbRev} {
		msgs, err := db.ListMessages(ListMessagesOptions{})
		if err != nil {
			t.Fatalf("%s: ListMessages: %v", name, err)
		}
		if got := strings.Join(msgIDs(msgs), " "); got != "ID-A ID-B ID-Z" {
			t.Errorf("%s: order = [%s], want [ID-A ID-B ID-Z]", name, got)
		}
	}
}

// TestListMessagesGroupFilters pins OnlyGroups / NoGroups partitioning across
// direct phone JIDs, direct LID chats, and @g.us groups, plus mutual exclusion.
func TestListMessagesGroupFilters(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.CloseQuietly() })

	const (
		directPhone = "15550100001@s.whatsapp.net"
		directLID   = "90055500000001@lid"
		groupChat   = "120363000555000001@g.us"
	)
	for _, c := range []struct{ jid, name string }{
		{directPhone, "Alice Demo"},
		{directLID, "Bob Demo"},
		{groupChat, "Alpha Group"},
	} {
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, c.jid, c.name); err != nil {
			t.Fatalf("insert chat %s: %v", c.jid, err)
		}
	}
	for _, m := range []struct{ id, chat, ts string }{
		{"G1", directPhone, "2026-10-05T10:01:00Z"},
		{"G2", groupChat, "2026-10-05T10:02:00Z"},
		{"G3", directLID, "2026-10-05T10:03:00Z"},
		{"G4", groupChat, "2026-10-05T10:04:00Z"},
	} {
		if _, err := db.Messages.Exec(
			`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
			m.id, m.chat, m.chat, "msg "+m.id, queryFixtureTime(t, m.ts)); err != nil {
			t.Fatalf("insert %s: %v", m.id, err)
		}
	}

	groups, err := db.ListMessages(ListMessagesOptions{OnlyGroups: true})
	if err != nil {
		t.Fatalf("OnlyGroups: %v", err)
	}
	if got := strings.Join(msgIDs(groups), " "); got != "G4 G2" {
		t.Errorf("OnlyGroups = [%s], want [G4 G2]", got)
	}

	noGroups, err := db.ListMessages(ListMessagesOptions{NoGroups: true})
	if err != nil {
		t.Fatalf("NoGroups: %v", err)
	}
	if got := strings.Join(msgIDs(noGroups), " "); got != "G3 G1" {
		t.Errorf("NoGroups = [%s], want [G3 G1]", got)
	}

	if msgs, err := db.ListMessages(ListMessagesOptions{OnlyGroups: true, NoGroups: true}); err == nil {
		t.Errorf("OnlyGroups + NoGroups must error, got nil (rows=%v)", msgIDs(msgs))
	}
}

// TestListMessagesTimeFilterPerFlag covers each window bound alone; the
// both-bounds window is already frozen by TestListMessagesFiltersAndWindow.
func TestListMessagesTimeFilterPerFlag(t *testing.T) {
	db := fixtureDB(t)

	after, err := db.ListMessages(ListMessagesOptions{After: "2026-10-01T09:30:00Z"})
	if err != nil {
		t.Fatalf("after-only window: %v", err)
	}
	if got := msgIDs(after); strings.Join(got, " ") != "M3 M5 M4" {
		t.Errorf("after 09:30Z: ids %v, want [M3 M5 M4]", got)
	}

	before, err := db.ListMessages(ListMessagesOptions{Before: "2026-10-01T09:30:00Z"})
	if err != nil {
		t.Fatalf("before-only window: %v", err)
	}
	if got := msgIDs(before); strings.Join(got, " ") != "M4 M2 M1" {
		t.Errorf("before 09:30Z: ids %v, want [M4 M2 M1]", got)
	}
}

// TestListMessagesInvalidTimeFilterFailsLoud freezes the fail-loud contract
// for the message time filters (dispatch INB-c98e0a75): an After/Before that
// does not parse as RFC3339 must return a typed error naming the expected
// form and the rejected value — never the silently-unfiltered query the old
// `if err == nil` shape ran (the fixture's 5 rows would all come back while
// the caller believes the window was applied).
func TestListMessagesInvalidTimeFilterFailsLoud(t *testing.T) {
	db := fixtureDB(t)

	cases := []struct{ name, flag, value string }{
		{"space-separated after", "after", "2026-12-03 01:01:57"},
		{"space-separated before", "before", "2026-12-03 01:01:57"},
		{"date-only after", "after", "2026-12-03"},
		{"not a timestamp", "before", "yesterday-ish"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := ListMessagesOptions{}
			if tc.flag == "after" {
				opts.After = tc.value
			} else {
				opts.Before = tc.value
			}

			messages, err := db.ListMessages(opts)
			var invalid *InvalidTimeFilterError
			if !errors.As(err, &invalid) {
				t.Fatalf("want *InvalidTimeFilterError, got err=%v rows=%d", err, len(messages))
			}
			if invalid.Flag != tc.flag {
				t.Errorf("flag = %q, want %q", invalid.Flag, tc.flag)
			}
			if invalid.Value != tc.value {
				t.Errorf("value = %q, want %q", invalid.Value, tc.value)
			}
			if len(messages) != 0 {
				t.Errorf("unfiltered query ran: %d rows came back", len(messages))
			}
			if msg := err.Error(); !strings.Contains(msg, tc.value) || !strings.Contains(msg, "RFC3339") {
				t.Errorf("error must name the rejected value and the RFC3339 form: %s", msg)
			}
		})
	}
}

func TestSearchMessagesFTSAndFilters(t *testing.T) {
	db := fixtureDB(t)

	hits, err := db.SearchMessages(SearchMessagesOptions{Query: "marhaba"})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "M3" {
		t.Fatalf("fts match: ids %v", msgIDs(hits))
	}

	// from filter: same word exists only in M3, but filter by direct chat -> none
	none, err := db.SearchMessages(SearchMessagesOptions{Query: "marhaba", ChatJID: tDirect})
	if err != nil || len(none) != 0 {
		t.Errorf("chat-scoped search: %d hits, err=%v", len(none), err)
	}

	// from_jid filter
	fromLID, err := db.SearchMessages(SearchMessagesOptions{Query: "marhaba", FromJID: tLID})
	if err != nil || len(fromLID) != 1 {
		t.Errorf("from filter: %d hits, err=%v", len(fromLID), err)
	}

	// media-only search over a shared word
	_, _ = db.Messages.Exec(`UPDATE messages SET content='shared word' WHERE id='M3'`)
	mediaHits, err := db.SearchMessages(SearchMessagesOptions{Query: "shared", Type: "text"})
	if err != nil || len(mediaHits) != 1 || mediaHits[0].ID != "M3" {
		t.Errorf("type filter on search: %d hits, err=%v", len(mediaHits), err)
	}
}

// TestSenderNameEmptyStoredFallsBackToLIDName freezes A4 at all three read
// sites: pont used to write ” for an unknown sender, and
// COALESCE(m.sender_name, l.name) then preferred that ” over the name held
// in lid_mappings — the stored label never showed. ” must read as unknown.
func TestSenderNameEmptyStoredFallsBackToLIDName(t *testing.T) {
	db := fixtureDB(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec: %v", err)
		}
	}
	// The group's new oldest row, from the LID sender, stored with ''.
	exec(`INSERT INTO messages (id, chat_jid, sender, sender_name, content, timestamp, is_from_me)
		VALUES ('M0', ?, ?, '', 'earliest from lid sender', ?, 0)`, tGroup, tLID, queryFixtureTime(t, "2026-09-29T08:00:00Z"))
	exec(`UPDATE messages SET sender_name = '' WHERE id = 'M3'`)

	const want = "Kareem Fixture"
	for _, site := range []struct {
		name string
		got  func() (Message, error)
	}{
		{"OldestMessageForChat", func() (Message, error) { return db.OldestMessageForChat(tGroup) }},
		{"SearchMessages", func() (Message, error) {
			hits, err := db.SearchMessages(SearchMessagesOptions{Query: "earliest"})
			if err != nil || len(hits) != 1 {
				return Message{}, fmt.Errorf("search: %d hits, %v", len(hits), err)
			}
			return hits[0], nil
		}},
	} {
		msg, err := site.got()
		if err != nil {
			t.Fatalf("%s: %v", site.name, err)
		}
		if msg.SenderName == nil || *msg.SenderName != want {
			t.Errorf("%s: sender_name = %v for a row stored with '', want the lid_mappings name %q", site.name, msg.SenderName, want)
		}
	}
	msgs, err := db.ListMessages(ListMessagesOptions{ChatJID: tGroup})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range msgs {
		if (m.ID == "M0" || m.ID == "M3") && (m.SenderName == nil || *m.SenderName != want) {
			t.Errorf("ListMessages: %s sender_name = %v for a row stored with '', want %q", m.ID, m.SenderName, want)
		}
	}
}

func queryFixtureTime(t *testing.T, s string) time.Time {
	t.Helper()
	tv, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("fixture time %q: %v", s, err)
	}
	return tv
}

func TestGetChatName(t *testing.T) {
	db := fixtureDB(t)
	if got := db.GetChatName(tDirect); got != "Yusra Fixture" {
		t.Errorf("GetChatName = %q", got)
	}
	if got := db.GetChatName("unknown@s.whatsapp.net"); got != "" {
		t.Errorf("unknown chat name = %q, want empty", got)
	}
}

func msgIDs(ms []Message) []string {
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	return ids
}
