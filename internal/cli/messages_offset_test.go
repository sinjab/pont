package cli

// `messages --all` through the real command path with rows stored under
// different UTC offsets — what a machine that changed zone (or a +04:00
// machine read with UTC bounds) produces — against UTC window bounds.

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sinjab/pont/internal/store"
)

func TestMessagesAllWindowAndOrderAreOffsetAware(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.CloseQuietly()
	for _, chat := range []string{allFixtureDirect1, allFixtureDirect2, allFixtureGroup1} {
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, 'fixture')`, chat); err != nil {
			t.Fatalf("insert chat %s: %v", chat, err)
		}
	}

	// Bound as a time.Time in a fixed zone: the driver writes each row
	// with that offset, exactly as sync.go's time.Unix(...) does.
	dubai := time.FixedZone("Dubai", 4*3600)
	at := func(h, min int, loc *time.Location) time.Time {
		return time.Date(2026, 12, 2, h, min, 0, 0, loc)
	}
	for _, r := range []struct {
		id, chat string
		ts       time.Time
	}{
		//                 stored as            instant (UTC)
		{"MZ-1", allFixtureDirect1, at(22, 30, dubai)},    // 18:30Z
		{"MZ-2", allFixtureGroup1, at(23, 30, dubai)},     // 19:30Z
		{"MZ-3", allFixtureDirect2, at(20, 30, time.UTC)}, // 20:30Z
		{"MZ-4", allFixtureDirect1, at(19, 30, dubai)},    // 15:30Z — the oldest
	} {
		if _, err := db.Messages.Exec(
			`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
			r.id, r.chat, allFixtureDirect1, "zone "+r.id, r.ts); err != nil {
			t.Fatalf("insert %s: %v", r.id, err)
		}
	}

	out, err := runMessagesCmd(t, dir, "messages", "--all", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all: %v", err)
	}
	rows, err := unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := messageRowIDs(rows); !slices.Equal(got, []string{"MZ-3", "MZ-2", "MZ-1", "MZ-4"}) {
		t.Errorf("--all order = %v, want [MZ-3 MZ-2 MZ-1 MZ-4] (newest first by instant)", got)
	}

	out, err = runMessagesCmd(t, dir, "messages", "--all", "--format", "json",
		"--after", "2026-12-02T19:00:00Z", "--before", "2026-12-03T00:00:00Z")
	if err != nil {
		t.Fatalf("messages --all window: %v", err)
	}
	rows, err = unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal window: %v", err)
	}
	if got := messageRowIDs(rows); !slices.Equal(got, []string{"MZ-3", "MZ-2"}) {
		t.Errorf("--all UTC window = %v, want [MZ-3 MZ-2]: MZ-1 is 18:30Z and MZ-4 is 15:30Z, both before --after", got)
	}
}
