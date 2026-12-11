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
