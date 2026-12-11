package whatsapp

import (
	"testing"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// TestHandleMessageRecordsBothAltHints: an own message to a LID-addressed
// peer carries the peer's other address in RecipientAlt — and whatsmeow
// fills SenderAlt with the sender's own LID in decryptMessages once the
// session map knows it (whatsmeow message.go:339-349, for ANY phone-JID
// sender, own sends included). recordIdentityHints used a switch, so the
// sender's own pair — the one already known — won and the peer's pair was
// dropped. Both are the protocol's own statement of a pair: both are
// recorded, each with its source.
func TestHandleMessageRecordsBothAltHints(t *testing.T) {
	c := newSessionClient(t)
	ownLID := types.NewJID("987600000999", types.HiddenUserServer)

	c.handleMessage(liveMessage("LIVE-P3", idPeerLIDJID, idOwnJID, "out", func(m *events.Message) {
		m.Info.IsFromMe = true
		m.Info.SenderAlt = ownLID       // the sender's own other address
		m.Info.RecipientAlt = idPeerJID // the peer's other address
	}))

	for lidUser, wantPhone := range map[string]string{idPeerLIDUser: idPeerUser, ownLID.User: idOwnUser} {
		phone, found := lidPairPhone(t, c, lidUser)
		if !found || phone != wantPhone {
			t.Errorf("pair for LID %s: phone=%q found=%v, want %q", lidUser, phone, found, wantPhone)
			continue
		}
		if source := lidPairSource(t, c, lidUser); source != "message_alt" {
			t.Errorf("pair for LID %s: source=%q, want message_alt", lidUser, source)
		}
	}
}
