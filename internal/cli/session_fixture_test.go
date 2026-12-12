package cli

// A paired — but NEVER connected — session store for the identity tests:
// contacts and the LID map seeded through whatsmeow's own APIs into a
// session.db under t.TempDir(), plus a pont message store with traffic for
// each identity. Every identity is synthetic (reserved NANP 555-0100
// numbers, fake LIDs). The operator's real stores are never touched.

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	waAdv "go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"

	pontstore "github.com/sinjab/pont/internal/store"
)

const (
	fxOwnUser   = "12025550101" // +1 202 555 0101 — reserved for fiction
	fxPeerUser  = "12025550102"
	fxShopUser  = "12025550103"
	fxLocalUser = "12025550104"
	fxPeerLID   = "987600000202"
	fxSoloLID   = "987600000201"
	fxLocalLID  = "987600000203"
	fxDupLID    = "987600000204" // a second LID claiming the peer's phone
	fxGroupJID  = "120363000000000002@g.us"

	fxPeerPN    = fxPeerUser + "@s.whatsapp.net"
	fxShopPN    = fxShopUser + "@s.whatsapp.net"
	fxLocalPN   = fxLocalUser + "@s.whatsapp.net"
	fxPeerLIDJ  = fxPeerLID + "@lid"
	fxSoloLIDJ  = fxSoloLID + "@lid"
	fxLocalLIDJ = fxLocalLID + "@lid"
	fxDupLIDJ   = fxDupLID + "@lid"

	fxSoloRedacted = "+1∙∙∙∙∙∙∙∙01"
)

func fxTime(t *testing.T, s string) time.Time {
	t.Helper()
	tv, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("fixture time %q: %v", s, err)
	}
	return tv
}

// forbidNetwork pins every proxy variable to a closed loopback port. A
// command that unexpectedly connects then fails fast ON THIS MACHINE instead
// of reaching WhatsApp: whatsmeow dials its websocket through an http.Client
// cloned from http.DefaultTransport, which honours these variables. The
// operator's store is never involved, and neither is the network.
func forbidNetwork(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"} {
		t.Setenv(k, "http://127.0.0.1:9")
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
}

// resetAllCommandFlags returns every bound flag variable to its default and
// forgets Changed, so in-process runs stay independent (process-per-command
// semantics; cobra binds flags to package globals once at init). Slice flags
// (e.g. watch --jid StringArray, DefValue "[]") are cleared via Replace(nil)
// instead of Set("[]"), which would append the literal "[]".
func resetAllCommandFlags() {
	resetOne := func(f *pflag.Flag) {
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			_ = sv.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	var reset func(*cobra.Command)
	reset = func(cmd *cobra.Command) {
		cmd.Flags().VisitAll(resetOne)
		cmd.PersistentFlags().VisitAll(resetOne)
		for _, child := range cmd.Commands() {
			reset(child)
		}
	}
	reset(rootCmd)
}

// runAtDir executes the root command in-process against the given data dir
// (the network tripwire armed), returning captured stdout and the command
// error with the production exit-code mapping.
func runAtDir(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	forbidNetwork(t)
	resetFlagGlobals()
	resetAllCommandFlags()
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	oldOut := os.Stdout
	os.Stdout = w
	SetStoreDir(dir)
	rootCmd.SetArgs(args)
	cmdErr := Execute()
	_ = w.Close()
	os.Stdout = oldOut
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read stdout: %v", readErr)
	}
	return string(out), cmdErr
}

// seedPairedSession writes a session.db with a paired device and a populated
// contact store + LID map. The device is saved (so whatsmeow keys its stores
// by the device JID) and never connected.
func seedPairedSession(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	// sqlite creates the file, never the directory.
	if err := os.MkdirAll(filepath.Join(dir, "store"), 0o700); err != nil {
		t.Fatalf("create store dir: %v", err)
	}
	container, err := sqlstore.New(ctx, "sqlite3", "file:"+filepath.Join(dir, "store", "session.db")+"?_foreign_keys=on", nil)
	if err != nil {
		t.Fatalf("open session store: %v", err)
	}
	defer func() { _ = container.Close() }()

	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	dev.ID = &types.JID{User: fxOwnUser, Server: types.DefaultUserServer}
	// PutDevice reads the ADV fields directly, and the device table requires
	// them non-NULL with fixed lengths — zero bytes satisfy the shape.
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{0x01},
		AccountSignatureKey: make([]byte, 32),
		AccountSignature:    make([]byte, 64),
		DeviceSignature:     make([]byte, 64),
	}
	if err := dev.Save(ctx); err != nil {
		t.Fatalf("save device: %v", err)
	}

	// whatsmeow's PutContactName takes (firstName, fullName).
	peerPN, shopPN, localPN := types.NewJID(fxPeerUser, types.DefaultUserServer), types.NewJID(fxShopUser, types.DefaultUserServer), types.NewJID(fxLocalUser, types.DefaultUserServer)
	peerLID, soloLID := types.NewJID(fxPeerLID, types.HiddenUserServer), types.NewJID(fxSoloLID, types.HiddenUserServer)
	contacts := dev.Contacts
	for _, step := range []struct {
		name string
		fn   func() error
	}{
		{"peer address-book name (phone side)", func() error { return contacts.PutContactName(ctx, peerPN, "Peer", "Fixture Peer") }},
		{"shop address-book + business name", func() error {
			if err := contacts.PutContactName(ctx, shopPN, "Shop", "Fixture Shop"); err != nil {
				return err
			}
			_, _, err := contacts.PutBusinessName(ctx, shopPN, "Fixture Shop")
			return err
		}},
		{"local-pair address-book name (phone side only)", func() error {
			return contacts.PutContactName(ctx, localPN, "Local", "Fixture Local")
		}},
		{"peer push name (LID side)", func() error {
			_, _, err := contacts.PutPushName(ctx, peerLID, "Peer Push")
			return err
		}},
		{"solo push name + redacted phone (LID side)", func() error {
			if _, _, err := contacts.PutPushName(ctx, soloLID, "Solo Push"); err != nil {
				return err
			}
			return contacts.PutManyRedactedPhones(ctx, []store.RedactedPhoneEntry{{JID: soloLID, RedactedPhone: fxSoloRedacted}})
		}},
		{"peer pair in the whatsmeow LID map", func() error { return dev.LIDs.PutLIDMapping(ctx, peerLID, peerPN) }},
	} {
		if err := step.fn(); err != nil {
			t.Fatalf("seed %s: %v", step.name, err)
		}
	}
}

// buildIdentityFixture returns a data dir holding the paired session store
// and a pont message store with traffic for the peer, the solo LID and the
// pair pont knows on its own.
func buildIdentityFixture(t *testing.T) string {
	t.Helper()
	forbidNetwork(t)
	dir := t.TempDir()
	seedPairedSession(t, dir)

	db, err := pontstore.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}
	defer db.CloseQuietly()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Messages.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec %q: %v", q, err)
		}
	}

	exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?, 'Fixture Group', ?)`, fxGroupJID, fxTime(t, "2026-12-12T09:05:00Z"))
	for _, jid := range []string{fxPeerLIDJ, fxSoloLIDJ, fxLocalPN} {
		exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?, NULL, ?)`, jid, fxTime(t, "2026-12-12T09:00:00Z"))
	}
	// pont's own pairs (bare LID user -> bare phone user), the form the
	// group-info and reply lanes write. fxDupLID is a stale second claim
	// on the peer's phone.
	for _, pair := range [][2]string{{fxPeerLID, fxPeerUser}, {fxLocalLID, fxLocalUser}, {fxDupLID, fxPeerUser}} {
		exec(`INSERT INTO lid_mappings (lid, phone, name, updated_at) VALUES (?, ?, NULL, ?)`, pair[0], pair[1], fxTime(t, "2026-12-01T00:00:00Z"))
	}

	type row struct {
		id, chat, sender, senderJID, content, ts string
		fromMe                                   bool
	}
	for _, r := range []row{
		{"G1", fxGroupJID, fxPeerLID, fxPeerLIDJ, "from peer in group", "2026-12-12T09:05:00Z", false},
		{"G2", fxGroupJID, fxSoloLID, fxSoloLIDJ, "from solo in group", "2026-12-12T09:04:00Z", false},
		{"D1", fxPeerLIDJ, fxPeerLID, fxPeerLIDJ, "peer dm 3", "2026-12-12T09:03:00Z", false},
		{"D2", fxPeerLIDJ, fxOwnUser, fxOwnUser + "@s.whatsapp.net", "my reply", "2026-12-12T09:02:00Z", true},
		{"D3", fxPeerLIDJ, fxPeerLID, fxPeerLIDJ, "peer dm 1", "2026-12-12T09:01:00Z", false},
		{"S1", fxSoloLIDJ, fxSoloLID, fxSoloLIDJ, "solo dm", "2026-12-12T09:00:00Z", false},
		{"L1", fxLocalPN, fxLocalUser, fxLocalPN, "local dm", "2026-12-12T08:59:00Z", false},
	} {
		exec(`INSERT INTO messages (id, chat_jid, sender, sender_jid, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.chat, r.sender, r.senderJID, r.content, fxTime(t, r.ts), r.fromMe)
	}
	return dir
}
