package cli

// Red-first tests for `pont messages --all`: cross-chat newest-first listing,
// deterministic equal-timestamp ordering, --groups/--no-groups split and
// mutual exclusion, time/type/limit filters on --all, bare-invocation usage
// error (exit 2), and pure offline local read (no session.db, no last_sync_time).
// All fixtures are strictly synthetic (reserved 555-01xx numbers, fake LIDs).
import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sinjab/pont/internal/store"
)

const (
	allFixtureDirect1 = "15550100001@s.whatsapp.net"
	allFixtureDirect2 = "90055500000001@lid"
	allFixtureGroup1  = "120363000555000001@g.us"
	allFixtureGroup2  = "120363000555000002@g.us"
	allFixtureLID     = "90055500000002@lid"
)

// buildAllMessagesFixtureStore creates an unauthenticated synthetic store with
// NO session.db and NO metadata.last_sync_time row, proving `messages --all`
// stays strictly offline with no connection or auto-sync.
func buildAllMessagesFixtureStore(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.CloseQuietly()

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec: %v", err)
		}
	}
	mustTime := func(s string) time.Time {
		tv, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatalf("fixture time %q: %v", s, err)
		}
		return tv
	}

	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		allFixtureDirect1, "Alice Demo", mustTime("2026-10-05T10:04:00Z"))
	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		allFixtureDirect2, "Bob Demo", mustTime("2026-10-05T10:02:00Z"))
	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		allFixtureGroup1, "Alpha Group", mustTime("2026-10-05T10:05:00Z"))
	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?,?,?)`,
		allFixtureGroup2, "Beta Group", mustTime("2026-10-05T10:03:00Z"))

	exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?,?,?,?)`,
		allFixtureLID, "15550100009", "Cara Demo", mustTime("2026-10-05T09:00:00Z"))

	type row struct {
		id, chat, sender, senderName, content, ts, mediaType, replyToID, replyToText any
		isFromMe                                                                     int
	}
	// Timestamps deliberately interleave across direct phone, direct LID, and two groups.
	rows := []row{
		{"ALL-1", allFixtureDirect1, allFixtureDirect1, nil, "first direct", "2026-10-05T10:01:00Z", nil, nil, nil, 0},
		{"ALL-2", allFixtureDirect2, allFixtureDirect2, nil, "second lid direct", "2026-10-05T10:02:00Z", "image", nil, nil, 0},
		{"ALL-3", allFixtureGroup2, allFixtureDirect1, "Alice Demo", "third beta group", "2026-10-05T10:03:00Z", "document", nil, nil, 0},
		{"ALL-4", allFixtureDirect1, allFixtureDirect1, nil, "fourth direct reply", "2026-10-05T10:04:00Z", nil, "ALL-1", "first direct", 1},
		{"ALL-5", allFixtureGroup1, allFixtureLID, "", "fifth alpha lid group", "2026-10-05T10:05:00Z", nil, nil, nil, 0},
	}
	for _, r := range rows {
		exec(`INSERT INTO messages
			(id, chat_jid, sender, sender_name, content, timestamp, is_from_me, media_type, reply_to_id, reply_to_text)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			r.id, r.chat, r.sender, r.senderName, r.content, mustTime(r.ts.(string)), r.isFromMe, r.mediaType, r.replyToID, r.replyToText)
	}
	return dir
}

// (a) --all with no JID returns messages from multiple chats interleaved newest-first,
// preserves the full per-chat row shape, keeps --type/--limit working (default 50),
// and stays strictly offline without --no-auto-sync.
func TestMessagesAllInterleavedAndRowShape(t *testing.T) {
	dir := buildAllMessagesFixtureStore(t)

	out, err := runMessagesCmd(t, dir, "messages", "--all", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all failed: %v", err)
	}
	rows, err := unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantIDs := []string{"ALL-5", "ALL-4", "ALL-3", "ALL-2", "ALL-1"}
	if got := messageRowIDs(rows); !slices.Equal(got, wantIDs) {
		t.Fatalf("interleaved order = %v, want %v", got, wantIDs)
	}

	// Row shape: chat_jid, chat_name, sender, sender_name (via LID join), content, timestamp, is_from_me
	r5 := rows[0]
	if r5["chat_jid"] != allFixtureGroup1 || r5["chat_name"] != "Alpha Group" {
		t.Errorf("ALL-5 chat fields = (%v, %v), want (%s, Alpha Group)", r5["chat_jid"], r5["chat_name"], allFixtureGroup1)
	}
	if r5["sender"] != allFixtureLID || r5["sender_name"] != "Cara Demo" {
		t.Errorf("ALL-5 sender fields = (%v, %v), want (%s, Cara Demo)", r5["sender"], r5["sender_name"], allFixtureLID)
	}
	if r5["content"] != "fifth alpha lid group" || r5["timestamp"] != "2026-10-05T10:05:00Z" || r5["is_from_me"] != false {
		t.Errorf("ALL-5 body/ts/from_me = (%v, %v, %v)", r5["content"], r5["timestamp"], r5["is_from_me"])
	}

	// Row shape: is_from_me=true + reply_to_id + reply_to_text
	r4 := rows[1]
	if r4["chat_jid"] != allFixtureDirect1 || r4["chat_name"] != "Alice Demo" || r4["is_from_me"] != true {
		t.Errorf("ALL-4 chat/from_me = (%v, %v, %v)", r4["chat_jid"], r4["chat_name"], r4["is_from_me"])
	}
	if r4["reply_to_id"] != "ALL-1" || r4["reply_to_text"] != "first direct" {
		t.Errorf("ALL-4 reply fields = (%v, %v), want (ALL-1, first direct)", r4["reply_to_id"], r4["reply_to_text"])
	}

	// Row shape: media_type present on media rows
	if rows[2]["media_type"] != "document" || rows[3]["media_type"] != "image" {
		t.Errorf("media_type fields = (%v, %v), want (document, image)", rows[2]["media_type"], rows[3]["media_type"])
	}

	// Existing --type filter keeps working on --all
	imgOut, err := runMessagesCmd(t, dir, "messages", "--all", "--type", "image", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all --type image: %v", err)
	}
	imgRows, err := unmarshalMessageRows(imgOut)
	if err != nil {
		t.Fatalf("unmarshal --type image: %v", err)
	}
	if got := messageRowIDs(imgRows); !slices.Equal(got, []string{"ALL-2"}) {
		t.Errorf("--all --type image = %v, want [ALL-2]", got)
	}

	// Existing --limit filter keeps working on --all
	limOut, err := runMessagesCmd(t, dir, "messages", "--all", "--limit", "2", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all --limit 2: %v", err)
	}
	limRows, err := unmarshalMessageRows(limOut)
	if err != nil {
		t.Fatalf("unmarshal --limit 2: %v", err)
	}
	if got := messageRowIDs(limRows); !slices.Equal(got, []string{"ALL-5", "ALL-4"}) {
		t.Errorf("--all --limit 2 = %v, want [ALL-5 ALL-4]", got)
	}

	// Default limit is 50 across chats
	t.Run("default limit 50", func(t *testing.T) {
		bigDir := t.TempDir()
		db, err := store.Open(filepath.Join(bigDir, "store", "messages.db"))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer db.CloseQuietly()
		base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?), (?, ?)`,
			allFixtureDirect1, "Alice Demo", allFixtureGroup1, "Alpha Group"); err != nil {
			t.Fatalf("insert chats: %v", err)
		}
		for i := 0; i < 55; i++ {
			chat := allFixtureDirect1
			if i%2 == 1 {
				chat = allFixtureGroup1
			}
			if _, err := db.Messages.Exec(`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
				fmt.Sprintf("LIM-%03d", i), chat, allFixtureDirect1, "msg", base.Add(time.Duration(i)*time.Minute)); err != nil {
				t.Fatalf("insert msg %d: %v", i, err)
			}
		}

		out, err := runMessagesCmd(t, bigDir, "messages", "--all", "--format", "json")
		if err != nil {
			t.Fatalf("messages --all (55 rows): %v", err)
		}
		got, err := unmarshalMessageRows(out)
		if err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(got) != 50 {
			t.Fatalf("default limit returned %d rows, want 50", len(got))
		}
		if got[0]["id"] != "LIM-054" || got[49]["id"] != "LIM-005" {
			t.Errorf("default limit bounds = [%v .. %v], want [LIM-054 .. LIM-005]", got[0]["id"], got[49]["id"])
		}
	})
}

// (b) newest first with equal timestamps is deterministic regardless of
// insertion order (ORDER BY m.timestamp DESC, m.id).
func TestMessagesAllEqualTimestampDeterministic(t *testing.T) {
	type item struct {
		id   string
		chat string
		ts   time.Time
	}
	tiedAt := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	seed := func(t *testing.T, rows []item) string {
		t.Helper()
		dir := t.TempDir()
		db, err := store.Open(filepath.Join(dir, "store", "messages.db"))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer db.CloseQuietly()
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?), (?, ?)`,
			allFixtureDirect1, "Alice Demo", allFixtureGroup1, "Alpha Group"); err != nil {
			t.Fatalf("insert chats: %v", err)
		}
		for _, r := range rows {
			if _, err := db.Messages.Exec(
				`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
				r.id, r.chat, allFixtureDirect1, "tie "+r.id, r.ts); err != nil {
				t.Fatalf("insert %s: %v", r.id, err)
			}
		}
		return dir
	}

	dirForward := seed(t, []item{
		{"EQ-OLD", allFixtureDirect1, tiedAt.Add(-time.Minute)},
		{"EQ-A", allFixtureGroup1, tiedAt},
		{"EQ-B", allFixtureDirect1, tiedAt},
		{"EQ-M", allFixtureGroup1, tiedAt},
		{"EQ-Z", allFixtureDirect1, tiedAt},
		{"EQ-NEW", allFixtureGroup1, tiedAt.Add(time.Minute)},
	})
	dirReverse := seed(t, []item{
		{"EQ-NEW", allFixtureGroup1, tiedAt.Add(time.Minute)},
		{"EQ-Z", allFixtureDirect1, tiedAt},
		{"EQ-M", allFixtureGroup1, tiedAt},
		{"EQ-B", allFixtureDirect1, tiedAt},
		{"EQ-A", allFixtureGroup1, tiedAt},
		{"EQ-OLD", allFixtureDirect1, tiedAt.Add(-time.Minute)},
	})

	want := []string{"EQ-NEW", "EQ-A", "EQ-B", "EQ-M", "EQ-Z", "EQ-OLD"}
	for name, dir := range map[string]string{"forward-insert": dirForward, "reverse-insert": dirReverse} {
		out, err := runMessagesCmd(t, dir, "messages", "--all", "--format", "json")
		if err != nil {
			t.Fatalf("%s: messages --all failed: %v", name, err)
		}
		rows, err := unmarshalMessageRows(out)
		if err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		if got := messageRowIDs(rows); !slices.Equal(got, want) {
			t.Errorf("%s: order = %v, want %v", name, got, want)
		}
	}
}

// (c) --groups / --no-groups cleanly partition --all, and passing both is a
// usage error (exit 2) with empty stdout.
func TestMessagesAllGroupFilters(t *testing.T) {
	dir := buildAllMessagesFixtureStore(t)

	grpOut, err := runMessagesCmd(t, dir, "messages", "--all", "--groups", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all --groups: %v", err)
	}
	grpRows, err := unmarshalMessageRows(grpOut)
	if err != nil {
		t.Fatalf("unmarshal --groups: %v", err)
	}
	wantGroups := []string{"ALL-5", "ALL-3"}
	if got := messageRowIDs(grpRows); !slices.Equal(got, wantGroups) {
		t.Errorf("--all --groups = %v, want %v", got, wantGroups)
	}

	dmOut, err := runMessagesCmd(t, dir, "messages", "--all", "--no-groups", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all --no-groups: %v", err)
	}
	dmRows, err := unmarshalMessageRows(dmOut)
	if err != nil {
		t.Fatalf("unmarshal --no-groups: %v", err)
	}
	// Both @s.whatsapp.net and @lid direct chats belong to --no-groups.
	wantDirect := []string{"ALL-4", "ALL-2", "ALL-1"}
	if got := messageRowIDs(dmRows); !slices.Equal(got, wantDirect) {
		t.Errorf("--all --no-groups = %v, want %v", got, wantDirect)
	}

	// Mutual exclusion is a usage error (exit 2), never empty output or a query.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"with --all", []string{"messages", "--all", "--groups", "--no-groups"}},
		{"with jid", []string{"messages", allFixtureGroup1, "--groups", "--no-groups"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMessagesCmd(t, dir, tc.args...)
			if got := ExitCode(err); got != 2 {
				t.Errorf("exit = %d, want 2 (err=%v)", got, err)
			}
			if out != "" {
				t.Errorf("mutually exclusive flags emitted stdout: %q", out)
			}
			if err == nil || !strings.Contains(err.Error(), "--groups") || !strings.Contains(err.Error(), "--no-groups") {
				t.Errorf("error must name both --groups and --no-groups: %v", err)
			}
		})
	}
}

// (d) Each time filter (--after, --before, both, --timeframe) applies on --all,
// and invalid time bounds still fail loud (exit 2, empty stdout).
func TestMessagesAllTimeFilters(t *testing.T) {
	dir := buildAllMessagesFixtureStore(t)

	// --after alone across chats
	out, err := runMessagesCmd(t, dir, "messages", "--all", "--format", "json", "--after", "2026-10-05T10:03:00Z")
	if err != nil {
		t.Fatalf("--all --after: %v", err)
	}
	rows, err := unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal --after: %v", err)
	}
	if got := messageRowIDs(rows); !slices.Equal(got, []string{"ALL-5", "ALL-4", "ALL-3"}) {
		t.Errorf("--all --after 10:03Z = %v, want [ALL-5 ALL-4 ALL-3]", got)
	}

	// --before alone across chats
	out, err = runMessagesCmd(t, dir, "messages", "--all", "--format", "json", "--before", "2026-10-05T10:02:30Z")
	if err != nil {
		t.Fatalf("--all --before: %v", err)
	}
	rows, err = unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal --before: %v", err)
	}
	if got := messageRowIDs(rows); !slices.Equal(got, []string{"ALL-2", "ALL-1"}) {
		t.Errorf("--all --before 10:02:30Z = %v, want [ALL-2 ALL-1]", got)
	}

	// --after + --before window across chats
	out, err = runMessagesCmd(t, dir, "messages", "--all", "--format", "json",
		"--after", "2026-10-05T10:02:00Z", "--before", "2026-10-05T10:04:00Z")
	if err != nil {
		t.Fatalf("--all --after --before: %v", err)
	}
	rows, err = unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal window: %v", err)
	}
	if got := messageRowIDs(rows); !slices.Equal(got, []string{"ALL-4", "ALL-3", "ALL-2"}) {
		t.Errorf("--all window = %v, want [ALL-4 ALL-3 ALL-2]", got)
	}

	// Invalid --after / --before on --all still fails loud (exit 2)
	for _, flag := range []string{"--after", "--before"} {
		out, err := runMessagesCmd(t, dir, "messages", "--all", "--format", "json", flag, "2026-10-05 10:00:00")
		if ExitCode(err) != 2 {
			t.Errorf("--all invalid %s exit = %d, want 2 (err=%v)", flag, ExitCode(err), err)
		}
		if out != "" {
			t.Errorf("--all invalid %s emitted stdout: %q", flag, out)
		}
		var invalid *store.InvalidTimeFilterError
		if !errors.As(err, &invalid) {
			t.Errorf("--all invalid %s: want *store.InvalidTimeFilterError, got %T: %v", flag, err, err)
		}
	}

	// --timeframe on --all using relative local timestamps (matching sync.go's time.Unix writes;
	// last_hour and last_3_days have no midnight-rollover flake).
	t.Run("timeframe presets", func(t *testing.T) {
		tfDir := t.TempDir()
		db, err := store.Open(filepath.Join(tfDir, "store", "messages.db"))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer db.CloseQuietly()
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?), (?, ?)`,
			allFixtureDirect1, "Alice Demo", allFixtureGroup1, "Alpha Group"); err != nil {
			t.Fatalf("insert chats: %v", err)
		}
		now := time.Now().Truncate(time.Second)
		for _, r := range []struct {
			id   string
			chat string
			ts   time.Time
		}{
			{"TF-10M", allFixtureGroup1, now.Add(-10 * time.Minute)},
			{"TF-20M", allFixtureDirect1, now.Add(-20 * time.Minute)},
			{"TF-2H", allFixtureGroup1, now.Add(-2 * time.Hour)},
			{"TF-5D", allFixtureDirect1, now.AddDate(0, 0, -5)},
		} {
			if _, err := db.Messages.Exec(
				`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
				r.id, r.chat, allFixtureDirect1, "tf "+r.id, r.ts); err != nil {
				t.Fatalf("insert %s: %v", r.id, err)
			}
		}

		out, err := runMessagesCmd(t, tfDir, "messages", "--all", "--timeframe", "last_hour", "--format", "json")
		if err != nil {
			t.Fatalf("--all --timeframe last_hour: %v", err)
		}
		rows, err := unmarshalMessageRows(out)
		if err != nil {
			t.Fatalf("unmarshal last_hour: %v", err)
		}
		if got := messageRowIDs(rows); !slices.Equal(got, []string{"TF-10M", "TF-20M"}) {
			t.Errorf("--all --timeframe last_hour = %v, want [TF-10M TF-20M]", got)
		}

		out, err = runMessagesCmd(t, tfDir, "messages", "--all", "--timeframe", "last_3_days", "--format", "json")
		if err != nil {
			t.Fatalf("--all --timeframe last_3_days: %v", err)
		}
		rows, err = unmarshalMessageRows(out)
		if err != nil {
			t.Fatalf("unmarshal last_3_days: %v", err)
		}
		if got := messageRowIDs(rows); !slices.Equal(got, []string{"TF-10M", "TF-20M", "TF-2H"}) {
			t.Errorf("--all --timeframe last_3_days = %v, want [TF-10M TF-20M TF-2H]", got)
		}

		out, err = runMessagesCmd(t, tfDir, "messages", "--all", "--timeframe", "not_a_preset", "--format", "json")
		if ExitCode(err) != 2 || out != "" {
			t.Errorf("invalid timeframe: exit=%d stdout=%q err=%v; want exit 2 and empty stdout", ExitCode(err), out, err)
		}
	})
}

// (e) Bare `pont messages` (no JID, no --all) and invalid combinations exit 2
// with a helpful error naming both forms — never an empty list.
func TestMessagesBareAndInvalidArgs(t *testing.T) {
	dir := buildAllMessagesFixtureStore(t)

	for _, tc := range []struct {
		name     string
		args     []string
		wantSub1 string
		wantSub2 string
	}{
		{"bare messages", []string{"messages"}, "<jid>", "--all"},
		{"empty jid", []string{"messages", ""}, "<jid>", "--all"},
		{"flags without jid or --all", []string{"messages", "--groups"}, "<jid>", "--all"},
		{"both --all and jid", []string{"messages", "--all", allFixtureDirect1}, "--all", "<jid>"},
		{"two jids", []string{"messages", allFixtureDirect1, allFixtureGroup1}, "<jid>", "--all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMessagesCmd(t, dir, tc.args...)
			if got := ExitCode(err); got != 2 {
				t.Errorf("exit = %d, want 2 (err=%v)", got, err)
			}
			if out != "" {
				t.Errorf("usage error emitted stdout (must never print an empty list): %q", out)
			}
			if err == nil {
				t.Fatalf("expected usage error, got nil")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSub1) || !strings.Contains(msg, tc.wantSub2) {
				t.Errorf("error = %q, want it to name both %q and %q", msg, tc.wantSub1, tc.wantSub2)
			}
		})
	}
}
