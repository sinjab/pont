// login.go — the CDP token-harvest lanes: interactive login, silent
// refresh, and SharePoint token interception. All browser work rides a
// REAL Google Chrome via raw CDP (no Playwright).
package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sinjab/pont/teams/internal/cdp"
	"github.com/sinjab/pont/teams/internal/config"
)

// msalScanJS is the in-page MSAL v2 localStorage scan (port of the
// fork's findMsalToken): msal.2|{oid}|{authority}|accesstoken|{clientId}|
// {tid}|{scopes}| keys, audience matched as URL prefix of a scope.
// HARDENED vs the fork: every JSON.parse is guarded (a corrupt
// localStorage entry must never abort the whole scan), and among
// matching accesstoken entries the one with the LATEST expiry
// (> now + 60s) wins — a stale retained entry must not shadow a fresh
// one.
const msalScanJS = `(function findMsalToken(aud) {
	const prefix = 'https://' + aud.toLowerCase() + '/';
	const nowSec = Math.floor(Date.now() / 1000);
	let best = null;
	for (let i = 0; i < localStorage.length; i++) {
		const key = localStorage.key(i);
		if (key === null) continue;
		const parts = key.split('|');
		if ((parts[3] || '').toLowerCase() !== 'accesstoken') continue;
		const scopes = (parts[6] || '').split(' ');
		if (!scopes.some((s) => s.toLowerCase().startsWith(prefix))) continue;
		try {
			const data = JSON.parse(localStorage.getItem(key));
			if (!data || typeof data.secret !== 'string' || !data.secret) continue;
			const exp = Number(data.expiresOn || 0);
			if (!(exp > nowSec + 60)) continue; // expired/near-expiry entries lose
			if (!best || exp > best.exp) best = { secret: data.secret, expires_on: String(data.expiresOn), exp: exp };
		} catch (e) { /* corrupt entry — skip */ }
	}
	return best;
})`

// regionScanJS scans localStorage for the DISCOVER-REGION-GTM key and
// extracts the AMS region out of its GTM payload (fork login()).
// JSON.parse guarded.
const regionScanJS = `(function findRegion(pattern) {
	for (let i = 0; i < localStorage.length; i++) {
		const key = localStorage.key(i);
		if (key === null || key.indexOf(pattern) === -1) continue;
		try {
			const data = JSON.parse(localStorage.getItem(key));
			const gtm = typeof data.item === 'string' ? JSON.parse(data.item) : data.item;
			const ams = (gtm && gtm.ams) || '';
			const match = ams.match(/https:\/\/([a-z]+)-prod/);
			return match ? match[1] : null;
		} catch (e) { /* skip */ }
	}
	return null;
})`

// waitForTokenJS is the boolean readiness probe: TRUE only when a
// matching accesstoken entry exists that is NOT expired (stale profiles
// must not pass the "login completed" wait).
const waitForTokenJS = `(function hasLiveMsalToken(aud) {
	const prefix = 'https://' + aud.toLowerCase() + '/';
	const nowSec = Math.floor(Date.now() / 1000);
	for (let i = 0; i < localStorage.length; i++) {
		const key = localStorage.key(i);
		if (key === null) continue;
		const parts = key.split('|');
		if ((parts[3] || '').toLowerCase() !== 'accesstoken') continue;
		const scopes = (parts[6] || '').split(' ');
		if (!scopes.some((s) => s.toLowerCase().startsWith(prefix))) continue;
		try {
			const data = JSON.parse(localStorage.getItem(key));
			if (!data || !data.secret) continue;
			if (Number(data.expiresOn || 0) > nowSec + 60) return true;
		} catch (e) { /* skip */ }
	}
	return false;
})`

// msalScanExpr builds the invoked scan expression for an audience.
func msalScanExpr(audience string) string {
	return msalScanJS + "(" + jsString(audience) + ")"
}

// waitForTokenExpr builds the invoked readiness probe.
func waitForTokenExpr(audience string) string {
	return waitForTokenJS + "(" + jsString(audience) + ")"
}

// regionScanExpr builds the invoked region probe.
func regionScanExpr(pattern string) string {
	return regionScanJS + "(" + jsString(pattern) + ")"
}

func jsString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// HarvestedEntry is one audience's harvested token.
type HarvestedEntry struct {
	Secret    string
	ExpiresOn string
}

// CDPHarvester drives a real Chrome over raw CDP to harvest tokens from
// a logged-in profile.
type CDPHarvester struct {
	State     *config.State
	Port      int
	Headed    bool // false = --headless=new (silent lane)
	KillAfter bool
}

// Harvest launches (or attaches to) the Chrome on the state's browser
// profile, waits for a LIVE ic3 token, then extracts every configured
// audience + the region. It never writes the store — the caller applies
// the expiry laws before saving.
func (h *CDPHarvester) Harvest(ctx context.Context, waitTimeout time.Duration) (*TokenStore, error) {
	// Attach-first ownership: never launch (nor later kill) a browser
	// somebody else already owns on this port (e.g. a headed login).
	launched, err := cdp.EnsureChrome(ctx, h.Port, h.State.BrowserProfilePath(), !h.Headed)
	if err != nil {
		return nil, err
	}
	if launched && h.KillAfter {
		defer cdp.KillChrome(h.Port, h.State.BrowserProfilePath())
	}

	// Stale-holder recovery (receipt Nov 12 2026): a page-less Chrome
	// corpse holding the port is replaced by a fresh launch of OURS;
	// a foreign holder fails with its PID + cmdline.
	conn, relaunched, err := cdp.AttachWithRecovery(ctx, h.Port, h.State.BrowserProfilePath(), !h.Headed)
	if err != nil {
		return nil, err
	}
	if relaunched && !launched && h.KillAfter {
		// We own the recovery replacement too.
		defer cdp.KillChrome(h.Port, h.State.BrowserProfilePath())
	}
	defer func() { _ = conn.Close() }()

	if err := conn.Navigate(ctx, config.TeamsURL); err != nil {
		return nil, fmt.Errorf("navigate: %w", err)
	}

	// Poll for a LIVE ic3 audience token (login completion signal).
	ic3Aud := config.TokenAudiences["ic3"]
	deadline := time.Now().Add(waitTimeout)
	for {
		found := false
		if v, err := conn.Evaluate(ctx, waitForTokenExpr(ic3Aud)); err == nil && v != nil {
			_ = json.Unmarshal(v, &found)
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf(
				"login timed out after %s — if a window is open, sign in and click "+
					"\"Stay signed in?\" = Yes, then re-run", waitTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	// Give lazy audiences (search/presence) a beat, then extract.
	time.Sleep(8 * time.Second)

	store := &TokenStore{}
	for name, audience := range config.TokenAudiences {
		v, err := conn.Evaluate(ctx, msalScanExpr(audience))
		if err != nil || v == nil {
			continue
		}
		var entry struct {
			Secret    string `json:"secret"`
			ExpiresOn string `json:"expires_on"`
		}
		if json.Unmarshal(v, &entry) != nil || entry.Secret == "" {
			continue
		}
		e := &TokenEntry{Secret: entry.Secret, ExpiresOn: json.RawMessage(quoteJSON(entry.ExpiresOn))}
		switch name {
		case "ic3":
			store.IC3 = e
		case "search":
			store.Search = e
		case "presence":
			store.Presence = e
		}
	}

	// Region detection — a MISS leaves Region empty (the default is
	// applied only at read time; a flaky detection must never clobber
	// a previously stored region).
	if v, err := conn.Evaluate(ctx, regionScanExpr(config.RegionKeyPattern)); err == nil && v != nil {
		var region string
		if json.Unmarshal(v, &region) == nil && region != "" {
			store.Region = region
		}
	}
	return store, nil
}

func quoteJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// ApplyHarvestLaws merges a harvest into the existing store while
// enforcing the expired-harvest law: a harvest whose ic3 token is
// ALREADY expired must never be saved (silent stale-profile harvest —
// proven 2026-10-28). An ACCOUNT CHANGE (ic3 identity swap, by the oid
// claim) clears the previous identity's dependent credentials
// (search/presence/SharePoint) — one identity's chat token must never
// ride another identity's search/upload credentials.
func ApplyHarvestLaws(existing, harvested *TokenStore, now time.Time) (*TokenStore, error) {
	if harvested == nil || harvested.IC3 == nil || harvested.IC3.Secret == "" {
		return nil, fmt.Errorf("no tokens captured — did you click Yes on \"Stay signed in?\"")
	}
	if harvested.IC3.ExpiredAt(now) {
		return nil, fmt.Errorf(
			"harvest returned an EXPIRED ic3 token (expires_on %d <= now %d) — "+
				"stale profile state; refusing to save. Recovery: move the tokens "+
				"file aside and re-run login with --headed for a clean interactive harvest",
			harvested.IC3.ExpiresAt(), now.Unix())
	}

	// Build a FRESH store (the inputs are never mutated — callers may
	// reuse them).
	merged := &TokenStore{
		IC3:        existing.GetEntry("ic3"),
		Search:     existing.GetEntry("search"),
		Presence:   existing.GetEntry("presence"),
		Region:     existing.GetRegion(),
		SharePoint: existing.GetSharePointCopy(),
	}
	// Account-change check BEFORE merging.
	if newOID := mrifromSecret(harvested.IC3.Secret); newOID != "" {
		if oldOID := mrifromStore(existing); oldOID != "" && oldOID != newOID {
			merged.Search = nil
			merged.Presence = nil
			merged.SharePoint = nil
		}
	}
	merged.IC3 = harvested.IC3
	// Merge only unexpired secondary tokens — never regress to stale ones.
	if harvested.Search != nil && !harvested.Search.ExpiredAt(now) {
		merged.Search = harvested.Search
	}
	if harvested.Presence != nil && !harvested.Presence.ExpiredAt(now) {
		merged.Presence = harvested.Presence
	}
	// Region: only overwrite when detection actually SUCCEEDED (an
	// empty harvest region must not clobber a stored one).
	if harvested.Region != "" {
		merged.Region = harvested.Region
	}
	return merged, nil
}

func mrifromStore(ts *TokenStore) string {
	if ts == nil {
		return ""
	}
	return oidFromSecret(ts.IC3.Secret)
}

func mrifromSecret(secret string) string {
	return oidFromSecret(secret)
}

func oidFromSecret(secret string) string {
	claims, err := JWTClaims(secret)
	if err != nil {
		return ""
	}
	oid, _ := claims["oid"].(string)
	return oid
}

// refreshCooldown bounds silent-refresh attempts: after a failure, the
// next attempt waits (a `watch` loop with an expired token must not
// relaunch a headless Chrome on every tick).
var (
	refreshCooldownMu  sync.Mutex
	lastRefreshFailure time.Time
	refreshCooldown    = 60 * time.Second
)

func cooldownActive(now time.Time) bool {
	refreshCooldownMu.Lock()
	defer refreshCooldownMu.Unlock()
	return now.Sub(lastRefreshFailure) < refreshCooldown
}

func markRefreshFailure(now time.Time) {
	refreshCooldownMu.Lock()
	defer refreshCooldownMu.Unlock()
	lastRefreshFailure = now
}

func clearRefreshFailure() {
	refreshCooldownMu.Lock()
	defer refreshCooldownMu.Unlock()
	lastRefreshFailure = time.Time{}
}

// TryRefresh silently re-harvests via the headless CDP lane; returns
// the refreshed store (saved) or nil when the profile has no live
// session. Mirrors the fork's tryRefresh, with a failure cooldown.
func TryRefresh(ctx context.Context, state *config.State, port int, existing *TokenStore) (*TokenStore, error) {
	now := time.Now()
	if cooldownActive(now) {
		return nil, fmt.Errorf("silent refresh cooling down after a recent failure (wait up to %s)", refreshCooldown)
	}
	h := &CDPHarvester{State: state, Port: port, Headed: false, KillAfter: true}
	harvested, err := h.Harvest(ctx, 40*time.Second)
	if err != nil {
		markRefreshFailure(time.Now())
		return nil, err
	}
	merged, err := ApplyHarvestLaws(existing, harvested, time.Now())
	if err != nil {
		markRefreshFailure(time.Now())
		return nil, err
	}
	if err := Save(state, merged); err != nil {
		return nil, err
	}
	clearRefreshFailure()
	return merged, nil
}

// TokenOrRefresh resolves a live token for a store key, attempting one
// silent refresh when the cached entry is expired (fork getToken).
func TokenOrRefresh(ctx context.Context, state *config.State, port int, name string) (string, error) {
	ts, err := Load(state)
	if err != nil {
		return "", err
	}
	if tok, ok := ts.Get(name, time.Now()); ok {
		return tok, nil
	}
	refreshed, err := TryRefresh(ctx, state, port, ts)
	if err != nil {
		return "", fmt.Errorf("no valid %s token (refresh failed: %v). Run `teamsctl login`", name, err)
	}
	if tok, ok := refreshed.Get(name, time.Now()); ok {
		return tok, nil
	}
	return "", fmt.Errorf("no valid %s token found. Run `teamsctl login` to authenticate", name)
}

// AcquireSharePointToken drives the browser profile to a SharePoint
// host and intercepts a Bearer token off an /_api/ request (the SPA
// holds tokens in memory only). hostRoot bootstraps the SSO session;
// warmupURL is the fallback navigation.
func AcquireSharePointToken(ctx context.Context, state *config.State, port int, host, warmupURL string) (string, error) {
	launched, err := cdp.EnsureChrome(ctx, port, state.BrowserProfilePath(), true)
	if err != nil {
		return "", err
	}
	if launched {
		defer cdp.KillChrome(port, state.BrowserProfilePath())
	}

	conn, relaunched, err := cdp.AttachWithRecovery(ctx, port, state.BrowserProfilePath(), true)
	if err != nil {
		return "", err
	}
	if relaunched && !launched {
		defer cdp.KillChrome(port, state.BrowserProfilePath())
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.Call(ctx, "Network.enable", map[string]interface{}{}); err != nil {
		return "", err
	}

	wantHost := strings.ToLower(host)
	// captured: token result; done: closes exactly once when the token
	// lands (the warmup goroutine observes done, never the token — the
	// race where warmup steals the captured value is gone).
	captured := make(chan string, 1)
	done := make(chan struct{})
	var doneOnce sync.Once
	finish := func(tok string) {
		if tok != "" {
			select {
			case captured <- tok:
			default:
			}
		}
		doneOnce.Do(func() { close(done) })
	}
	go func() {
		for ev := range conn.Events() {
			if ev.Method != "Network.requestWillBeSent" {
				continue
			}
			var p struct {
				Request struct {
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
				} `json:"request"`
			}
			if json.Unmarshal(ev.Params, &p) != nil {
				continue
			}
			if !strings.Contains(strings.ToLower(p.Request.URL), "/_api/") {
				continue
			}
			u := strings.ToLower(p.Request.URL)
			if !strings.Contains(u, "//"+wantHost+"/") && !strings.Contains(u, "."+wantHost+"/") {
				continue
			}
			auth := p.Request.Headers["Authorization"]
			if auth == "" {
				auth = p.Request.Headers["authorization"]
			}
			if tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer")); len(tok) > 100 {
				finish(tok)
				return
			}
		}
	}()

	// Bootstrap at the host root (SSO redirect); warm up via the
	// fallback URL if nothing lands shortly.
	_ = conn.Navigate(ctx, "https://"+host+"/")
	go func() {
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = conn.Navigate(ctx, warmupURL)
		}
	}()

	select {
	case tok := <-captured:
		return tok, nil
	case <-time.After(45 * time.Second):
		return "", fmt.Errorf("no SharePoint token intercepted for %s — open the resource once in Teams, then retry (or re-run login)", host)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// SharePointTokenOrAcquire returns a live SharePoint token for a host,
// intercepting one when missing/expired (fork getSharepointToken).
// Saves through the locked update path.
func SharePointTokenOrAcquire(ctx context.Context, state *config.State, port int, host, warmupURL string) (string, error) {
	ts, err := Load(state)
	if err != nil {
		return "", err
	}
	if e := ts.SharePointToken(host); e != nil && !e.Expired() {
		return e.Secret, nil
	}
	tok, err := AcquireSharePointToken(ctx, state, port, host, warmupURL)
	if err != nil {
		return "", err
	}
	if _, err := Update(state, func(st *TokenStore) {
		st.SetSharePointToken(host, tok)
	}); err != nil {
		return "", err
	}
	return tok, nil
}
