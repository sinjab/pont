package main

// E2EE companion-device loader tests. The reuse path is the live one
// (device 47, registered Oct 2026): it must leave the client with its
// device attached, or PrepareE2EEClient fails with "called without
// device" (live crash Dec 12 2026). The store dir is redirected with
// PONT_META_E2EE_DIR so no real store is touched.

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	waAdv "go.mau.fi/whatsmeow/proto/waAdv"
	waSqlstore "go.mau.fi/whatsmeow/store/sqlstore"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	_ "github.com/mattn/go-sqlite3"
)

// seedDevice writes a saved device plus its ref into a temp dir, mirroring
// what the first registration run persists.
func seedDevice(t *testing.T, dir string, fbid int64) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONT_META_E2EE_DIR", dir)
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "e2ee-store.db")+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	container := waSqlstore.NewWithDB(db, "sqlite3", waLog.Noop)
	if err := container.Upgrade(context.Background()); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	dev := container.NewDevice()
	// Device 47 mirrors the live companion device; the reuse guard
	// requires a nonzero device id.
	dev.ID = &waTypes.JID{User: strconv.FormatInt(fbid, 10), Device: 47, Server: waTypes.MessengerServer}
	// device.Account is a pointer the store derefs on insert; it is nil
	// until RegisterE2EE fills it (the live flow never saves a fresh
	// device before registering). Seed an empty one so the row exists
	// for the reuse-path test.
	// CHECK constraints: details non-empty, account_sig_key 32 bytes, signatures 64.
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte("test-device"),
		AccountSignatureKey: make([]byte, 32),
		AccountSignature:    make([]byte, 64),
		DeviceSignature:     make([]byte, 64),
	}
	if err := dev.Save(context.Background()); err != nil {
		t.Fatalf("save device: %v", err)
	}
	ref, err := json.Marshal(e2eeDeviceRef{FBID: fbid, DeviceID: dev.ID.Device})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("saved device id: %s (device=%d)", dev.ID.String(), dev.ID.Device)
	if err := os.WriteFile(filepath.Join(dir, "e2ee-device.json"), ref, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestClient() *messagix.Client {
	return messagix.NewClient(&cookies.Cookies{Platform: types.Messenger}, zerolog.Nop(), &messagix.Config{})
}

func TestReusedDeviceIsAttachedToTheClient(t *testing.T) {
	dir := t.TempDir()
	const fbid = int64(531953108)
	seedDevice(t, dir, fbid)

	client := newTestClient()
	if _, err := loadOrCreateE2EEDevice(context.Background(), zerolog.Nop(), client, fbid); err != nil {
		t.Fatalf("loadOrCreateE2EEDevice: %v", err)
	}
	// Oracle: a client whose device was attached prepares cleanly; a
	// detached one returns "PrepareE2EEClient called without device".
	if _, err := client.PrepareE2EEClient(); err != nil {
		t.Fatalf("PrepareE2EEClient after reuse: %v (the reuse path did not attach the device)", err)
	}
}

func TestPathOverridesKeepTheDefaultHome(t *testing.T) {
	if got := e2eeStorePath(); filepath.Base(got) != "e2ee-store.db" {
		t.Fatalf("store base name: %q", got)
	}
	t.Setenv("PONT_META_E2EE_DIR", "/tmp/x")
	if got := e2eeStorePath(); got != "/tmp/x/e2ee-store.db" {
		t.Fatalf("override store: %q", got)
	}
	if got := e2eeRefPath(); got != "/tmp/x/e2ee-device.json" {
		t.Fatalf("override ref: %q", got)
	}
}

// The waiter classifies the async verdict: 415 names the dead-device remedy.
func TestConnectFailure415NamesTheReregisterRemedy(t *testing.T) {
	// classification is asserted through the error text the helper emits
	// for a 415 ConnectFailure (unit-level: the helper maps the event to
	// its typed error; live verification ran Dec 12 2026).
	got := classifyConnectFailure(events.ConnectFailureNotFound)
	want := "companion device not found on server (415) — re-run e2ee-prepare --re-register"
	if got == nil || got.Error() != want {
		t.Fatalf("classifyConnectFailure(415) = %v, want %q", got, want)
	}
	if classifyConnectFailure(events.ConnectFailureCATExpired) == nil {
		t.Fatal("other codes must also produce an error")
	}
}

// The send-id mask mirrors mautrix-meta handlematrix.go: the raw epoch otid
// carries 5 random platform bits the server rejects (consult 2A65E297).
func TestMakeWAMessageIDMasksPlatformBits(t *testing.T) {
	const bits = int64(0x1f << 17)
	otid := int64(0x1234567890abcdef)
	got := makeWAMessageID(otid)
	want := strconv.FormatInt(otid&^bits, 10)
	if got != want {
		t.Fatalf("makeWAMessageID(%#x) = %s, want %s", otid, got, want)
	}
	if v, _ := strconv.ParseInt(got, 10, 64); v&bits != 0 {
		t.Fatalf("platform bits not cleared: %#x", v&bits)
	}
}

// The target resolver accepts a numeric peer FBID and refuses garbage; a
// thread key passed by mistake is caught DOWNSTREAM by the zero-device
// preflight (consult 6D1AD4B6/4650CA97: 1:1 target = peer FBID, and a
// non-person id yields GetUserDevices == 0 → NOT-SENT).
func TestResolveE2EETarget(t *testing.T) {
	if _, err := resolveE2EETarget("not-a-number"); err == nil {
		t.Fatal("garbage must fail closed")
	}
	if _, err := resolveE2EETarget(""); err == nil {
		t.Fatal("empty must fail closed")
	}
	if v, err := resolveE2EETarget("835635026049357"); err != nil || v != 835635026049357 {
		t.Fatalf("a numeric peer FBID must resolve: %v %v", v, err)
	}
}
