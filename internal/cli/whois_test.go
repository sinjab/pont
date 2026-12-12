package cli

// `pont whois <phone|jid>` — offline by default. These run the REAL command
// against the paired temp fixture (session_fixture_test.go) with the network
// tripwire armed; no test here may connect.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	pontstore "github.com/sinjab/pont/internal/store"
)

func whoisJSON(t *testing.T, dir string, args ...string) map[string]any {
	t.Helper()
	out, err := runAtDir(t, dir, append([]string{"whois"}, args...)...)
	if err != nil {
		t.Fatalf("whois %v: %v", args, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("whois %v: not one JSON object: %q (%v)", args, out, err)
	}
	return m
}

func wantField(t *testing.T, m map[string]any, key string, want any) {
	t.Helper()
	got, ok := m[key]
	if !ok {
		t.Errorf("missing %q in %v", key, m)
		return
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("%s = %s, want %s", key, gotJSON, wantJSON)
	}
}

func wantAbsent(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, ok := m[k]; ok {
			t.Errorf("unexpected %q = %v in %v", k, v, m)
		}
	}
}

func TestWhoisCommandRegistration(t *testing.T) {
	if findCmd(rootCmd, "whois") == nil {
		t.Fatal("`pont whois` is not registered")
	}
	out, err := runAtDir(t, t.TempDir(), "whois", "--help")
	if err != nil {
		t.Fatalf("whois --help: %v", err)
	}
	for _, want := range []string{"offline", "--online", "ID map", "--save-avatar"} {
		if !strings.Contains(out, want) {
			t.Errorf("whois --help does not mention %q:\n%s", want, out)
		}
	}
}

func TestWhoisUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no argument", []string{"whois"}, "accepts 1 arg"},
		{"two arguments", []string{"whois", "1", "2"}, "accepts 1 arg"},
		{"group jid", []string{"whois", fxGroupJID}, "groups"},
		{"not a number", []string{"whois", "alice"}, "phone number"},
		{"too short", []string{"whois", "123"}, "phone number"},
		{"letters after digits", []string{"whois", "12025550102abc"}, "phone number"},
		{"unknown server", []string{"whois", "12025550102@hosted"}, "server"},
		{"avatar without online", []string{"whois", fxPeerLIDJ, "--save-avatar", t.TempDir()}, "--online"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runAtDir(t, buildIdentityFixture(t), tc.args...)
			if got := ExitCode(err); got != 2 {
				t.Errorf("exit = %d, want 2 (error: %v)", got, err)
			}
			if out != "" {
				t.Errorf("usage error printed a report: %q", out)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestWhoisOfflineLIDResolvesThePair: a privacy LID is answered with the
// phone identity — pair and its origin, the address-book name stored under
// the OTHER address, traffic, shared groups, and the stale competing claim.
func TestWhoisOfflineLIDResolvesThePair(t *testing.T) {
	dir := buildIdentityFixture(t)
	m := whoisJSON(t, dir, fxPeerLIDJ)

	wantField(t, m, "query", fxPeerLIDJ)
	wantField(t, m, "jid", fxPeerPN)
	wantField(t, m, "lid", fxPeerLIDJ)
	wantField(t, m, "phone_number", fxPeerUser)
	wantField(t, m, "pair", map[string]any{"lid": fxPeerLIDJ, "phone": fxPeerPN, "source": "legacy"})
	wantField(t, m, "name", "Fixture Peer")
	wantField(t, m, "name_source", "contact")
	wantField(t, m, "full_name", "Fixture Peer")
	wantField(t, m, "first_name", "Peer")
	wantField(t, m, "push_name", "Peer Push")
	wantField(t, m, "message_count", 4)
	wantField(t, m, "last_message_time", "2026-12-12T09:05:00Z")
	wantField(t, m, "shared_groups", []any{fxGroupJID})
	wantField(t, m, "conflicts", []any{map[string]any{"lid": fxDupLIDJ, "phone": fxPeerPN, "source": "legacy"}})
	// Never invented: no address-book or business fields exist for this pair.
	wantAbsent(t, m, "pn_unmapped", "business_name", "redacted_phone", "on_whatsapp", "avatar_path")
}

// TestWhoisOfflinePhoneResolvesTheSameIdentity: a phone number — with or
// without "+", as a JID, or as bare digits — finds the same identity.
func TestWhoisOfflinePhoneResolvesTheSameIdentity(t *testing.T) {
	dir := buildIdentityFixture(t)
	for _, query := range []string{"+" + fxPeerUser, fxPeerUser, fxPeerPN} {
		m := whoisJSON(t, dir, query)
		wantField(t, m, "query", query)
		wantField(t, m, "jid", fxPeerPN)
		wantField(t, m, "lid", fxPeerLIDJ)
		wantField(t, m, "phone_number", fxPeerUser)
		wantField(t, m, "name", "Fixture Peer")
		wantField(t, m, "message_count", 4)
	}
}

// TestWhoisOfflineUnmappedLIDNeverInventsAPhone: a LID with no known phone
// is reported as such — no phone_number, no fabricated @s.whatsapp.net.
func TestWhoisOfflineUnmappedLIDNeverInventsAPhone(t *testing.T) {
	m := whoisJSON(t, buildIdentityFixture(t), fxSoloLIDJ)

	wantField(t, m, "jid", fxSoloLIDJ)
	wantField(t, m, "lid", fxSoloLIDJ)
	wantField(t, m, "pn_unmapped", true)
	wantField(t, m, "name", "Solo Push")
	wantField(t, m, "name_source", "push")
	wantField(t, m, "push_name", "Solo Push")
	wantField(t, m, "redacted_phone", fxSoloRedacted)
	wantField(t, m, "message_count", 2)
	wantField(t, m, "shared_groups", []any{fxGroupJID})
	wantAbsent(t, m, "phone_number", "pair", "conflicts")
}

// TestWhoisOfflinePontOnlyPair: a pair pont learned on its own (lid_mappings,
// no whatsmeow map entry) still resolves the address-book name stored under
// the phone address.
func TestWhoisOfflinePontOnlyPair(t *testing.T) {
	m := whoisJSON(t, buildIdentityFixture(t), fxLocalLIDJ)

	wantField(t, m, "jid", fxLocalPN)
	wantField(t, m, "lid", fxLocalLIDJ)
	wantField(t, m, "phone_number", fxLocalUser)
	wantField(t, m, "name", "Fixture Local")
	wantField(t, m, "name_source", "contact")
	wantField(t, m, "message_count", 1)
	wantAbsent(t, m, "shared_groups", "pn_unmapped", "conflicts")
}

// TestWhoisOfflineFormats: the report renders for humans and --jq, and an
// unknown number is an honest empty report (exit 0), never a guess.
func TestWhoisOfflineFormats(t *testing.T) {
	dir := buildIdentityFixture(t)

	out, err := runAtDir(t, dir, "whois", "--format", "human", fxPeerLIDJ)
	if err != nil || !strings.Contains(out, "Fixture Peer") || strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Errorf("human report: %q (%v)", out, err)
	}
	out, err = runAtDir(t, dir, "whois", "--jq", ".name", fxPeerLIDJ)
	if err != nil || strings.TrimSpace(out) != "Fixture Peer" {
		t.Errorf("--jq .name: %q (%v)", out, err)
	}

	m := whoisJSON(t, dir, "+12025550199")
	wantField(t, m, "jid", "12025550199@s.whatsapp.net")
	wantField(t, m, "phone_number", "12025550199")
	wantField(t, m, "message_count", 0)
	wantAbsent(t, m, "lid", "name", "pair", "pn_unmapped", "shared_groups", "last_message_time")
}

// TestWhoisOfflineLeavesTheStoresUntouched: whois is a read — the same
// identity answers identically from either address, and pont's pair table
// holds exactly the rows the fixture wrote.
func TestWhoisOfflineLeavesTheStoresUntouched(t *testing.T) {
	dir := buildIdentityFixture(t)
	first := whoisJSON(t, dir, fxPeerLIDJ)
	delete(first, "query")
	second := whoisJSON(t, dir, fxPeerPN)
	delete(second, "query")

	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		t.Errorf("second run differs:\n%s\n%s", a, b)
	}

	db, err := pontstore.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}
	defer db.CloseQuietly()
	var n int
	if err := db.Messages.QueryRow(`SELECT COUNT(*) FROM lid_mappings`).Scan(&n); err != nil {
		t.Fatalf("count lid_mappings: %v", err)
	}
	if n != 3 {
		t.Fatalf("lid_mappings holds %d rows after whois, want the 3 the fixture wrote", n)
	}
}

func TestWhoisOfflineContestedPhoneSurfacesConflicts(t *testing.T) {
	dir := buildContactsMergeFixture(t)
	m := whoisJSON(t, dir, "+"+fxContestUser)

	wantField(t, m, "jid", fxContestPN)
	wantField(t, m, "phone_number", fxContestUser)
	wantAbsent(t, m, "lid", "pair")
	wantField(t, m, "conflicts", []any{
		map[string]any{"lid": fxContestLIDAJ, "phone": fxContestPN, "source": "legacy"},
		map[string]any{"lid": fxContestLIDBJ, "phone": fxContestPN, "source": "legacy"},
	})
}
