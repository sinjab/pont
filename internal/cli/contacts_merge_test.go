package cli

// `pont contacts` merges the session's contact rows into one entry per
// account. The store iterates in random order, so everything about the
// merge must not depend on it: which field value is chosen, and — when
// several LIDs claim one phone number — whether any LID is attached at all.

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"

	pontstore "github.com/sinjab/pont/internal/store"
	"github.com/sinjab/pont/internal/whatsapp"
)

const (
	// The address book stores the phone side under its own number; the LID
	// side carries the real name.
	fxDigitsUser = "12025550105"
	fxDigitsLID  = "987600000205"
	// Two LIDs claim this phone in pont's table and the session map is
	// silent about it: the claim is contested.
	fxContestUser = "12025550106"
	fxContestLIDA = "987600000207"
	fxContestLIDB = "987600000208"

	fxDigitsPN     = fxDigitsUser + "@s.whatsapp.net"
	fxDigitsLIDJ   = fxDigitsLID + "@lid"
	fxContestPN    = fxContestUser + "@s.whatsapp.net"
	fxContestLIDAJ = fxContestLIDA + "@lid"
	fxContestLIDBJ = fxContestLIDB + "@lid"
)

// buildContactsMergeFixture is buildIdentityFixture plus the identities
// these tests need, seeded through whatsmeow's own APIs into the same
// session.db (the device is already paired and saved there).
func buildContactsMergeFixture(t *testing.T) string {
	t.Helper()
	dir := buildIdentityFixture(t)

	ctx := context.Background()
	container, err := sqlstore.New(ctx, "sqlite3", "file:"+filepath.Join(dir, "store", "session.db")+"?_foreign_keys=on", nil)
	if err != nil {
		t.Fatalf("open session store: %v", err)
	}
	defer func() { _ = container.Close() }()
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	digitsPN, digitsLID := types.NewJID(fxDigitsUser, types.DefaultUserServer), types.NewJID(fxDigitsLID, types.HiddenUserServer)
	contestPN := types.NewJID(fxContestUser, types.DefaultUserServer)
	contestA, contestB := types.NewJID(fxContestLIDA, types.HiddenUserServer), types.NewJID(fxContestLIDB, types.HiddenUserServer)
	contacts := dev.Contacts
	for _, step := range []struct {
		name string
		fn   func() error
	}{
		{"digits-only phone entry (phone side)", func() error {
			return contacts.PutContactName(ctx, digitsPN, fxDigitsUser, fxDigitsUser)
		}},
		{"real name on the LID side", func() error {
			return contacts.PutContactName(ctx, digitsLID, "Digits", "Digits Fixture")
		}},
		{"digits pair in the whatsmeow LID map", func() error { return dev.LIDs.PutLIDMapping(ctx, digitsLID, digitsPN) }},
		{"contested phone: address-book name", func() error {
			return contacts.PutContactName(ctx, contestPN, "Contest", "Contest Fixture")
		}},
		{"claim A push name", func() error {
			_, _, err := contacts.PutPushName(ctx, contestA, "Claim A Push")
			return err
		}},
		{"claim B push name", func() error {
			_, _, err := contacts.PutPushName(ctx, contestB, "Claim B Push")
			return err
		}},
	} {
		if err := step.fn(); err != nil {
			t.Fatalf("seed %s: %v", step.name, err)
		}
	}

	db, err := pontstore.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}
	defer db.CloseQuietly()
	// The two claims live in pont's table only (bare LID user -> bare phone
	// user, the form the group-info lane writes).
	for _, lid := range []string{fxContestLIDA, fxContestLIDB} {
		if _, err := db.Messages.Exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?, ?, NULL, ?)`,
			lid, fxContestUser, fxTime(t, "2026-12-01T00:00:00Z")); err != nil {
			t.Fatalf("seed claim %s: %v", lid, err)
		}
	}
	return dir
}

// contactsRaw runs the command once and returns stdout verbatim, so two
// runs can be compared byte for byte.
func contactsRaw(t *testing.T, dir string) string {
	t.Helper()
	out, err := runAtDir(t, dir, "contacts", "--format", "json")
	if err != nil {
		t.Fatalf("contacts: %v", err)
	}
	return out
}

// TestContactsMergeIsDeterministic: fifteen passes over the same store —
// each with a fresh, random iteration order — print the same bytes.
func TestContactsMergeIsDeterministic(t *testing.T) {
	dir := buildContactsMergeFixture(t)
	want := contactsRaw(t, dir)
	for i := 1; i < 15; i++ {
		if got := contactsRaw(t, dir); got != want {
			t.Fatalf("pass %d differs from pass 0 (the merge depends on map order):\n--- pass 0 ---\n%s\n--- pass %d ---\n%s", i, want, i, got)
		}
	}
}

// TestContactsNamesTheRealNameBehindADigitsOnlyEntry: the phone side of a
// pair is saved under its own number, the LID side under a real name. The
// entry must carry the real name — a digits-only value on one address
// hides nothing stored on the other.
func TestContactsNamesTheRealNameBehindADigitsOnlyEntry(t *testing.T) {
	list := contactsJSON(t, buildContactsMergeFixture(t))

	digits := byJID(t, list, fxDigitsPN)
	wantField(t, digits, "lid", fxDigitsLIDJ)
	wantField(t, digits, "phone_number", fxDigitsUser)
	wantField(t, digits, "name", "Digits Fixture")
	wantField(t, digits, "first_name", "Digits")
}

// TestContactsDoesNotMergeAContestedLID: two LIDs claim one phone and the
// session map does not settle it. No LID is picked for the phone — neither
// the lexicographically first nor the row that happened to come first —
// and neither claimant's fields are merged into the phone's entry. Each
// claim is listed on its own LID, without a phone number.
func TestContactsDoesNotMergeAContestedLID(t *testing.T) {
	list := contactsJSON(t, buildContactsMergeFixture(t))

	phone := byJID(t, list, fxContestPN)
	wantField(t, phone, "phone_number", fxContestUser)
	wantField(t, phone, "name", "Contest Fixture")
	wantAbsent(t, phone, "lid", "push_name")

	for claim, push := range map[string]string{fxContestLIDAJ: "Claim A Push", fxContestLIDBJ: "Claim B Push"} {
		entry := byJID(t, list, claim)
		wantField(t, entry, "lid", claim)
		wantField(t, entry, "push_name", push)
		wantField(t, entry, "name", push)
		wantAbsent(t, entry, "phone_number")
	}

	// The four identities of the base fixture, the digits entry, the
	// contested phone and its two claims — each account once.
	if len(list) != 8 {
		t.Errorf("got %d entries, want 8:\n%s", len(list), strings.Join(jidsOf(list), "\n"))
	}
}

func jidsOf(list []map[string]any) []string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		if s, ok := c["jid"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

type countingContactStore struct {
	waStore.ContactStore
	getContactCalls int
}

func (s *countingContactStore) GetContact(ctx context.Context, user types.JID) (types.ContactInfo, error) {
	s.getContactCalls++
	return s.ContactStore.GetContact(ctx, user)
}

// TestContactsKeepsLegacyCUSNameAndAvoidsNPlusOneQueries: a contact stored
// only under @c.us keeps its address-book name, and listContacts reuses the
// map returned by AllContacts without per-account GetContact re-queries.
func TestContactsKeepsLegacyCUSNameAndAvoidsNPlusOneQueries(t *testing.T) {
	dir := buildIdentityFixture(t)
	ctx := context.Background()

	const legacyUser = "12025550108"
	legacyJID := types.NewJID(legacyUser, types.LegacyUserServer)

	container, err := sqlstore.New(ctx, "sqlite3", "file:"+filepath.Join(dir, "store", "session.db")+"?_foreign_keys=on", nil)
	if err != nil {
		t.Fatalf("open session store: %v", err)
	}
	defer func() { _ = container.Close() }()
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	if err := dev.Contacts.PutContactName(ctx, legacyJID, "Legacy", "Legacy Fixture"); err != nil {
		t.Fatalf("seed legacy contact: %v", err)
	}

	// CLI end-to-end check: @c.us-only contact keeps its name.
	list := contactsJSON(t, dir)
	legacy := byJID(t, list, legacyUser+"@s.whatsapp.net")
	wantField(t, legacy, "phone_number", legacyUser)
	wantField(t, legacy, "name", "Legacy Fixture")
	wantField(t, legacy, "first_name", "Legacy")

	// Direct listContacts check: zero per-account GetContact re-queries.
	db, err := pontstore.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}
	defer db.CloseQuietly()
	client, err := whatsapp.New(db, filepath.Join(dir, "store"), false, nil)
	if err != nil {
		t.Fatalf("whatsapp.New: %v", err)
	}
	spy := &countingContactStore{ContactStore: client.WA.Store.Contacts}
	client.WA.Store.Contacts = spy
	if _, err := listContacts(ctx, client, ""); err != nil {
		t.Fatalf("listContacts: %v", err)
	}
	if spy.getContactCalls != 0 {
		t.Errorf("listContacts made %d GetContact queries after AllContacts, want 0", spy.getContactCalls)
	}
}
