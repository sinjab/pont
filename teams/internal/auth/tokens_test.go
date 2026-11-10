// tokens_test.go — expiry laws, JWT reads, harvest-merge laws,
// save/load round-trip (incl. the redacted expired-shape fixture).
package auth

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

func testState(t *testing.T) *config.State {
	t.Helper()
	return config.ResolveState(t.TempDir())
}

func syntheticJWT(claims map[string]interface{}) string {
	mk := func(v interface{}) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return mk(map[string]string{"alg": "none"}) + "." + mk(claims) + "."
}

func TestTokenEntryExpiryStringAndNumber(t *testing.T) {
	now := time.Unix(1_794_300_000, 0)
	// expires_on arrives as a STRING from the MSAL harvest...
	s := &TokenEntry{ExpiresOn: json.RawMessage(`"1794299900"`)}
	if !s.ExpiredAt(now) {
		t.Error("string expires_on 100s in the past must be expired")
	}
	future := &TokenEntry{ExpiresOn: json.RawMessage(`"1794303600"`)}
	if future.ExpiredAt(now) {
		t.Error("string expires_on in the future must be live")
	}
	// ...and as a NUMBER when derived from a JWT.
	n := &TokenEntry{ExpiresOn: json.RawMessage(`1794299000`)}
	if !n.ExpiredAt(now) {
		t.Error("number expires_on in the past must be expired")
	}
	// The boundary check is strict > (fork: now > expires_on).
	edge := &TokenEntry{ExpiresOn: json.RawMessage(`1794300000`)}
	if edge.ExpiredAt(now) {
		t.Error("expires_on == now is NOT yet expired (strict >)")
	}
	// Unreadable = treated as expired by callers checking the value.
	if (&TokenEntry{}).ExpiresAt() != 0 {
		t.Error("empty expires_on must resolve to 0")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	state := testState(t)
	ts := &TokenStore{
		IC3:    &TokenEntry{Secret: "s1", ExpiresOn: json.RawMessage(`"2000000000"`)},
		Search: &TokenEntry{Secret: "s2", ExpiresOn: json.RawMessage(`2000000000`)},
		Region: "emea",
	}
	if err := Save(state, ts); err != nil {
		t.Fatal(err)
	}
	// File perms: secrets inside.
	info, err := os.Stat(state.TokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("tokens.json perms = %v, want 0600", info.Mode().Perm())
	}
	got, err := Load(state)
	if err != nil {
		t.Fatal(err)
	}
	if got.IC3 == nil || got.IC3.Secret != "s1" {
		t.Errorf("ic3 round-trip: %#v", got.IC3)
	}
	if got.Region != "emea" {
		t.Errorf("region round-trip: %q", got.Region)
	}
	// expires_on form is preserved verbatim (string stays string).
	if string(got.IC3.ExpiresOn) != `"2000000000"` {
		t.Errorf("ic3 expires_on form: %s", got.IC3.ExpiresOn)
	}
	if string(got.Search.ExpiresOn) != `2000000000` {
		t.Errorf("search expires_on form: %s", got.Search.ExpiresOn)
	}
	if got.RegionOrDefault() != "emea" {
		t.Error("RegionOrDefault")
	}
	if (&TokenStore{}).RegionOrDefault() != config.DefaultRegion {
		t.Error("default region must be amer")
	}
}

// TestExpiredShapeFixtureParses: the redacted live tokens.json shape
// (string expires_on entries + region) decodes and reports expiry
// correctly against the fixture's epoch (2026-11-10).
func TestExpiredShapeFixtureParses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "tokens-EXPIRED-SHAPE.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ts TokenStore
	if err := json.Unmarshal(raw, &ts); err != nil {
		t.Fatal(err)
	}
	if ts.IC3 == nil || ts.Search == nil || ts.Presence == nil {
		t.Fatal("fixture must decode all three token entries")
	}
	if ts.IC3.Secret != "<REDACTED-SECRET>" {
		t.Error("fixture secrets stay redacted")
	}
	after := time.Unix(1_794_310_000, 0) // fixture epoch + ~1.8h
	if !ts.IC3.ExpiredAt(after) {
		t.Error("ic3 (expires 1794303571) must be expired after 1794310000")
	}
	before := time.Unix(1_794_290_000, 0)
	if ts.IC3.ExpiredAt(before) {
		t.Error("ic3 must be live before its expiry")
	}
	if ts.Region != "amer" {
		t.Errorf("region = %q, want amer", ts.Region)
	}
	// Get() semantics on the fixture.
	if _, ok := ts.Get("ic3", after); ok {
		t.Error("Get(ic3) after expiry must miss")
	}
	if _, ok := ts.Get("ic3", before); !ok {
		t.Error("Get(ic3) before expiry must hit")
	}
}

func TestMyMRIFromIC3Claims(t *testing.T) {
	tok := syntheticJWT(map[string]interface{}{"oid": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
	ts := &TokenStore{IC3: &TokenEntry{Secret: tok, ExpiresOn: json.RawMessage(`"2000000000"`)}}
	if got := ts.MyMRI(); got != "8:orgid:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Errorf("MyMRI = %q", got)
	}
	if (&TokenStore{}).MyMRI() != "" {
		t.Error("no ic3 → no MRI")
	}
}

// TestApplyHarvestLawsNeverSavesExpired: the silent-stale-harvest trap
// (proven 2026-10-28): a harvest whose ic3 is ALREADY expired must be
// refused — never written over the store.
func TestApplyHarvestLawsNeverSavesExpired(t *testing.T) {
	now := time.Unix(1_794_300_000, 0)
	stale := &TokenStore{
		IC3: &TokenEntry{
			Secret:    "stale",
			ExpiresOn: json.RawMessage(`"1794299000"`), // 1000s in the past
		},
	}
	if _, err := ApplyHarvestLaws(&TokenStore{}, stale, now); err == nil {
		t.Fatal("expired harvest MUST be refused")
	} else if !strings.Contains(err.Error(), "refusing to save") &&
		!strings.Contains(err.Error(), "EXPIRED") {
		t.Errorf("error must explain the refusal + recovery: %v", err)
	}

	// Live harvest merges: ic3 replaced, expired secondaries NOT.
	existing := &TokenStore{
		IC3:    &TokenEntry{Secret: "old", ExpiresOn: json.RawMessage(`"1794300000"`)},
		Search: &TokenEntry{Secret: "stale-search", ExpiresOn: json.RawMessage(`"1794290000"`)},
	}
	fresh := &TokenStore{
		IC3:      &TokenEntry{Secret: "new", ExpiresOn: json.RawMessage(`"1794310000"`)},
		Search:   &TokenEntry{Secret: "stale2", ExpiresOn: json.RawMessage(`"1794280000"`)},
		Presence: &TokenEntry{Secret: "fresh-pres", ExpiresOn: json.RawMessage(`"1794320000"`)},
		Region:   "emea",
	}
	merged, err := ApplyHarvestLaws(existing, fresh, now)
	if err != nil {
		t.Fatal(err)
	}
	if merged.IC3.Secret != "new" {
		t.Errorf("ic3 must take the fresh harvest: %q", merged.IC3.Secret)
	}
	if merged.Search.Secret != "stale-search" {
		t.Errorf("expired harvested search must NOT regress the store: %q", merged.Search.Secret)
	}
	if merged.Presence.Secret != "fresh-pres" {
		t.Error("live harvested presence must merge in")
	}
	if merged.Region != "emea" {
		t.Error("region must update")
	}

	// No ic3 at all = refusal.
	if _, err := ApplyHarvestLaws(&TokenStore{}, &TokenStore{}, now); err == nil {
		t.Error("harvest without ic3 must be refused")
	}
}

func TestMoveTokensAside(t *testing.T) {
	state := testState(t)
	if _, err := MoveTokensAside(state); err == nil {
		t.Fatal("no tokens file must error")
	}
	if err := Save(state, &TokenStore{Region: "amer"}); err != nil {
		t.Fatal(err)
	}
	aside, err := MoveTokensAside(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(aside, "tokens-expired-") {
		t.Errorf("aside path: %q", aside)
	}
	if _, err := os.Stat(state.TokenPath()); !os.IsNotExist(err) {
		t.Error("original must be MOVED, not copied")
	}
}

func TestLogoutRemovesTokensAndProfile(t *testing.T) {
	state := testState(t)
	if err := Save(state, &TokenStore{}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state.BrowserProfilePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Logout(state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state.TokenPath()); !os.IsNotExist(err) {
		t.Error("logout must remove tokens.json")
	}
	if _, err := os.Stat(state.BrowserProfilePath()); !os.IsNotExist(err) {
		t.Error("logout must remove the browser profile (destructive — the warning covers this)")
	}
}

func TestSharePointTokenCaching(t *testing.T) {
	state := testState(t)
	ts := &TokenStore{}
	tok := syntheticJWT(map[string]interface{}{"exp": float64(time.Now().Add(time.Hour).Unix())})
	ts.SetSharePointToken("Host-My.SharePoint.com", tok)
	if entry := ts.SharePointToken("host-my.sharepoint.com"); entry == nil {
		t.Fatal("host lookup must be case-insensitive")
	}
	if ts.SharePointToken("other-my.sharepoint.com") != nil {
		t.Error("unknown host must miss")
	}
	if err := Save(state, ts); err != nil {
		t.Fatal(err)
	}
	got, _ := Load(state)
	if got.SharePointToken("HOST-MY.SHAREPOINT.COM") == nil {
		t.Error("round-trip must keep the sharepoint map")
	}
}
