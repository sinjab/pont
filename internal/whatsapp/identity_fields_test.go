package whatsapp

import (
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/sinjab/pont/internal/store"
)

// TestContactFieldsOfAppliesIsNamePerAddress: the two addresses of a pair
// are merged phone-first. An address book that stores the phone side under
// its own number ("12025550102") put that digits-only FullName first, and
// isName then rejected the MERGED value — hiding the real name stored on
// the LID. isName is applied to each address before the two are chosen
// between.
func TestContactFieldsOfAppliesIsNamePerAddress(t *testing.T) {
	c := newSessionClient(t)
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
	sessionContactName(t, c, idPeerJID, idPeerUser, idPeerUser)    // the phone side: saved under its own number
	sessionContactName(t, c, idPeerLIDJID, "Fixture Peer", "Peer") // the LID side: the real name
	sessionPushName(t, c, idPeerJID, idPeerUser)                   // a digits-only push name hides nothing either
	sessionPushName(t, c, idPeerLIDJID, "Peer Push")

	fields := c.ContactFieldsOf(idPeerJID, idPeerLIDJID)
	if name, source := fields.Name(); name != "Fixture Peer" || source != NameSourceContact {
		t.Fatalf("Name() = %q from %q, want the LID's address-book name %q from %q", name, source, "Fixture Peer", NameSourceContact)
	}
	if fields.FullName != "Fixture Peer" || fields.FirstName != "Peer" {
		t.Errorf("FullName/FirstName = %q/%q, want %q/%q", fields.FullName, fields.FirstName, "Fixture Peer", "Peer")
	}
	if fields.PushName != "Peer Push" {
		t.Errorf("PushName = %q, want %q", fields.PushName, "Peer Push")
	}

	// Digits alone are never a name — on either field, on either address.
	if name, _ := c.ContactFieldsOf(idPeerJID, types.EmptyJID).Name(); name != "" {
		t.Errorf("a digits-only address-book entry resolved to a name: %q", name)
	}
}

// TestLookupIdentityDoesNotPickTheFirstOfSeveralLIDClaims: the session map
// is silent, and two LIDs in pont's table claim the same phone number.
// The fallback used to take pairs[0] — an arbitrary winner by sort order.
// A contested phone resolves to NO LID; the whatsmeow map still decides
// when it knows the pair, and each LID's own phone stays unambiguous (the
// table is keyed by LID).
func TestLookupIdentityDoesNotPickTheFirstOfSeveralLIDClaims(t *testing.T) {
	c := newSessionClient(t)
	if err := c.Store.StoreLIDPair(idPeerLIDUser, idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatalf("StoreLIDPair: %v", err)
	}
	if pn, lid := c.LookupIdentity(idPeerJID); pn != idPeerJID || lid != idPeerLIDJID {
		t.Fatalf("sole claim: pn=%s lid=%s, want %s / %s", pn, lid, idPeerJID, idPeerLIDJID)
	}

	rival := types.NewJID("987600000999", types.HiddenUserServer)
	if err := c.Store.StoreLIDPair(rival.User, idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatalf("StoreLIDPair (rival): %v", err)
	}
	if pn, lid := c.LookupIdentity(idPeerJID); pn != idPeerJID || !lid.IsEmpty() {
		t.Fatalf("contested phone: pn=%s lid=%s, want no LID — two LIDs claim %s and neither is picked", pn, lid, idPeerUser)
	}
	// From the LID's side the claim is a single row: its phone is known.
	if pn, lid := c.LookupIdentity(rival); pn != idPeerJID || lid != rival {
		t.Fatalf("rival LID: pn=%s lid=%s, want %s / %s", pn, lid, idPeerJID, rival)
	}

	// The session map is what the client routes by: when it knows the
	// pair, pont's conflicting row does not turn it into a contest.
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
	if pn, lid := c.LookupIdentity(idPeerJID); pn != idPeerJID || lid != idPeerLIDJID {
		t.Fatalf("map-backed pair: pn=%s lid=%s, want %s / %s", pn, lid, idPeerJID, idPeerLIDJID)
	}
}

// TestLookupIdentityTreatsBareAndFullLIDRowsAsOneClaim: lid_mappings can hold
// both bare ("987600000101") and full ("987600000101@lid") rows for one LID.
// Two spellings of the same LID are one claim, not a contest.
func TestLookupIdentityTreatsBareAndFullLIDRowsAsOneClaim(t *testing.T) {
	c := newSessionClient(t)
	if err := c.Store.StoreLIDPair(idPeerLIDUser, idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatalf("StoreLIDPair (bare): %v", err)
	}
	if err := c.Store.StoreLIDPair(idPeerLIDJID.String(), idPeerUser, "", store.LIDSourceLegacy); err != nil {
		t.Fatalf("StoreLIDPair (full): %v", err)
	}

	if pn, lid := c.LookupIdentity(idPeerJID); pn != idPeerJID || lid != idPeerLIDJID {
		t.Fatalf("duplicate LID spellings treated as contest: pn=%s lid=%s, want %s / %s", pn, lid, idPeerJID, idPeerLIDJID)
	}
	if pn, lid := c.LookupIdentity(idPeerLIDJID); pn != idPeerJID || lid != idPeerLIDJID {
		t.Fatalf("from LID side: pn=%s lid=%s, want %s / %s", pn, lid, idPeerJID, idPeerLIDJID)
	}

	// Adding a genuinely different LID still contests the phone.
	if err := c.Store.StoreLIDPair("987600000999", idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatalf("StoreLIDPair (rival): %v", err)
	}
	if pn, lid := c.LookupIdentity(idPeerJID); pn != idPeerJID || !lid.IsEmpty() {
		t.Fatalf("genuinely contested phone: pn=%s lid=%s, want no LID", pn, lid)
	}
}

func TestIsNameRejectsBlankDashAndDigits(t *testing.T) {
	for _, reject := range []string{"", " ", "   ", "\t\n ", "-", " - ", "12025550102", "+1 202-555-0102"} {
		if isName(reject) {
			t.Errorf("isName(%q) = true, want false", reject)
		}
	}
	for _, accept := range []string{"Fixture Peer", "A", "Room 101", "Jean-Luc"} {
		if !isName(accept) {
			t.Errorf("isName(%q) = false, want true", accept)
		}
	}

	// End-to-end through ContactFieldsOf: whitespace-only or "-" on the phone
	// address must not shadow a real name on the LID address.
	c := newSessionClient(t)
	sessionContactName(t, c, idPeerJID, "   ", "-")
	sessionPushName(t, c, idPeerJID, "-")
	sessionContactName(t, c, idPeerLIDJID, "Fixture Peer", "Peer")
	sessionPushName(t, c, idPeerLIDJID, "Peer Push")

	fields := c.ContactFieldsOf(idPeerJID, idPeerLIDJID)
	if fields.FullName != "Fixture Peer" || fields.FirstName != "Peer" || fields.PushName != "Peer Push" {
		t.Errorf("ContactFieldsOf = %+v, want LID's real names behind blank/dash phone entries", fields)
	}
}
