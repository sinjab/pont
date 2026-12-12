package cli

// `whois --online` is a lookup that connects. It used to go through
// WithConnection, which also runs the 24h auto-sync — and a connection
// runs the history-sync handlers, one of which rewrites chat labels. These
// run the real command path with the socket-opening handshake swapped for
// a no-op: no network, everything around it for real.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pontstore "github.com/sinjab/pont/internal/store"
	"github.com/sinjab/pont/internal/whatsapp"
)

// runCapturing is runMessagesCmd with stderr kept.
func runCapturing(t *testing.T, dir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	forbidNetwork(t)
	resetFlagGlobals()
	resetAllCommandFlags()
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})

	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	rErr, wErr, _ := os.Pipe()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = wOut, wErr

	SetStoreDir(dir)
	rootCmd.SetArgs(args)
	cmdErr := Execute()

	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	outBytes, _ := io.ReadAll(rOut)
	errBytes, _ := io.ReadAll(rErr)
	return string(outBytes), string(errBytes), cmdErr
}

// stubConnectHandshake replaces the socket-opening handshake with a no-op
// that counts its calls and records whether chat-name backfill was disabled
// before connecting.
func stubConnectHandshake(t *testing.T) (calls *int, backfillDisabled *bool) {
	t.Helper()
	n := 0
	disabled := false
	old := connectHandshake
	t.Cleanup(func() { connectHandshake = old })
	connectHandshake = func(client *whatsapp.Client) error {
		n++
		disabled = client.ChatNameBackfillDisabled()
		return nil
	}
	return &n, &disabled
}

// lastSyncTimeIsRecorded reports whether a run stamped the auto-sync clock.
func lastSyncTimeIsRecorded(t *testing.T, dir string) bool {
	t.Helper()
	db, err := pontstore.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}
	defer db.CloseQuietly()
	var value string
	err = db.Messages.QueryRow(`SELECT value FROM metadata WHERE key = 'last_sync_time'`).Scan(&value)
	if err == nil {
		return true
	}
	if !strings.Contains(err.Error(), "no rows") {
		t.Fatalf("read last_sync_time: %v", err)
	}
	return false
}

// TestWhoisOnlineConnectsWithoutAutoSync: the fixture is paired and has
// NEVER synced, so the 24h auto-sync would fire on an ordinary connected
// command. `whois --online` must connect (once) and look the number up,
// without starting a sync.
func TestWhoisOnlineConnectsWithoutAutoSync(t *testing.T) {
	dir := buildIdentityFixture(t)
	calls, backfillDisabled := stubConnectHandshake(t)

	_, stderr, err := runCapturing(t, dir, "whois", fxPeerPN, "--online", "--timeout", "1s")
	// With no socket the lookup itself stops at the network layer.
	if err == nil || !strings.Contains(fmt.Sprint(err), "registration check failed") {
		t.Fatalf("--online with no socket: err = %v, want the lookup's own failure", err)
	}
	if *calls != 1 {
		t.Errorf("connection handshake ran %d times, want exactly once", *calls)
	}
	if !*backfillDisabled {
		t.Errorf("--online connected without disabling chat-name backfill first")
	}
	if strings.Contains(stderr, "Auto-syncing") || strings.Contains(stderr, "Sync timeout") || strings.Contains(stderr, "Sync complete") {
		t.Errorf("--online started a sync:\n%s", stderr)
	}
	if lastSyncTimeIsRecorded(t, dir) {
		t.Errorf("--online stamped last_sync_time: it ran (or timed out) an auto-sync")
	}
}

// TestWhoisHelpStatesExactlyWhatOnlineWrites: the help says what --online
// writes (both pont's and whatsmeow's own side effects) and what it does not
// run, in so many words.
func TestWhoisHelpStatesExactlyWhatOnlineWrites(t *testing.T) {
	out, err := runAtDir(t, t.TempDir(), "whois", "--help")
	if err != nil {
		t.Fatalf("whois --help: %v", err)
	}
	for _, want := range []string{
		"it starts no sync",               // no 24h auto-sync
		"no chat-name backfill",           // and no label rewrite
		"lid_mappings",                    // pont's ID map...
		"session.db",                      // ...and whatsmeow's
		"not registered",                  // when GetUserInfo is skipped
		"unconditionally",                 // whatsmeow writes LID mappings unconditionally
		"business names",                  // whatsmeow updateBusinessName writes to contacts
		"privacy-token",                   // whatsmeow privacy-token handling / pruning
		"ingested into the message store", // what a connected command cannot help doing
	} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Errorf("whois --help does not say %q:\n%s", want, out)
		}
	}
}
