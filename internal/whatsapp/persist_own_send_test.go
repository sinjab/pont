package whatsapp

import (
	"go.mau.fi/whatsmeow"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/sinjab/pont/internal/store"
)

func newPersistTestClient(t *testing.T) (*Client, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.CloseQuietly() })
	chatJID := "153227270066409@lid"
	if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, chatJID, "test chat"); err != nil {
		t.Fatalf("seed chat: %v", err)
	}
	return &Client{Store: db, Logger: slog.Default()}, chatJID
}

func TestPersistOwnSendWritesRow(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 11, 16, 13, 5, 4, 0, time.UTC)

	c.persistOwnSend("own-send-1", chatJID, "hello there", "", "", "quoted-9", ts, false)

	var sender, content, replyID string
	var fromMe bool
	var mt *string
	err := c.Store.Messages.QueryRow(
		`SELECT sender, content, is_from_me, media_type, reply_to_id FROM messages WHERE id = ? AND chat_jid = ?`,
		"own-send-1", chatJID).Scan(&sender, &content, &fromMe, &mt, &replyID)
	if err != nil {
		t.Fatalf("row missing after persistOwnSend: %v", err)
	}
	if content != "hello there" || !fromMe || replyID != "quoted-9" {
		t.Fatalf("unexpected row: content=%q fromMe=%v replyID=%q", content, fromMe, replyID)
	}
}

func TestPersistOwnSendIdempotent(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 11, 16, 13, 5, 4, 0, time.UTC)

	c.persistOwnSend("own-send-2", chatJID, "first", "", "", "", ts, false)
	c.persistOwnSend("own-send-2", chatJID, "", "audio", "https://mmg.example/x", "", ts.Add(time.Minute), false)

	var n int
	var content string
	var mt *string
	if err := c.Store.Messages.QueryRow(
		`SELECT COUNT(*), COALESCE(content,''), media_type FROM messages WHERE id = ? AND chat_jid = ?`,
		"own-send-2", chatJID).Scan(&n, &content, &mt); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 1 {
		t.Fatalf("want 1 row after re-persist, got %d", n)
	}
	if content != "first" {
		t.Fatalf("non-empty re-persist content must not blank the original: %q", content)
	}
	if mt == nil || *mt != "audio" {
		t.Fatalf("re-persist should fill media_type: %v", mt)
	}
}

func TestBuildQuotedMessageResolvesOwnSendRow(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 11, 16, 13, 5, 4, 0, time.UTC)

	// Own audio send persisted by the send path, then quoted by id.
	c.persistOwnSend("own-send-3", chatJID, "", "audio", "https://mmg.example/a", "", ts, false)

	ctx, err := c.buildQuotedMessage("own-send-3", chatJID)
	if err != nil {
		t.Fatalf("quote lookup must resolve a self-persisted own send: %v", err)
	}
	if ctx.StanzaID == nil || *ctx.StanzaID != "own-send-3" {
		t.Fatalf("quote stanza id wrong: %v", ctx.StanzaID)
	}
}

func TestPersistOwnSendForwardFlag(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 11, 16, 13, 5, 4, 0, time.UTC)

	c.persistOwnSend("own-fwd-true", chatJID, "forwarded body", "", "", "", ts, true)
	c.persistOwnSend("own-fwd-false", chatJID, "original body", "", "", "", ts, false)

	for _, tc := range []struct {
		id            string
		wantForwarded int
	}{
		{"own-fwd-true", 1},
		{"own-fwd-false", 0},
	} {
		var fromMe bool
		var forwarded int
		err := c.Store.Messages.QueryRow(
			`SELECT is_from_me, is_forwarded FROM messages WHERE id = ? AND chat_jid = ?`,
			tc.id, chatJID,
		).Scan(&fromMe, &forwarded)
		if err != nil {
			t.Fatalf("query %s: %v", tc.id, err)
		}
		if !fromMe || forwarded != tc.wantForwarded {
			t.Fatalf("%s: want is_from_me=true is_forwarded=%d, got is_from_me=%v is_forwarded=%d",
				tc.id, tc.wantForwarded, fromMe, forwarded)
		}
	}
}

func TestPersistOwnSendForwardUpsert(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 11, 16, 13, 5, 4, 0, time.UTC)

	c.persistOwnSend("own-fwd-upsert-1", chatJID, "hello", "", "", "", ts, false)
	c.persistOwnSend("own-fwd-upsert-1", chatJID, "hello", "", "", "", ts.Add(time.Minute), true)

	var n, forwarded int
	if err := c.Store.Messages.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(is_forwarded), -1) FROM messages WHERE id = ? AND chat_jid = ?`,
		"own-fwd-upsert-1", chatJID,
	).Scan(&n, &forwarded); err != nil {
		t.Fatalf("query upsert-1: %v", err)
	}
	if n != 1 || forwarded != 1 {
		t.Fatalf("false->true upsert: want count=1 is_forwarded=1, got count=%d is_forwarded=%d", n, forwarded)
	}

	c.persistOwnSend("own-fwd-upsert-2", chatJID, "hello", "", "", "", ts, true)
	c.persistOwnSend("own-fwd-upsert-2", chatJID, "hello", "", "", "", ts.Add(time.Minute), false)

	if err := c.Store.Messages.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(is_forwarded), -1) FROM messages WHERE id = ? AND chat_jid = ?`,
		"own-fwd-upsert-2", chatJID,
	).Scan(&n, &forwarded); err != nil {
		t.Fatalf("query upsert-2: %v", err)
	}
	if n != 1 || forwarded != 0 {
		t.Fatalf("true->false upsert: want count=1 is_forwarded=0, got count=%d is_forwarded=%d", n, forwarded)
	}
}

// loadForwardSource reads the row a forward will re-send. Extracted from
// ForwardMessage (consult 25072D24 §2.1, Dec 2 2026) so the exact SELECT a
// chained forward runs is testable without a live client — the scan is
// where self-persisted rows crashed.
func TestLoadForwardSourceSelfPersistedRow(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	ts := time.Date(2026, 12, 2, 10, 41, 12, 0, time.UTC)
	c.persistOwnSend("fwd-src-1", chatJID, "pont-gateway live — send #4", "", "", "", ts, false)

	src, err := loadForwardSource(c.Store, "fwd-src-1", chatJID)
	if err != nil {
		t.Fatalf("a row this process persisted must be forwardable as a source; got: %v", err)
	}
	if src.content != "pont-gateway live — send #4" {
		t.Fatalf("content: got %q", src.content)
	}
	if src.mediaType != "" || src.url != "" {
		t.Fatalf("text row must load as text: mediaType=%q url=%q", src.mediaType, src.url)
	}
}

// The pure-media shape: content NULL (not ”) must not crash the scan.
func TestLoadForwardSourceNullContent(t *testing.T) {
	c, chatJID := newPersistTestClient(t)
	if _, err := c.Store.Messages.Exec(`INSERT INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, url, file_length)
		VALUES (?, ?, '', NULL, ?, 1, 'image', 'https://mmg.example/x', NULL)`,
		"fwd-src-2", chatJID, "2026-12-02 10:41:12+04:00"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	src, err := loadForwardSource(c.Store, "fwd-src-2", chatJID)
	if err != nil {
		t.Fatalf("NULL content/file_length must load cleanly: %v", err)
	}
	if src.content != "" || src.mediaType != "image" || src.fileLength != 0 {
		t.Fatalf("got content=%q mediaType=%q fileLength=%d", src.content, src.mediaType, src.fileLength)
	}
}

// newPersistTestClientNoChat builds a store with NO chats row — the shape
// of a first-time recipient, or a phone JID whose thread lives under @lid.
// newPersistTestClient seeds the chat and so hid the FK failure (consult
// EABCBB6E B1 / 25072D24 §2.4).
func newPersistTestClientNoChat(t *testing.T) *Client {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "messages.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Client{Store: db, Logger: slog.Default()}
}

// persistOwnSend must create the chat it writes into: messages.chat_jid has
// a FOREIGN KEY to chats(jid) and the store opens with _foreign_keys=on, so
// without the upsert the INSERT fails and the send's row is silently lost
// (warning only) — the exact gap 2.6.3 was meant to close.
func TestPersistOwnSendCreatesMissingChat(t *testing.T) {
	c := newPersistTestClientNoChat(t)
	ts := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)

	c.persistOwnSend("own-new-1", "newcontact@s.whatsapp.net", "hi", "", "", "", ts, false)

	var n int
	if err := c.Store.Messages.QueryRow(
		`SELECT COUNT(*) FROM messages WHERE id = ?`, "own-new-1").Scan(&n); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 1 {
		t.Fatalf("own send to a chat absent from chats must still persist its row; got %d rows", n)
	}
	var chatN int
	var last string
	if err := c.Store.Messages.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(last_message_time), '') FROM chats WHERE jid = ?`,
		"newcontact@s.whatsapp.net").Scan(&chatN, &last); err != nil {
		t.Fatalf("chats query: %v", err)
	}
	if chatN != 1 {
		t.Fatalf("the chat row must be created by the send; got %d", chatN)
	}
	if last != ts.Format(time.RFC3339) && last == "" {
		t.Fatalf("chats.last_message_time must reflect the send; got %q", last)
	}
}

// SendMedia persisted strings.ToLower(string(mediaType)) where mediaType is
// a whatsmeow MediaType — an encryption KEY STRING ("WhatsApp Image Keys"),
// not the store's canonical "image". 36 live rows carried
// "whatsapp document keys". The canonical vocabulary is extractMediaInfo's
// (helpers.go): image / video / audio / document. (consult EABCBB6E §7.1 +
// 14EDC55C §7.1.)
func TestCanonicalMediaType(t *testing.T) {
	for mt, want := range map[whatsmeow.MediaType]string{
		whatsmeow.MediaImage:    "image",
		whatsmeow.MediaVideo:    "video",
		whatsmeow.MediaAudio:    "audio",
		whatsmeow.MediaDocument: "document",
	} {
		if got := canonicalMediaType(mt); got != want {
			t.Errorf("%q: got %q want %q", mt, got, want)
		}
	}
	if got := canonicalMediaType(whatsmeow.MediaType("image")); got != "image" {
		t.Errorf("already-canonical value must pass through; got %q", got)
	}
	if got := canonicalMediaType(whatsmeow.MediaType("some future type")); got != "some future type" {
		t.Errorf("unknown types must not be silently relabelled; got %q", got)
	}
}
