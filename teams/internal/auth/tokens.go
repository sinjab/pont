// Package auth implements the token store (shape-mirrored from the
// teams-cli fork's ~/.teams-cli/tokens.json), expiry laws, JWT claim
// reads, and the CDP-based harvest/refresh lanes.
package auth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

// TokenEntry is one token audience: {"secret": "<jwt>", "expires_on":
// "<epoch-seconds>"}. expires_on arrives as a STRING from the MSAL
// harvest and as a NUMBER when derived from a JWT — both are accepted.
type TokenEntry struct {
	Secret    string          `json:"secret"`
	ExpiresOn json.RawMessage `json:"expires_on,omitempty"`
}

// ExpiresAt resolves the entry's expiry to epoch seconds (0 when
// unreadable — treated as expired by callers who check).
func (t *TokenEntry) ExpiresAt() int64 {
	if t == nil || len(t.ExpiresOn) == 0 {
		return 0
	}
	var s string
	if err := json.Unmarshal(t.ExpiresOn, &s); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return n
		}
		return 0
	}
	var n int64
	if err := json.Unmarshal(t.ExpiresOn, &n); err == nil {
		return n
	}
	return 0
}

// ExpiredAt reports whether the entry is expired at the given time
// (fork auth.ts isExpired: now-seconds > expires_on).
func (t *TokenEntry) ExpiredAt(now time.Time) bool {
	return now.Unix() > t.ExpiresAt()
}

// Expired reports whether the entry is expired relative to the wall
// clock.
func (t *TokenEntry) Expired() bool { return t.ExpiredAt(time.Now()) }

// TokenStore mirrors the fork's tokens.json document:
// {"ic3":{...},"search":{...},"presence":{...},"region":"amer",
//
//	"sharepoint":{"<host>":{...}}}.
type TokenStore struct {
	IC3        *TokenEntry            `json:"ic3,omitempty"`
	Search     *TokenEntry            `json:"search,omitempty"`
	Presence   *TokenEntry            `json:"presence,omitempty"`
	Region     string                 `json:"region,omitempty"`
	SharePoint map[string]*TokenEntry `json:"sharepoint,omitempty"`
}

// Load reads the token store; nil when the file is absent.
func Load(state *config.State) (*TokenStore, error) {
	raw, err := os.ReadFile(state.TokenPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ts TokenStore
	if err := json.Unmarshal(raw, &ts); err != nil {
		return nil, fmt.Errorf("tokens.json: %w", err)
	}
	return &ts, nil
}

// storeMu serializes read-merge-write cycles inside this process.
var storeMu sync.Mutex

// Save writes the store ATOMICALLY: a temp file in the same directory,
// chmod 0600 on EVERY save (a pre-existing wider mode never survives),
// then rename over the target — an interrupted write can never
// truncate authentication state.
func Save(state *config.State, ts *TokenStore) error {
	if err := os.MkdirAll(state.Dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(ts, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(state.Dir, ".tokens-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return withFileLock(state, func() error {
		return os.Rename(tmpName, state.TokenPath())
	})
}

// Update runs a locked read-merge-write cycle: the callback mutates a
// freshly loaded store (concurrently refreshed tokens are never
// clobbered by a stale copy captured before a long browser window).
func Update(state *config.State, fn func(*TokenStore)) (*TokenStore, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	ts, err := Load(state)
	if err != nil {
		return nil, err
	}
	if ts == nil {
		ts = &TokenStore{}
	}
	fn(ts)
	if err := Save(state, ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// lockFileExclude is the advisory inter-process lock for token writes
// (flock on a lockfile next to tokens.json).
func withFileLock(state *config.State, fn func() error) error {
	lockPath := state.TokenPath() + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fn() // locking is best-effort
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err == nil {
		defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	}
	return fn()
}

// SetSharePointToken caches a host-scoped token (JWT-derived expiry).
func (ts *TokenStore) SetSharePointToken(host, secret string) {
	if ts.SharePoint == nil {
		ts.SharePoint = map[string]*TokenEntry{}
	}
	ts.SharePoint[strings.ToLower(host)] = &TokenEntry{
		Secret:    secret,
		ExpiresOn: jsonNumber(JWTExpiry(secret)),
	}
}

func jsonNumber(n int64) json.RawMessage {
	return json.RawMessage(strconv.FormatInt(n, 10))
}

// SharePointToken returns a live cached token for the host, if any.
func (ts *TokenStore) SharePointToken(host string) *TokenEntry {
	if ts == nil || ts.SharePoint == nil {
		return nil
	}
	return ts.SharePoint[strings.ToLower(host)]
}

// JWTClaims decodes a JWT's payload claims (no verification — the
// server owns that; we read sub/oid/tid/exp for routing). MSAL JWTs
// are unpadded base64url.
func JWTClaims(secret string) (map[string]interface{}, error) {
	parts := strings.Split(secret, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("not a JWT")
	}
	payload := parts[1]
	if m := len(payload) % 4; m != 0 {
		payload += strings.Repeat("=", 4-m)
	}
	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	var claims map[string]interface{}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// JWTExpiry reads the `exp` claim as epoch seconds. Returns 0 on any
// parse failure or exp <= 0 — it NEVER fabricates a future expiry (a
// fabricated "now+1h" would defeat the never-save-expired law for
// corrupt tokens; 0 reads as instantly expired, which is the safe
// verdict for an unreadable token).
func JWTExpiry(secret string) int64 {
	claims, err := JWTClaims(secret)
	if err != nil {
		return 0
	}
	if exp, ok := claims["exp"].(float64); ok && exp > 0 {
		return int64(exp)
	}
	return 0
}

// MyMRI derives the authenticated user's MRI from the ic3 token's oid
// claim: "8:orgid:<oid>" (fork auth.ts getMyMri).
func (ts *TokenStore) MyMRI() string {
	if ts == nil || ts.IC3 == nil {
		return ""
	}
	claims, err := JWTClaims(ts.IC3.Secret)
	if err != nil {
		return ""
	}
	oid, _ := claims["oid"].(string)
	if oid == "" {
		return ""
	}
	return "8:orgid:" + oid
}

// RegionOrDefault returns the store's region, defaulting to "amer"
// (fork auth.ts getRegion). The stored Region itself stays EMPTY when
// detection missed — no silent clobber of a previously-detected value.
func (ts *TokenStore) RegionOrDefault() string {
	if ts == nil || ts.Region == "" {
		return config.DefaultRegion
	}
	return ts.Region
}

// field is a named accessor for token entries.
func (ts *TokenStore) entry(name string) *TokenEntry {
	switch name {
	case "ic3":
		return ts.IC3
	case "search":
		return ts.Search
	case "presence":
		return ts.Presence
	}
	return nil
}

// Get returns a live (unexpired) token for a store key, or nil. The
// caller decides whether to attempt a refresh on nil.
func (ts *TokenStore) Get(name string, now time.Time) (string, bool) {
	if ts == nil {
		return "", false
	}
	e := ts.entry(name)
	if e == nil || e.Secret == "" || e.ExpiredAt(now) {
		return "", false
	}
	return e.Secret, true
}

// GetEntry returns a copy of the raw entry for a key (nil-safe).
func (ts *TokenStore) GetEntry(name string) *TokenEntry {
	if ts == nil {
		return nil
	}
	return ts.entry(name)
}

// GetRegion returns the stored region ("" when unset — nil-safe).
func (ts *TokenStore) GetRegion() string {
	if ts == nil {
		return ""
	}
	return ts.Region
}

// GetSharePointCopy returns a shallow copy of the sharepoint map
// (nil-safe).
func (ts *TokenStore) GetSharePointCopy() map[string]*TokenEntry {
	if ts == nil || ts.SharePoint == nil {
		return nil
	}
	out := make(map[string]*TokenEntry, len(ts.SharePoint))
	for k, v := range ts.SharePoint {
		out[k] = v
	}
	return out
}

// Logout removes tokens AND the browser profile — destructive: the
// profile's saved login goes with it, so a later silent login TIMES OUT
// and needs a real interactive sign-in (proven Nov 9 2026). Callers
// must print the warning first.
func Logout(state *config.State) error {
	if err := os.Remove(state.TokenPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.RemoveAll(state.BrowserProfilePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// MoveTokensAside implements the mv-aside recovery recipe: when the
// harvest keeps re-saving an EXPIRED token, the stale tokens.json must
// be moved aside (never deleted — the profile state is the problem, not
// the file) before a clean headed re-harvest.
func MoveTokensAside(state *config.State) (string, error) {
	src := state.TokenPath()
	if _, err := os.Stat(src); err != nil {
		return "", err
	}
	aside := filepath.Join(state.Dir,
		fmt.Sprintf("tokens-expired-%s.json", time.Now().Format("2006-01-02")))
	if err := os.Rename(src, aside); err != nil {
		return "", err
	}
	return aside, nil
}
