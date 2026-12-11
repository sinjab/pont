package whatsapp

import (
	"testing"

	"go.mau.fi/whatsmeow/types"
)

// The stored-name tier (a name pont kept from group metadata, in
// lid_mappings) is keyed by LID. It was looked up with the bare digits of
// ANY sender — a phone number included — so a phone sender whose digits
// equaled somebody else's LID borrowed that person's name. Digits prove
// nothing: a LID address may read its own mapping, and a phone address
// reaches a stored name only through its VERIFIED pair.

func TestResolveSenderNameNeverBorrowsANameThroughPhoneDigits(t *testing.T) {
	c := newSessionClient(t)
	// An unrelated account's LID has exactly the peer's phone digits.
	if err := c.Store.StoreLIDMapping(idPeerUser, idOtherUser, "Unrelated Account"); err != nil {
		t.Fatalf("StoreLIDMapping: %v", err)
	}

	if got := c.resolveSenderName(idPeerUser, idPeerJID, ""); got != "" {
		t.Fatalf("a phone sender borrowed a LID mapping's name through its digits: %q", got)
	}

	lid := types.NewJID(idPeerUser, types.HiddenUserServer)
	if got := c.resolveSenderName(idPeerUser, lid, ""); got != "Unrelated Account" {
		t.Fatalf("the LID with those digits no longer reaches its own stored name: %q", got)
	}
}

func TestResolveSenderNameReachesTheStoredNameThroughTheVerifiedPair(t *testing.T) {
	c := newSessionClient(t)
	if err := c.Store.StoreLIDMapping(idPeerLIDUser, idPeerUser, "Stored LID Name"); err != nil {
		t.Fatalf("StoreLIDMapping: %v", err)
	}
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)

	for _, jid := range []types.JID{idPeerJID, idPeerLIDJID} {
		got, source := c.resolveName(jid, "")
		if got != "Stored LID Name" || source != NameSourceStored {
			t.Errorf("resolveName(%s) = %q from %q, want the pair's stored name from %q", jid, got, source, NameSourceStored)
		}
	}
}
