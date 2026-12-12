package whatsapp

// A lookup-only connection (`whois --online`) opts out of the pass that
// rewrites chat labels after a history sync.

import (
	"testing"

	waHistorySync "go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types/events"
)

// TestChatNameBackfillCanBeDisabled: a sync-complete event runs
// backfillChatNames, the pass that rewrites unnamed chat labels. A
// lookup-only connection (`whois --online`) must be able to opt out: the
// same event then relabels nothing.
func TestChatNameBackfillCanBeDisabled(t *testing.T) {
	seed := func(t *testing.T) *Client {
		t.Helper()
		c := newSessionClient(t)
		sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
		if _, err := c.Store.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, '')`, idPeerJID.String()); err != nil {
			t.Fatalf("seed unnamed chat: %v", err)
		}
		return c
	}
	nameOf := func(t *testing.T, c *Client) string {
		t.Helper()
		var name string
		if err := c.Store.Messages.QueryRow(`SELECT COALESCE(name, '') FROM chats WHERE jid = ?`, idPeerJID.String()).Scan(&name); err != nil {
			t.Fatalf("read chat name: %v", err)
		}
		return name
	}
	for _, tc := range []struct {
		name string
		evt  any
	}{
		{"HistorySync progress=100", &events.HistorySync{Data: &waHistorySync.HistorySync{Progress: protoUint32(100)}}},
		{"OfflineSyncCompleted", &events.OfflineSyncCompleted{Count: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Control: on an ordinary connection the pass runs and relabels the row.
			plain := seed(t)
			plain.handleEvent(tc.evt)
			if got := nameOf(t, plain); got != "Fixture Peer" {
				t.Fatalf("control: chat name = %q after %s, want the resolved name", got, tc.name)
			}

			off := seed(t)
			off.DisableChatNameBackfill()
			off.handleEvent(tc.evt)
			if got := nameOf(t, off); got != "" {
				t.Fatalf("chat name = %q after %s with the backfill disabled, want it untouched", got, tc.name)
			}
		})
	}
}
