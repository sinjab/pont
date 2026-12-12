package whatsapp

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waHistorySync "go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/sinjab/pont/internal/store"
)

// Client wraps a WhatsApp client with store integration.
type Client struct {
	WA           *whatsmeow.Client
	Store        *store.DB
	Logger       *slog.Logger
	BaseDir      string
	SyncComplete chan struct{} // Signals when history sync is complete

	// Test seams (same pattern as cdp's spawnDirect/spawnOpen): nil in
	// production. Tests inject them so ForwardMessage/SendText run their
	// real call sites without a live WhatsApp connection (consult 3/3,
	// Dec 2 2026: no test previously reached ForwardMessage itself).
	sendMessage   func(ctx context.Context, jid types.JID, msg *waE2E.Message) (whatsmeow.SendResponse, error)
	isConnectedFn func() bool
	// getGroupInfoFn is the group-metadata seam the display-name chain
	// consults for @g.us addresses (a live round trip in production).
	getGroupInfoFn func(ctx context.Context, jid types.JID) (*types.GroupInfo, error)

	// whois seams: nil in production -> the real whatsmeow call. Tests arm
	// them so `whois --online` runs its real call sites with no network.
	isOnWhatsAppFn       func(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	getUserInfoFn        func(ctx context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error)
	getBusinessProfileFn func(ctx context.Context, jid types.JID) (*types.BusinessProfile, error)
	getProfilePictureFn  func(ctx context.Context, jid types.JID, preview bool) (*types.ProfilePictureInfo, error)
	downloadFn           func(ctx context.Context, url string) ([]byte, error)

	pairResult        chan error    // Set when pairing succeeds (nil) or fails; drained by WaitForPairCompletion
	postPairConnected chan struct{} // Sticky: set on every events.Connected; gates the post-pair reconnect
	paired            atomic.Bool   // True once PairSuccess has fired

	// handleEvent is the whatsmeow event handler (connection.go); kept so
	// a test can dispatch an event through the real handler.
	handleEvent func(evt interface{})
	// skipChatNameBackfill is set for a lookup-only connection
	// (DisableChatNameBackfill): the history-sync handlers then do not run
	// backfillChatNames.
	skipChatNameBackfill atomic.Bool

	syncCompleteMu    sync.Mutex
	syncCompleteTimer *time.Timer
	backfillMu        sync.Mutex
	pendingBackfill   *pendingBackfillRequest
}

// New creates a new WhatsApp client.
func New(db *store.DB, baseDir string, verbose bool, logger *slog.Logger) (*Client, error) {
	if baseDir == "" {
		return nil, fmt.Errorf("baseDir is required")
	}

	// Configure logging level based on verbose flag
	// Default to Error to suppress whatsmeow warnings (e.g., encryption warnings for multi-device)
	zerologLevel := zerolog.ErrorLevel
	if verbose {
		zerologLevel = zerolog.InfoLevel
	}
	// WHATSAPP_LOG_LEVEL=debug overrides (wire-level diagnosis: outgoing
	// nodes, token attachment, server acks).
	if lvl := os.Getenv("WHATSAPP_LOG_LEVEL"); lvl != "" {
		if parsed, err := zerolog.ParseLevel(lvl); err == nil {
			zerologLevel = parsed
		}
	}

	waZerolog := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).
		Level(zerologLevel).
		With().
		Timestamp().
		Str("module", "wa").
		Logger()

	dbZerolog := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).
		Level(zerologLevel).
		With().
		Timestamp().
		Str("module", "wa-db").
		Logger()

	waLogger := waLog.Zerolog(waZerolog)
	dbLog := waLog.Zerolog(dbZerolog)

	if logger == nil {
		logger = slog.Default()
	}

	if err := os.MkdirAll(baseDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create store dir: %w", err)
	}

	// A previous pairing holder killed mid-attempt can leave a never-paired
	// device row (empty jid) behind; GetFirstDevice would then hand back that
	// half-written store and poison the next login (fork issue #1). Sweep it
	// best-effort before opening the container.
	sweepStalePairingRow(filepath.Join(baseDir, "session.db"), logger)

	waDBURI := fmt.Sprintf("file:%s/session.db?_foreign_keys=on", baseDir)
	container, err := sqlstore.New(context.Background(), "sqlite3", waDBURI, dbLog)
	if err != nil {
		return nil, fmt.Errorf("failed to open session db: %w", err)
	}

	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		if err == sql.ErrNoRows {
			deviceStore = container.NewDevice()
		} else {
			return nil, fmt.Errorf("failed to get device: %w", err)
		}
	}

	client := whatsmeow.NewClient(deviceStore, waLogger)
	if client == nil {
		return nil, fmt.Errorf("failed to create client")
	}

	c := &Client{
		WA:                client,
		Store:             db,
		Logger:            logger,
		BaseDir:           baseDir,
		SyncComplete:      make(chan struct{}, 1),
		pairResult:        make(chan error, 1),
		postPairConnected: make(chan struct{}, 1),
	}
	c.registerHandlers()

	return c, nil
}

// sweepStalePairingRow removes a never-paired device row (empty jid) left
// behind when a pairing holder is killed mid-attempt: such a row makes
// GetFirstDevice return a half-written store instead of a fresh device,
// breaking the next login. Best-effort — a missing file or table is normal
// (fresh stores have no session.db yet) and not an error.
func sweepStalePairingRow(path string, logger *slog.Logger) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	db, err := sql.Open("sqlite3", "file:"+path+"?_foreign_keys=on")
	if err != nil {
		return
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Warn("failed to close sweep db handle", "error", err)
		}
	}()
	res, err := db.Exec(`DELETE FROM whatsmeow_device WHERE jid = ''`)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		logger.Warn("swept stale never-paired device row from session db", "rows", n)
	}
}

// DisableChatNameBackfill turns off the pass that rewrites unnamed chat
// labels after a history sync (backfillChatNames). For a connection that is
// only a lookup (`whois --online`): what the server pushes while it is
// connected is still ingested, but the store's chat rows are not rewritten.
// Call it before connecting.
func (c *Client) DisableChatNameBackfill() {
	c.skipChatNameBackfill.Store(true)
}

// ChatNameBackfillDisabled reports whether DisableChatNameBackfill was set on
// this client.
func (c *Client) ChatNameBackfillDisabled() bool {
	return c.skipChatNameBackfill.Load()
}

// IsAuthenticated returns true if there's a stored session.
func (c *Client) IsAuthenticated() bool {
	return c.WA.Store.ID != nil
}

// IsConnected returns true if connected to WhatsApp.
func (c *Client) IsConnected() bool {
	return c.WA.IsConnected()
}

// IsLoggedIn returns true if logged in to WhatsApp.
func (c *Client) IsLoggedIn() bool {
	return c.WA.IsLoggedIn()
}

// GetDeviceID returns the device ID if authenticated.
func (c *Client) GetDeviceID() (user string, device uint16) {
	if c.WA.Store.ID == nil {
		return "", 0
	}
	return c.WA.Store.ID.User, c.WA.Store.ID.Device
}

// Disconnect disconnects from WhatsApp.
func (c *Client) Disconnect() {
	c.syncCompleteMu.Lock()
	if c.syncCompleteTimer != nil {
		c.syncCompleteTimer.Stop()
		c.syncCompleteTimer = nil
	}
	c.syncCompleteMu.Unlock()

	if c.WA != nil && c.WA.IsConnected() {
		c.WA.Disconnect()
	}
}

// Logout logs out and clears the session.
func (c *Client) Logout() error {
	if c.WA == nil {
		return nil
	}

	if c.WA.IsConnected() {
		if err := c.WA.Logout(context.Background()); err != nil {
			return fmt.Errorf("logout failed: %w", err)
		}
	}

	return nil
}

// getChatName picks the label stored for a chat row. A name from the
// contact store (address book or verified business) outranks whatever the
// row already holds — a stored name can only be staler. Otherwise a stored
// name that is a real name is kept as is. A row whose label is empty or
// merely digits (what the old resolver wrote for unknown chats) is treated
// as unnamed and worked down the chain: the synced conversation name
// (history sync carries it; the live path has none), then the chain for the
// chat's own address — for a 1:1 thread that is the peer, for a group its
// live metadata. The last resort is the JID's user part: a chat row always
// has some label, but digits are never offered as a NAME by the resolvers.
func (c *Client) getChatName(chatJID string, conv *waHistorySync.Conversation) string {
	var existing sql.NullString
	_ = c.Store.Messages.QueryRow("SELECT name FROM chats WHERE jid = ?", chatJID).Scan(&existing)
	stored := existing.String
	if isName(stored) {
		if name, source := c.resolveName(parseJIDOrEmpty(chatJID), ""); source == NameSourceContact || source == NameSourceBusiness {
			return name
		}
		return stored
	}
	if conv != nil {
		if name := firstNonEmpty(namedOrEmpty(conv.GetName()), namedOrEmpty(conv.GetDisplayName())); name != "" {
			return name
		}
	}
	if name, _ := c.resolveName(parseJIDOrEmpty(chatJID), ""); name != "" {
		return name
	}
	// The user part is everything before the last "@". An address without
	// one has no server to cut and must not panic: the whole string is
	// its user part.
	if i := strings.LastIndex(chatJID, "@"); i >= 0 {
		return chatJID[:i]
	}
	return chatJID
}

// namedOrEmpty returns s when it is a real name, else "".
func namedOrEmpty(s string) string {
	if isName(s) {
		return s
	}
	return ""
}

// parseJIDOrEmpty parses a JID string, yielding the empty JID on failure.
func parseJIDOrEmpty(jid string) types.JID {
	parsed, err := parseJID(jid)
	if err != nil {
		return types.EmptyJID
	}
	return parsed
}

// resolveSenderName resolves a message sender to a display name through the
// chain in resolveName: address-book name on either address of the pair,
// push name, business name. Empty when nothing real is known — the caller
// then shows the JID; the digits are never returned as a name.
func (c *Client) resolveSenderName(sender string, senderJID types.JID, pushName string) string {
	if senderJID.IsEmpty() {
		parsed, err := parseJID(sender)
		if err != nil {
			return ""
		}
		senderJID = parsed
	}
	name, _ := c.resolveName(senderJID.ToNonAD(), pushName)
	return name
}

// resolvePreferredName tries to resolve a human-friendly name for a JID
// string. Empty when none is known — never the bare digits.
func (c *Client) resolvePreferredName(jid string) string {
	parsedJID, err := parseJID(jid)
	if err != nil {
		return ""
	}
	name, _ := c.resolveName(parsedJID, "")
	return name
}
