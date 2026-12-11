package cli

// `pont contacts` reads the local session store — no connection. The paired
// temp fixture would let a forced connection reach the network; the tripwire
// in runAtDir makes that fail on-loopback instead, and these tests require
// the command to succeed without it.

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

func contactsJSON(t *testing.T, dir string, args ...string) []map[string]any {
	t.Helper()
	out, err := runAtDir(t, dir, append([]string{"contacts", "--format", "json"}, args...)...)
	if err != nil {
		t.Fatalf("contacts %v: %v", args, err)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("contacts %v: not a JSON array: %q (%v)", args, out, err)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i]["jid"].(string) < list[j]["jid"].(string)
	})
	return list
}

func byJID(t *testing.T, list []map[string]any, jid string) map[string]any {
	t.Helper()
	for _, c := range list {
		if c["jid"] == jid {
			return c
		}
	}
	t.Fatalf("no contact with jid %q in %v", jid, list)
	return nil
}

// TestContactsReadsLocallyWithoutConnecting: the list is a local read. The
// fixture session is paired, so a forced connection would be attempted here
// — and refused by the tripwire.
func TestContactsReadsLocallyWithoutConnecting(t *testing.T) {
	dir := buildIdentityFixture(t)
	start := time.Now()
	if list := contactsJSON(t, dir); len(list) != 4 {
		t.Fatalf("want 4 identities, got %d: %v", len(list), list)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("contacts took %v — something waited on a connection", d)
	}
}

// TestContactsMergesPairsAndNeverReportsALIDAsPhoneNumber: one entry per
// person. A LID row is no longer printed with its digits as phone_number;
// when the pair is known the entry carries both addresses and the
// address-book name stored under either of them.
func TestContactsMergesPairsAndNeverReportsALIDAsPhoneNumber(t *testing.T) {
	list := contactsJSON(t, buildIdentityFixture(t))
	if len(list) != 4 {
		t.Fatalf("want 4 identities, got %d: %v", len(list), list)
	}

	peer := byJID(t, list, fxPeerPN)
	wantField(t, peer, "lid", fxPeerLIDJ)
	wantField(t, peer, "phone_number", fxPeerUser)
	wantField(t, peer, "name", "Fixture Peer")
	wantField(t, peer, "first_name", "Peer")
	wantField(t, peer, "push_name", "Peer Push")
	wantAbsent(t, peer, "business_name", "redacted_phone")

	shop := byJID(t, list, fxShopPN)
	wantField(t, shop, "phone_number", fxShopUser)
	wantField(t, shop, "name", "Fixture Shop")
	wantField(t, shop, "business_name", "Fixture Shop")
	wantAbsent(t, shop, "lid")

	// The pair pont knows on its own (lid_mappings only) still merges.
	local := byJID(t, list, fxLocalPN)
	wantField(t, local, "lid", fxLocalLIDJ)
	wantField(t, local, "phone_number", fxLocalUser)
	wantField(t, local, "name", "Fixture Local")

	// An unmapped LID is its own entry: its digits are NOT a phone number.
	solo := byJID(t, list, fxSoloLIDJ)
	wantField(t, solo, "lid", fxSoloLIDJ)
	wantField(t, solo, "name", "Solo Push")
	wantField(t, solo, "push_name", "Solo Push")
	wantField(t, solo, "redacted_phone", fxSoloRedacted)
	wantAbsent(t, solo, "phone_number")

	for _, c := range list {
		if pn, ok := c["phone_number"].(string); ok && strings.HasPrefix(pn, "9876") {
			t.Fatalf("a LID's digits were reported as phone_number: %v", c)
		}
	}
}

// TestContactsQueryMatchesNameAddressesAndLabels: --query matches the name,
// either address, or a label (push/business name).
func TestContactsQueryMatchesNameAddressesAndLabels(t *testing.T) {
	dir := buildIdentityFixture(t)
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"shop", fxShopPN},         // name, case-insensitive
		{"Fixture Shop", fxShopPN}, // name and business-name label
		{fxSoloLID, fxSoloLIDJ},    // LID digits
		{fxPeerLID, fxPeerPN},      // LID digits of a merged pair
		{fxLocalUser, fxLocalPN},   // phone digits
		{"peer", fxPeerPN},         // first name
		{"Solo Push", fxSoloLIDJ},  // push name label
	} {
		list := contactsJSON(t, dir, "--query", tc.query)
		if len(list) != 1 || list[0]["jid"] != tc.want {
			t.Errorf("--query %q: got %v, want exactly %s", tc.query, list, tc.want)
		}
	}
	if list := contactsJSON(t, dir, "--query", "nobody"); len(list) != 0 {
		t.Errorf("--query nobody: got %v, want none", list)
	}
}
