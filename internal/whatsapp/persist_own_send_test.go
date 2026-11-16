package whatsapp

import (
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

	c.persistOwnSend("own-send-1", chatJID, "hello there", "", "", "quoted-9", ts)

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

	c.persistOwnSend("own-send-2", chatJID, "first", "", "", "", ts)
	c.persistOwnSend("own-send-2", chatJID, "", "audio", "https://mmg.example/x", "", ts.Add(time.Minute))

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
	c.persistOwnSend("own-send-3", chatJID, "", "audio", "https://mmg.example/a", "", ts)

	ctx, err := c.buildQuotedMessage("own-send-3", chatJID)
	if err != nil {
		t.Fatalf("quote lookup must resolve a self-persisted own send: %v", err)
	}
	if ctx.StanzaID == nil || *ctx.StanzaID != "own-send-3" {
		t.Fatalf("quote stanza id wrong: %v", ctx.StanzaID)
	}
}
