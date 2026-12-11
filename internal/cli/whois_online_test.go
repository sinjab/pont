package cli

// `pont whois --online` — the online calls live behind a seam (the
// statusSender pattern), so the wiring is tested without a session or a
// socket; the real calls are exercised by internal/whatsapp's own seams.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sinjab/pont/internal/whatsapp"
)

type fakeWhoIsLookup struct {
	result   *whatsapp.WhoIsResult
	err      error
	calls    int
	gotQuery string
	gotOpts  whatsapp.WhoIsOptions
	online   *bool
}

func (f *fakeWhoIsLookup) WhoIs(_ context.Context, query string, opts whatsapp.WhoIsOptions) (*whatsapp.WhoIsResult, error) {
	f.calls++
	f.gotQuery, f.gotOpts = query, opts
	return f.result, f.err
}

func stubWhoIsLookup(t *testing.T, fake *fakeWhoIsLookup) {
	t.Helper()
	old := withWhoIsLookup
	t.Cleanup(func() { withWhoIsLookup = old })
	withWhoIsLookup = func(online bool, fn func(whoisLooker) error) error {
		fake.online = &online
		return fn(fake)
	}
}

func TestWhoisPassesQueryAndFlagsToTheClient(t *testing.T) {
	yes := true
	fake := &fakeWhoIsLookup{result: &whatsapp.WhoIsResult{
		Query: fxPeerPN, JID: fxPeerPN, PhoneNumber: fxPeerUser, Name: "Fixture Peer",
		OnWhatsApp: &yes, VerifiedName: "Peer Shop", AvatarPath: "/tmp/peer.jpg",
	}}
	stubWhoIsLookup(t, fake)

	out, err := runAtDir(t, t.TempDir(), "whois", fxPeerPN)
	if err != nil {
		t.Fatalf("whois: %v", err)
	}
	if fake.gotQuery != fxPeerPN || fake.gotOpts.Online || fake.gotOpts.SaveAvatarDir != "" {
		t.Fatalf("offline default: query=%q opts=%+v", fake.gotQuery, fake.gotOpts)
	}
	if fake.online == nil || *fake.online {
		t.Fatal("the default whois must not open a connection")
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("not JSON: %q (%v)", out, err)
	}
	if report["on_whatsapp"] != true || report["verified_name"] != "Peer Shop" || report["avatar_path"] != "/tmp/peer.jpg" {
		t.Fatalf("online fields not rendered: %s", out)
	}

	avatarDir := t.TempDir()
	if _, err := runAtDir(t, t.TempDir(), "whois", fxPeerPN, "--online", "--save-avatar", avatarDir); err != nil {
		t.Fatalf("whois --online: %v", err)
	}
	if !fake.gotOpts.Online || fake.gotOpts.SaveAvatarDir != avatarDir {
		t.Fatalf("--online --save-avatar: opts=%+v", fake.gotOpts)
	}
	if fake.online == nil || !*fake.online {
		t.Fatal("--online must open the connection")
	}
}

func TestWhoisFailurePrintsNoReport(t *testing.T) {
	cause := errors.New("server closed the connection")
	for _, fake := range []*fakeWhoIsLookup{
		{err: cause},
		{},
		{result: &whatsapp.WhoIsResult{Query: "x"}},
	} {
		stubWhoIsLookup(t, fake)
		out, err := runAtDir(t, t.TempDir(), "whois", fxPeerPN)
		if got := ExitCode(err); got != 1 {
			t.Errorf("exit = %d, want 1 (error: %v)", got, err)
		}
		if out != "" {
			t.Errorf("failure printed a report: %q", out)
		}
		if fake.err != nil && !errors.Is(err, fake.err) {
			t.Errorf("underlying error lost: %v", err)
		}
	}
}

// TestWhoisOnlineUnauthenticatedStoreFailsBeforeConnecting: without a
// paired session, --online stops at the auth check — no dial.
func TestWhoisOnlineUnauthenticatedStoreFailsBeforeConnecting(t *testing.T) {
	out, err := runAtDir(t, t.TempDir(), "whois", fxPeerPN, "--online")
	if ExitCode(err) != 1 || err == nil || !strings.Contains(err.Error(), "not authenticated") {
		t.Errorf("stdout=%q error=%v exit=%d, want the unauthenticated exit 1", out, err, ExitCode(err))
	}
	if out != "" {
		t.Errorf("unauthenticated run printed a report: %q", out)
	}
}

// TestWhoisHelpDocumentsTheIDMapWrite: the online mode's side effect is
// stated where the user reads about it.
func TestWhoisHelpDocumentsTheIDMapWrite(t *testing.T) {
	out, err := runAtDir(t, t.TempDir(), "whois", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ID map") || !strings.Contains(out, "Offline by default") {
		t.Errorf("help must state the default and the ID-map write:\n%s", out)
	}
}
