// onedrive_scan.go — rung 3 of the OneDrive token ladder: load Teams in
// the CLI's own browser profile and look for an MSAL access token
// scoped to a <tenant>-my.sharepoint.com host (port of the fork's
// scanProfileForOneDrive onto raw CDP).
package auth

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/cdp"
	"github.com/sinjab/pont/teams/internal/config"
)

// scanOneDriveJS is an UNMODIFIED function expression; the caller
// appends "(<unix-seconds>)" to invoke it (never string-replace inside
// the script — rewriting the parameter name produced
// `function scanOneDrive(1794300000)` = SyntaxError). It polls
// localStorage for a OneDrive-scoped MSAL token: any accesstoken entry
// naming a *-my.sharepoint.com host. Returns the usable secret+host
// when found, and the host whenever any key names one (an
// expired/encrypted entry still identifies the tenant's host).
// JSON.parse guarded.
const scanOneDriveJS = `(function scanOneDrive(now) {
	let hit = null, seen = null;
	for (let k = 0; k < localStorage.length; k++) {
		const key = localStorage.key(k);
		if (key === null) continue;
		const lk = key.toLowerCase();
		const m = lk.match(/([a-z0-9-]+-my\.sharepoint\.com)/);
		if (!m) continue;
		seen = seen || m[1];
		if (hit || !lk.includes('accesstoken')) continue;
		try {
			const v = JSON.parse(localStorage.getItem(key) || '');
			const secret = v.secret || v.accessToken;
			const exp = Number(v.expiresOn || v.expires_on || 0);
			if (typeof secret === 'string' && secret && (!exp || exp > now + 60)) {
				hit = { secret: secret, host: m[1] };
			}
		} catch (e) { /* encrypted or non-JSON entry */ }
	}
	return { hit: hit, seen: seen };
})`

// scanOneDriveExpr builds the invoked expression with the timestamp.
func scanOneDriveExpr(nowSec int64) string {
	return scanOneDriveJS + "(" + strconv.FormatInt(nowSec, 10) + ")"
}

// ScanProfileForOneDrive drives the profile (headless unless headed)
// through Teams looking for a OneDrive token. Returns (host, token);
// host may be non-empty with an empty token when the tenant is known
// but no live token exists (the intercept rung then uses the host).
// Best-effort: returns ("", "") on any browser failure.
func ScanProfileForOneDrive(ctx context.Context, state *config.State, port int, headed bool) (host, token string) {
	launched, err := cdp.EnsureChrome(ctx, port, state.BrowserProfilePath(), !headed)
	if err != nil {
		return "", ""
	}
	if launched {
		defer cdp.KillChrome(port, state.BrowserProfilePath())
	}
	conn, relaunched, err := cdp.AttachWithRecovery(ctx, port, state.BrowserProfilePath(), !headed)
	if err != nil {
		return "", ""
	}
	if relaunched && !launched {
		defer cdp.KillChrome(port, state.BrowserProfilePath())
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Navigate(ctx, config.TeamsURL); err != nil {
		return "", ""
	}
	// OneDrive tokens are acquired lazily after boot — poll a while.
	for i := 0; i < 15; i++ {
		time.Sleep(1 * time.Second)
		v, err := conn.Evaluate(ctx, scanOneDriveExpr(time.Now().Unix()))
		if err != nil || v == nil {
			continue
		}
		var out struct {
			Hit *struct {
				Secret string `json:"secret"`
				Host   string `json:"host"`
			} `json:"hit"`
			Seen string `json:"seen"`
		}
		if json.Unmarshal(v, &out) != nil {
			continue
		}
		if out.Hit != nil && out.Hit.Secret != "" {
			return out.Hit.Host, out.Hit.Secret
		}
		if out.Seen != "" {
			host = out.Seen
		}
	}
	if host != "" {
		return host, ""
	}
	// The OneDrive launcher redirects to the personal site — use the
	// redirect to discover the host.
	_ = conn.Navigate(ctx, "https://portal.office.com/onedrive")
	time.Sleep(8 * time.Second)
	if u, err := conn.EvaluateString(ctx, "location.host"); err == nil && strings.Contains(u, "-my.sharepoint.com") {
		return strings.ToLower(u), ""
	}
	return "", ""
}
