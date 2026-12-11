package whatsapp

import (
	"testing"

	"go.mau.fi/whatsmeow/types/events"
)

// TestDescribeMessageTrustsTheEventsOwnAltAddress: a live event states the
// sender's other address itself (SenderAlt). The watch output must be able
// to name the sender by the address-book entry stored under that other
// address — on the very first message, before any store holds the pair.
func TestDescribeMessageTrustsTheEventsOwnAltAddress(t *testing.T) {
	c := newSessionClient(t)
	sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")

	d := c.DescribeMessage(liveMessage("LIVE-W2", idPeerLIDJID, idPeerLIDJID, "dm", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
		m.Info.PushName = "Peer Push"
	}))
	if d.SenderName != "Fixture Peer" {
		t.Fatalf("watch sender_name = %q, want the address-book name behind SenderAlt %q", d.SenderName, "Fixture Peer")
	}
}
