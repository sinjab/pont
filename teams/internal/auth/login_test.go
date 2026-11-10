// login_test.go — r2 fix-round auth tests: JS expression builders,
// JWT expiry law, account-change clearing, atomic-save permissions.
package auth

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// W2.9/W2.10: the JS snippets must be syntactically invocable — the
// expression is ALWAYS `<function>(<arg>)` with the script body
// untouched (a string-replace of the parameter name produced
// `function scanOneDrive(1794300000)` = SyntaxError).
func TestJSExpressionBuilders(t *testing.T) {
	// scanOneDriveExpr: function + called with a bare integer.
	expr := scanOneDriveExpr(1794300000)
	if !strings.HasPrefix(expr, "(function scanOneDrive(now) {") {
		t.Errorf("scanOneDriveJS must keep its parameter name: %.60s", expr)
	}
	if !strings.HasSuffix(scanOneDriveJS, "})") {
		t.Errorf("the SCRIPT must end with the function's closing paren: …%.20s", scanOneDriveJS)
	}
	if !strings.HasSuffix(expr, "(1794300000)") {
		t.Errorf("scanOneDriveExpr must invoke with the timestamp: …%.30s", expr)
	}
	// The parameter name must NOT be replaced anywhere.
	if strings.Contains(expr, "function scanOneDrive(1") {
		t.Errorf("parameter name was digit-replaced: %.60s", expr)
	}

	// msal/wait/region: invoked with a JSON string argument.
	scan := msalScanExpr("ic3.teams.office.com")
	if !strings.HasPrefix(scan, "(function findMsalToken(aud) {") {
		t.Errorf("msalScanJS form: %.60s", scan)
	}
	if !strings.HasSuffix(scan, `("ic3.teams.office.com")`) {
		t.Errorf("msalScanExpr must invoke with the quoted audience: …%.40s", scan)
	}
	probe := waitForTokenExpr("ic3.teams.office.com")
	if !strings.HasSuffix(probe, `("ic3.teams.office.com")`) {
		t.Errorf("waitForTokenExpr must invoke: …%.40s", probe)
	}
	region := regionScanExpr("DISCOVER-REGION-GTM")
	if !strings.HasSuffix(region, `("DISCOVER-REGION-GTM")`) {
		t.Errorf("regionScanExpr must invoke: …%.40s", region)
	}

	// Balanced parentheses (a syntax-error proxy).
	for name, e := range map[string]string{
		"scanOneDrive": expr, "msalScan": scan, "wait": probe, "region": region,
	} {
		if balance(e) != 0 {
			t.Errorf("%s expression has unbalanced parens", name)
		}
	}

	// W2.10: the harvest scripts guard their JSON.parse calls (the
	// region script's second parse nests INSIDE its single try).
	for _, e := range []string{msalScanJS, waitForTokenJS, regionScanJS, scanOneDriveJS} {
		if !strings.Contains(e, "try {") || !strings.Contains(e, "catch") {
			t.Errorf("script lacks a JSON.parse guard")
		}
	}
	if !strings.Contains(msalScanJS, "exp > best.exp") {
		t.Error("msalScanJS must select the LATEST expiry among matches")
	}
	if !strings.Contains(waitForTokenJS, "> nowSec + 60") {
		t.Error("readiness probe must require a non-expired entry")
	}
}

func balance(s string) int {
	depth := 0
	inStr := false
	esc := false
	for _, r := range s {
		switch {
		case esc:
			esc = false
		case r == '\\':
			esc = true
		case r == '\'':
			inStr = !inStr
		case inStr:
		case r == '(':
			depth++
		case r == ')':
			depth--
		}
	}
	return depth
}

// W2.11: JWTExpiry NEVER fabricates a future expiry — unreadable or
// exp<=0 yields 0 (instantly-expired verdict downstream).
func TestJWTExpiryNeverFabricates(t *testing.T) {
	if got := JWTExpiry("not-a-jwt"); got != 0 {
		t.Errorf("garbage token must give 0, got %d", got)
	}
	tok := syntheticJWT(map[string]interface{}{"exp": float64(-5)})
	if got := JWTExpiry(tok); got != 0 {
		t.Errorf("exp<=0 must give 0, got %d", got)
	}
	tokNoExp := syntheticJWT(map[string]interface{}{"oid": "x"})
	if got := JWTExpiry(tokNoExp); got != 0 {
		t.Errorf("missing exp must give 0, got %d", got)
	}
	// Valid exp passes through.
	want := time.Now().Add(time.Hour).Unix()
	tokExp := syntheticJWT(map[string]interface{}{"exp": float64(want)})
	if got := JWTExpiry(tokExp); got != want {
		t.Errorf("valid exp = %d, want %d", got, want)
	}
	// RawURLEncoding: unpadded base64url decodes.
	if _, err := JWTClaims(tokExp); err != nil {
		t.Errorf("unpadded base64url JWT must decode: %v", err)
	}
}

// W2.17: an ACCOUNT CHANGE (ic3 identity swap) clears the previous
// identity's dependent credentials.
func TestApplyHarvestLawsAccountChangeClearsDependents(t *testing.T) {
	now := time.Now()
	future := json.RawMessage(`"` + jsonInt64(now.Add(2*time.Hour).Unix()) + `"`)
	oldIC3 := syntheticJWT(map[string]interface{}{"oid": "11111111-1111-1111-1111-111111111111"})
	newIC3 := syntheticJWT(map[string]interface{}{"oid": "22222222-2222-2222-2222-222222222222"})
	existing := &TokenStore{
		IC3:      &TokenEntry{Secret: oldIC3, ExpiresOn: future},
		Search:   &TokenEntry{Secret: "old-search", ExpiresOn: future},
		Presence: &TokenEntry{Secret: "old-presence", ExpiresOn: future},
		SharePoint: map[string]*TokenEntry{
			"tenant-my.sharepoint.com": {Secret: "old-sp", ExpiresOn: future},
		},
		Region: "amer",
	}
	harvest := &TokenStore{
		IC3:    &TokenEntry{Secret: newIC3, ExpiresOn: future},
		Region: "emea",
	}
	merged, err := ApplyHarvestLaws(existing, harvest, now)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Search != nil || merged.Presence != nil || merged.SharePoint != nil {
		t.Errorf("account change must clear dependent credentials: %+v", merged)
	}
	if merged.Region != "emea" {
		t.Errorf("region must update on success: %q", merged.Region)
	}

	// SAME identity: dependents preserved.
	same := &TokenStore{IC3: &TokenEntry{Secret: oldIC3, ExpiresOn: future}}
	merged2, err := ApplyHarvestLaws(existing, same, now)
	if err != nil {
		t.Fatal(err)
	}
	if merged2.Search == nil || merged2.SharePoint == nil {
		t.Error("same identity must keep dependents")
	}
}

// W2.12: a region-detection miss leaves Region EMPTY — the stored
// value is never clobbered with a default.
func TestApplyHarvestLawsRegionMissKeepsStored(t *testing.T) {
	now := time.Now()
	future := json.RawMessage(`"` + jsonInt64(now.Add(2*time.Hour).Unix()) + `"`)
	ic3 := syntheticJWT(map[string]interface{}{"oid": "11111111-1111-1111-1111-111111111111"})
	existing := &TokenStore{
		IC3:    &TokenEntry{Secret: syntheticJWT(map[string]interface{}{"oid": "11111111-1111-1111-1111-111111111111"}), ExpiresOn: future},
		Region: "emea",
	}
	harvest := &TokenStore{IC3: &TokenEntry{Secret: ic3, ExpiresOn: future}} // no region
	merged, err := ApplyHarvestLaws(existing, harvest, now)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Region != "emea" {
		t.Errorf("a detection miss must keep the stored region, got %q", merged.Region)
	}
	if merged.RegionOrDefault() != "emea" {
		t.Error("RegionOrDefault still resolves")
	}
	if (&TokenStore{}).RegionOrDefault() != "amer" {
		t.Error("empty region defaults to amer at READ time only")
	}
}

// W2.17: every save enforces 0600 even over a pre-existing wider mode.
func TestSaveEnforcesPermissionsAtomically(t *testing.T) {
	state := testState(t)
	if err := os.MkdirAll(state.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Pre-existing world-readable tokens file.
	if err := os.WriteFile(state.TokenPath(), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(state, &TokenStore{Region: "amer"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(state.TokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("perms = %v, want 0600 forced on every save", info.Mode().Perm())
	}
	// No temp litter left behind.
	entries, _ := os.ReadDir(state.Dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tokens-") {
			t.Errorf("temp file leaked: %s", e.Name())
		}
	}
}

// W2.17: Update is a locked read-merge-write — the callback's mutation
// lands and survives a concurrent token in the store.
func TestUpdateMergesLocked(t *testing.T) {
	state := testState(t)
	future := json.RawMessage(`"2000000000"`)
	if err := Save(state, &TokenStore{
		IC3: &TokenEntry{Secret: "ic3-secret", ExpiresOn: future},
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := Update(state, func(ts *TokenStore) {
		ts.SetSharePointToken("tenant-my.sharepoint.com", "sp-secret")
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.IC3 == nil || updated.IC3.Secret != "ic3-secret" {
		t.Error("update must preserve existing entries")
	}
	if updated.SharePointToken("tenant-my.sharepoint.com") == nil {
		t.Error("update must apply the mutation")
	}
}

func jsonInt64(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
