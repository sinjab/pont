package whatsapp

// Identity resolution through the REAL ingest call sites (handleMessage,
// handleHistorySync, DescribeMessage), against a REAL whatsmeow sqlite session
// store under t.TempDir() — paired locally, never connected, never online.
// Every identity is synthetic: reserved NANP 555-0100 numbers and fake LIDs.
//
// Why a real session store instead of a fake: the fix is about persisting
// LID<->phone pairs and push names into the stores whatsmeow already owns
// (whatsmeow_lid_map, whatsmeow_contacts) and reading the address-book name
// off EITHER address of a pair. A fake would only restate the implementation.

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	waAdv "go.mau.fi/whatsmeow/proto/waAdv"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waHistorySync "go.mau.fi/whatsmeow/proto/waHistorySync"
	waWeb "go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/sinjab/pont/internal/store"
)

const (
	idOwnUser     = "12025550101" // +1 202 555 0101 — reserved for fiction
	idPeerUser    = "12025550102"
	idOtherUser   = "12025550103"
	idPeerLIDUser = "987600000101"
	idOtherLID    = "987600000102"
	idGroupJID    = "120363000000000001@g.us"

	idTS = "2026-12-12T08:00:00Z"
)

var (
	idOwnJID      = types.NewJID(idOwnUser, types.DefaultUserServer)
	idPeerJID     = types.NewJID(idPeerUser, types.DefaultUserServer)
	idOtherJID    = types.NewJID(idOtherUser, types.DefaultUserServer)
	idPeerLIDJID  = types.NewJID(idPeerLIDUser, types.HiddenUserServer)
	idOtherLIDJID = types.NewJID(idOtherLID, types.HiddenUserServer)
	idGroup       = types.NewJID(strings.TrimSuffix(idGroupJID, "@g.us"), types.GroupServer)
)

func idTime(offset time.Duration) time.Time {
	tv, err := time.Parse(time.RFC3339, idTS)
	if err != nil {
		panic(err)
	}
	return tv.Add(offset)
}

// newSessionClient builds a Client over temp dirs with a real session.db and
// pairs the device locally (whatsmeow keyed its contact/LID stores by the
// device JID; they stay nil until the device is saved). No Connect call.
func newSessionClient(t *testing.T) *Client {
	t.Helper()
	base := t.TempDir()
	db, err := store.Open(filepath.Join(base, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open messages db: %v", err)
	}
	t.Cleanup(db.CloseQuietly)
	c, err := New(db, filepath.Join(base, "store"), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	c.WA.Store.ID = &types.JID{User: idOwnUser, Server: types.DefaultUserServer}
	// PutDevice reads the ADV fields directly, and the device table requires
	// them non-NULL with fixed lengths — zero bytes satisfy the shape.
	c.WA.Store.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{0x01},
		AccountSignatureKey: make([]byte, 32),
		AccountSignature:    make([]byte, 64),
		DeviceSignature:     make([]byte, 64),
	}
	if err := c.WA.Store.Save(context.Background()); err != nil {
		t.Fatalf("save device: %v", err)
	}
	return c
}

func ctx() context.Context { return context.Background() }

// ---- session-store seeding (whatsmeow's own APIs) ----

// sessionContactName seeds an address-book entry. whatsmeow's parameter
// order is (firstName, fullName).
func sessionContactName(t *testing.T, c *Client, jid types.JID, full, first string) {
	t.Helper()
	if err := c.WA.Store.Contacts.PutContactName(ctx(), jid, first, full); err != nil {
		t.Fatalf("PutContactName(%s): %v", jid, err)
	}
}

func sessionPushName(t *testing.T, c *Client, jid types.JID, name string) {
	t.Helper()
	if _, _, err := c.WA.Store.Contacts.PutPushName(ctx(), jid, name); err != nil {
		t.Fatalf("PutPushName(%s): %v", jid, err)
	}
}

func sessionBusinessName(t *testing.T, c *Client, jid types.JID, name string) {
	t.Helper()
	if _, _, err := c.WA.Store.Contacts.PutBusinessName(ctx(), jid, name); err != nil {
		t.Fatalf("PutBusinessName(%s): %v", jid, err)
	}
}

func sessionLIDMapping(t *testing.T, c *Client, lid, pn types.JID) {
	t.Helper()
	if err := c.WA.Store.LIDs.PutLIDMapping(ctx(), lid, pn); err != nil {
		t.Fatalf("PutLIDMapping(%s, %s): %v", lid, pn, err)
	}
}

// ---- store readers ----

func hasChat(t *testing.T, c *Client, jid string) bool {
	t.Helper()
	var n int
	if err := c.Store.Messages.QueryRow(`SELECT COUNT(*) FROM chats WHERE jid = ?`, jid).Scan(&n); err != nil {
		t.Fatalf("count chats %s: %v", jid, err)
	}
	return n > 0
}

func countChats(t *testing.T, c *Client) int {
	t.Helper()
	var n int
	if err := c.Store.Messages.QueryRow(`SELECT COUNT(*) FROM chats`).Scan(&n); err != nil {
		t.Fatalf("count chats: %v", err)
	}
	return n
}

// lidPairPhone reads pont's lid_mappings.phone for a LID (stored bare).
func lidPairPhone(t *testing.T, c *Client, lidUser string) (string, bool) {
	t.Helper()
	var phone sql.NullString
	err := c.Store.Messages.QueryRow(`SELECT phone FROM lid_mappings WHERE lid = ?`, lidUser).Scan(&phone)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("lid_mappings lookup %s: %v", lidUser, err)
	}
	return phone.String, true
}

// lidPairSource reads where pont learned the pair from (migration v9).
func lidPairSource(t *testing.T, c *Client, lidUser string) string {
	t.Helper()
	var source sql.NullString
	err := c.Store.Messages.QueryRow(`SELECT source FROM lid_mappings WHERE lid = ?`, lidUser).Scan(&source)
	if err != nil {
		t.Fatalf("lid_mappings source for %s: %v", lidUser, err)
	}
	return source.String
}

func whatsAppAlt(t *testing.T, c *Client, jid types.JID) string {
	t.Helper()
	alt, err := c.WA.Store.GetAltJID(ctx(), jid)
	if err != nil {
		t.Fatalf("GetAltJID(%s): %v", jid, err)
	}
	return alt.String()
}

func storedPushName(t *testing.T, c *Client, jid types.JID) string {
	t.Helper()
	info, err := c.WA.Store.Contacts.GetContact(ctx(), jid)
	if err != nil {
		t.Fatalf("GetContact(%s): %v", jid, err)
	}
	return info.PushName
}

// ---- event builders ----

func liveMessage(id string, chat, sender types.JID, text string, mutate func(*events.Message)) *events.Message {
	msg := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == types.GroupServer},
			ID:            types.MessageID(id),
			Timestamp:     idTime(0),
		},
		Message: &waE2E.Message{Conversation: protoString(text)},
	}
	if mutate != nil {
		mutate(msg)
	}
	return msg
}

// historyMsg builds one history-sync message. participant is empty for 1:1
// threads (the sender is the thread itself) and the full sender JID in groups.
func historyMsg(chatJID, participant, id, text string, ts time.Time, pushName string) *waHistorySync.HistorySyncMsg {
	return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
		Key: &waCommon.MessageKey{
			RemoteJID:   protoString(chatJID),
			FromMe:      protoBool(false),
			ID:          protoString(id),
			Participant: protoString(participant),
		},
		Message:          &waE2E.Message{Conversation: protoString(text)},
		MessageTimestamp: protoUint64(uint64(ts.Unix())),
		PushName:         protoString(pushName),
	}}
}

func fullSync(conversations ...*waHistorySync.Conversation) *events.HistorySync {
	return &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType:      waHistorySync.HistorySync_FULL.Enum(),
		Conversations: conversations,
		ChunkOrder:    protoUint32(1),
		Progress:      protoUint32(100),
	}}
}

func protoUint64(v uint64) *uint64 { return &v }

func senderNameOf(t *testing.T, c *Client, id string) sql.NullString {
	t.Helper()
	var name sql.NullString
	if err := c.Store.Messages.QueryRow(`SELECT sender_name FROM messages WHERE id = ?`, id).Scan(&name); err != nil {
		t.Fatalf("sender_name of %s: %v", id, err)
	}
	return name
}

// ============================================================================
// A1 — no fabricated per-sender chat rows
// ============================================================================

// TestHandleMessageGroupLIDSenderWritesNoPhoneShell: a group sender gets NO
// chat row of its own — least of all `<lid digits>@s.whatsapp.net`, the shell
// that accumulated 1,324 empty rows in the live store.
func TestHandleMessageGroupLIDSenderWritesNoPhoneShell(t *testing.T) {
	c := newSessionClient(t)
	seedChat(t, c, idGroupJID)

	c.handleMessage(liveMessage("LIVE-G1", idGroup, idPeerLIDJID, "hello group", nil))

	if hasChat(t, c, idPeerLIDUser+"@s.whatsapp.net") {
		t.Fatalf("fabricated a phone-JID chat row for LID sender %s", idPeerLIDUser)
	}
	if hasChat(t, c, idPeerLIDJID.String()) {
		t.Fatalf("a group sender must not get a chat row of its own")
	}
	if !hasChat(t, c, idGroupJID) {
		t.Fatalf("the group's own chat row must exist")
	}
}

// TestHandleMessageOneToOneLIDChatKeepsTheLIDServer: a 1:1 thread addressed
// by LID is stored under the LID, once — never duplicated as a phone-JID row.
func TestHandleMessageOneToOneLIDChatKeepsTheLIDServer(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-D1", idPeerLIDJID, idPeerLIDJID, "dm via lid", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
	}))

	if hasChat(t, c, idPeerJID.String()) {
		t.Fatalf("fabricated a phone-JID chat row for a LID-addressed 1:1 thread")
	}
	if !hasChat(t, c, idPeerLIDJID.String()) {
		t.Fatalf("the 1:1 thread must be stored under its true (LID) address")
	}
	if n := countChats(t, c); n != 1 {
		t.Fatalf("one thread must make one chat row, got %d", n)
	}
}

// TestHandleMessageOneToOnePhoneChatKeepsThePhoneServer: the true-server rule
// cuts both ways — a phone-addressed 1:1 thread keeps its phone-JID row.
func TestHandleMessageOneToOnePhoneChatKeepsThePhoneServer(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-D2", idPeerJID, idPeerJID, "dm via phone", nil))

	if !hasChat(t, c, idPeerJID.String()) {
		t.Fatalf("the phone-addressed 1:1 thread lost its chat row")
	}
	if n := countChats(t, c); n != 1 {
		t.Fatalf("one thread must make one chat row, got %d", n)
	}
}

// TestHandleHistorySyncWritesNoSenderShells: the history lane wrote the same
// shells for every non-own sender. Two group senders and one LID 1:1 thread
// must yield exactly two chat rows: the group and the thread's true address.
func TestHandleHistorySyncWritesNoSenderShells(t *testing.T) {
	c := newSessionClient(t)

	c.handleHistorySync(fullSync(
		&waHistorySync.Conversation{
			ID:   protoString(idGroupJID),
			Name: protoString("Fixture Group"),
			Messages: []*waHistorySync.HistorySyncMsg{
				historyMsg(idGroupJID, idPeerLIDJID.String(), "H1", "hi", idTime(0), "Peer Push"),
				historyMsg(idGroupJID, idOtherLIDJID.String(), "H2", "yo", idTime(time.Minute), ""),
			},
		},
		&waHistorySync.Conversation{
			ID:          protoString(idPeerLIDJID.String()),
			PnJID:       protoString(idPeerJID.String()),
			LidJID:      protoString(idPeerLIDJID.String()),
			DisplayName: protoString("Peer Display"),
			Messages: []*waHistorySync.HistorySyncMsg{
				historyMsg(idPeerLIDJID.String(), "", "H3", "dm", idTime(2*time.Minute), "Peer Push"),
			},
		},
	))

	for _, shell := range []string{idPeerLIDUser + "@s.whatsapp.net", idOtherLID + "@s.whatsapp.net"} {
		if hasChat(t, c, shell) {
			t.Fatalf("history sync fabricated a phone-JID chat row for LID sender %s", shell)
		}
	}
	if hasChat(t, c, idPeerLIDJID.String()) == false || hasChat(t, c, idGroupJID) == false {
		t.Fatalf("the thread and the group must both be stored under their true addresses")
	}
	if n := countChats(t, c); n != 2 {
		t.Fatalf("want exactly 2 chat rows (group + thread), got %d", n)
	}
}

// ============================================================================
// A2 — pairs and push names persisted, with their source
// ============================================================================

// TestHandleMessagePersistsSenderAltPairWithSource: SenderAlt carries the
// sender's other address. The pair lands in pont's lid_mappings (bare LID,
// source message_alt) and in the whatsmeow LID map.
func TestHandleMessagePersistsSenderAltPairWithSource(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-P1", idPeerLIDJID, idPeerLIDJID, "dm", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
	}))

	phone, found := lidPairPhone(t, c, idPeerLIDUser)
	if !found || phone != idPeerUser {
		t.Fatalf("lid_mappings pair for %s: phone=%q found=%v, want phone %q", idPeerLIDUser, phone, found, idPeerUser)
	}
	if source := lidPairSource(t, c, idPeerLIDUser); source != "message_alt" {
		t.Fatalf("pair source = %q, want message_alt", source)
	}
	if alt := whatsAppAlt(t, c, idPeerLIDJID); alt != idPeerJID.String() {
		t.Fatalf("whatsmeow LID map: alt of %s = %q, want %q", idPeerLIDJID, alt, idPeerJID)
	}
}

// TestHandleMessagePersistsRecipientAltPair: an own message to a LID-addressed
// thread carries the peer's phone address in RecipientAlt — the same pair.
func TestHandleMessagePersistsRecipientAltPair(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-P2", idPeerLIDJID, idOwnJID, "out", func(m *events.Message) {
		m.Info.IsFromMe = true
		m.Info.RecipientAlt = idPeerJID
	}))

	phone, found := lidPairPhone(t, c, idPeerLIDUser)
	if !found || phone != idPeerUser {
		t.Fatalf("lid_mappings pair from RecipientAlt: phone=%q found=%v, want %q", phone, found, idPeerUser)
	}
	if source := lidPairSource(t, c, idPeerLIDUser); source != "message_alt" {
		t.Fatalf("pair source = %q, want message_alt", source)
	}
}

// TestHandleMessagePersistsPushNameOnBothAddresses: the push name of a live
// message is stored on the sender AND on its other address, so either JID
// can answer "who is this" offline.
func TestHandleMessagePersistsPushNameOnBothAddresses(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-N1", idPeerLIDJID, idPeerLIDJID, "dm", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
		m.Info.PushName = "Peer Push"
	}))

	for _, jid := range []types.JID{idPeerLIDJID, idPeerJID} {
		if got := storedPushName(t, c, jid); got != "Peer Push" {
			t.Fatalf("push name on %s = %q, want %q", jid, got, "Peer Push")
		}
	}
}

// TestHandleHistorySyncPersistsPairsWithTheirSources: the global
// PhoneNumberToLidMappings and each 1:1 conversation's PnJID/LidJID are
// pairs; each records where it came from.
func TestHandleHistorySyncPersistsPairsWithTheirSources(t *testing.T) {
	c := newSessionClient(t)

	c.handleHistorySync(fullSync(
		&waHistorySync.Conversation{
			ID:     protoString(idPeerLIDJID.String()),
			PnJID:  protoString(idPeerJID.String()),
			LidJID: protoString(idPeerLIDJID.String()),
			Messages: []*waHistorySync.HistorySyncMsg{
				historyMsg(idPeerLIDJID.String(), "", "H3", "dm", idTime(0), ""),
			},
		},
	))
	c.handleHistorySync(&events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_FULL.Enum(),
		PhoneNumberToLidMappings: []*waHistorySync.PhoneNumberToLIDMapping{
			{PnJID: protoString(idOtherJID.String()), LidJID: protoString(idOtherLIDJID.String())},
		},
	}})

	phone, found := lidPairPhone(t, c, idPeerLIDUser)
	if !found || phone != idPeerUser {
		t.Fatalf("conversation pair: phone=%q found=%v, want %q", phone, found, idPeerUser)
	}
	if source := lidPairSource(t, c, idPeerLIDUser); source != "history_sync_conversation" {
		t.Fatalf("conversation pair source = %q, want history_sync_conversation", source)
	}
	phone, found = lidPairPhone(t, c, idOtherLID)
	if !found || phone != idOtherUser {
		t.Fatalf("global mapping: phone=%q found=%v, want %q", phone, found, idOtherUser)
	}
	if source := lidPairSource(t, c, idOtherLID); source != "history_sync" {
		t.Fatalf("global mapping source = %q, want history_sync", source)
	}
	if alt := whatsAppAlt(t, c, idOtherLIDJID); alt != idOtherJID.String() {
		t.Fatalf("whatsmeow LID map: alt of %s = %q, want %q", idOtherLIDJID, alt, idOtherJID)
	}
}

// TestHandleHistorySyncPersistsPushNames: the PUSH_NAME sync's global names
// and the per-message PushName in a FULL sync both reach the contact store
// (whatsmeow itself only stores the former).
func TestHandleHistorySyncPersistsPushNames(t *testing.T) {
	c := newSessionClient(t)

	c.handleHistorySync(&events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_PUSH_NAME.Enum(),
		Pushnames: []*waHistorySync.Pushname{
			{ID: protoString(idOtherLIDJID.String()), Pushname: protoString("Other Push")},
		},
	}})
	c.handleHistorySync(fullSync(
		&waHistorySync.Conversation{
			ID:     protoString(idPeerLIDJID.String()),
			PnJID:  protoString(idPeerJID.String()),
			LidJID: protoString(idPeerLIDJID.String()),
			Messages: []*waHistorySync.HistorySyncMsg{
				historyMsg(idPeerLIDJID.String(), "", "H3", "dm", idTime(0), "Peer Push"),
			},
		},
	))

	if got := storedPushName(t, c, idOtherLIDJID); got != "Other Push" {
		t.Fatalf("PUSH_NAME sync name on %s = %q, want %q", idOtherLIDJID, got, "Other Push")
	}
	for _, jid := range []types.JID{idPeerLIDJID, idPeerJID} {
		if got := storedPushName(t, c, jid); got != "Peer Push" {
			t.Fatalf("per-message history push name on %s = %q, want %q", jid, got, "Peer Push")
		}
	}
}

// ============================================================================
// A3 — the resolution chain; digits are not a name
// ============================================================================

// TestResolveSenderNameChain: address-book FullName on EITHER address of the
// pair wins, then the push name (contact store, then the event's), then the
// business name; an unknown sender stays empty.
func TestResolveSenderNameChain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *Client)
		sender types.JID
		push   string
		want   string
	}{
		{
			name: "full name on the phone address, sender is the LID linked by the whatsmeow map",
			seed: func(t *testing.T, c *Client) {
				sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
				sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
			},
			sender: idPeerLIDJID,
			want:   "Fixture Peer",
		},
		{
			name: "full name on the LID address, sender is the phone",
			seed: func(t *testing.T, c *Client) {
				sessionContactName(t, c, idPeerLIDJID, "Fixture Peer", "Peer")
				sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
			},
			sender: idPeerJID,
			want:   "Fixture Peer",
		},
		{
			name: "full name known only through pont's lid_mappings",
			seed: func(t *testing.T, c *Client) {
				sessionContactName(t, c, idPeerLIDJID, "Fixture Peer", "Peer")
				if err := c.Store.StoreLIDMapping(idPeerLIDUser, idPeerUser, ""); err != nil {
					t.Fatalf("StoreLIDMapping: %v", err)
				}
			},
			sender: idPeerJID,
			want:   "Fixture Peer",
		},
		{
			name: "push name stored on the other address",
			seed: func(t *testing.T, c *Client) {
				sessionPushName(t, c, idPeerJID, "Stored Push")
				sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
			},
			sender: idPeerLIDJID,
			want:   "Stored Push",
		},
		{
			name:   "push name carried by the event",
			seed:   func(*testing.T, *Client) {},
			sender: idPeerLIDJID,
			push:   "Event Push",
			want:   "Event Push",
		},
		{
			name:   "business name",
			seed:   func(t *testing.T, c *Client) { sessionBusinessName(t, c, idPeerLIDJID, "Peer Shop") },
			sender: idPeerLIDJID,
			want:   "Peer Shop",
		},
		{
			name: "address book beats push and business",
			seed: func(t *testing.T, c *Client) {
				sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
				sessionPushName(t, c, idPeerLIDJID, "Stored Push")
				sessionBusinessName(t, c, idPeerLIDJID, "Peer Shop")
				sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
			},
			sender: idPeerLIDJID,
			push:   "Event Push",
			want:   "Fixture Peer",
		},
		{
			name:   "unknown stays empty — never the digits",
			seed:   func(*testing.T, *Client) {},
			sender: idOtherLIDJID,
			want:   "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSessionClient(t)
			tc.seed(t, c)
			if got := c.resolveSenderName(tc.sender.User, tc.sender, tc.push); got != tc.want {
				t.Fatalf("resolveSenderName(%s) = %q, want %q", tc.sender, got, tc.want)
			}
		})
	}
}

// TestResolvePreferredNameNeverReturnsBareDigits: resolvePreferredName used
// to end with `return parsedJID.User` — bare digits presented as a name.
func TestResolvePreferredNameNeverReturnsBareDigits(t *testing.T) {
	c := newSessionClient(t)
	for _, jid := range []string{idPeerJID.String(), idOtherLIDJID.String()} {
		if got := c.resolvePreferredName(jid); got != "" {
			t.Fatalf("resolvePreferredName(%q) = %q: digits are not a name", jid, got)
		}
	}
}

// TestDescribeMessageResolvesNameAcrossThePair: the watch output names a LID
// sender by the address-book entry stored under the phone address.
func TestDescribeMessageResolvesNameAcrossThePair(t *testing.T) {
	c := newSessionClient(t)
	sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)

	d := c.DescribeMessage(liveMessage("LIVE-W1", idPeerLIDJID, idPeerLIDJID, "dm", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
		m.Info.PushName = "Peer Push"
	}))
	if d.SenderName != "Fixture Peer" {
		t.Fatalf("watch sender_name = %q, want the address-book name %q", d.SenderName, "Fixture Peer")
	}
}

// ============================================================================
// A4 — unknown names are NULL, never ''
// ============================================================================

// TestHandleMessageStoresNullSenderNameWhenUnknown: pont wrote ” for an
// unknown sender, and COALESCE(sender_name, l.name) then preferred the ”
// over a stored LID name. NULL is the honest "unknown".
func TestHandleMessageStoresNullSenderNameWhenUnknown(t *testing.T) {
	c := newSessionClient(t)

	c.handleMessage(liveMessage("LIVE-U1", idOtherLIDJID, idOtherLIDJID, "anon", nil))

	if name := senderNameOf(t, c, "LIVE-U1"); name.Valid {
		t.Fatalf("unknown sender stored sender_name = %q, want NULL", name.String)
	}
}

// TestHandleHistorySyncStoresNullSenderNameWhenUnknown: same rule on the
// history lane.
func TestHandleHistorySyncStoresNullSenderNameWhenUnknown(t *testing.T) {
	c := newSessionClient(t)

	c.handleHistorySync(fullSync(&waHistorySync.Conversation{
		ID: protoString(idOtherLIDJID.String()),
		Messages: []*waHistorySync.HistorySyncMsg{
			historyMsg(idOtherLIDJID.String(), "", "H-U1", "anon", idTime(0), ""),
		},
	}))

	if name := senderNameOf(t, c, "H-U1"); name.Valid {
		t.Fatalf("unknown sender stored sender_name = %q, want NULL", name.String)
	}
}

// TestPersistOwnSendStoresNullSenderNameWhenUnknown: own rows follow the
// same rule.
func TestPersistOwnSendStoresNullSenderNameWhenUnknown(t *testing.T) {
	c := newSessionClient(t)

	c.persistOwnSend("OWN-U1", idPeerJID.String(), "hi", "", "", "", idTime(0), false, nil)

	if name := senderNameOf(t, c, "OWN-U1"); name.Valid {
		t.Fatalf("unknown own name stored sender_name = %q, want NULL", name.String)
	}
}
