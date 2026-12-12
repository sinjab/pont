// metactl — P1 read-only Messenger CLI for pont-meta (threads + full
// conversation reads + cookie write-back).
//
// License: AGPL-3.0-or-later — see ../LICENSE. This binary links
// go.mau.fi/mautrix-meta (AGPL-3.0, mautrix-meta developers); the
// combined work is distributed under AGPL-3.0.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/instameow/slidetypes"
	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/store"
	waSqlstore "go.mau.fi/whatsmeow/store/sqlstore"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const usage = `usage:
  metactl threads     <cookies.json> [collect-sec, default 20]
  metactl messages    <cookies.json> <thread_key> [collect-sec, default 12]
  metactl ig-threads  <ig-cookies.json>
  metactl ig-messages <ig-cookies.json> <thread_key-or-igid>
  metactl send         <cookies.json> <thread_key> <text>  # one shot, no retry
  metactl e2ee-send    <cookies.json> <peer-fbid> <text>  # E2EE 1:1 send to the PEER's FBID (companion device)
  metactl search       <cookies.json> <query>  # read-only user search (fbid + name) for e2ee-send
  metactl e2ee-prepare <cookies.json> [--re-register]  # verify E2EE companion device (waits for server auth); --re-register replaces a dead device
  metactl watch        <cookies.json>  # JSONL live events until Ctrl-C`

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	verb, cookiePath := os.Args[1], os.Args[2]
	collect := 20 * time.Second
	threadKey := int64(0)

	switch verb {
	case "threads":
		if len(os.Args) > 3 {
			collect = parseDur(os.Args[3])
		}
	case "messages":
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		threadKey = mustInt(os.Args[3])
		if len(os.Args) > 4 {
			collect = parseDur(os.Args[4])
		}
	case "ig-threads":
		igThreads(cookiePath)
		return
	case "ig-messages":
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		igMessages(cookiePath, os.Args[3])
		return
	case "send":
		if len(os.Args) < 5 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		threadKey = mustInt(os.Args[3])
		sendText(cookiePath, threadKey, os.Args[4])
		return
	case "e2ee-send":
		if len(os.Args) < 5 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		peer, rerr := resolveE2EETarget(os.Args[3])
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "NOT-SENT:", rerr)
			os.Exit(1)
		}
		sendE2EEText(cookiePath, peer, os.Args[4])
		return
	case "search":
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		searchUsers(cookiePath, os.Args[3])
		return
	case "e2ee-prepare":
		e2eePrepare(cookiePath, len(os.Args) > 3 && os.Args[3] == "--re-register")
		return
	case "watch":
		watch(cookiePath)
		return
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)

	ck := loadCookies(log, cookiePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := messagix.NewClient(ck, log, &messagix.Config{})

	var (
		mu        sync.Mutex
		threads   = map[int64]*table.LSDeleteThenInsertThread{}
		contacts  = map[int64]string{}
		msgs      = map[string]*table.LSDeleteThenInsertMessage{}
		connected = make(chan struct{})
		connOnce  sync.Once
	)

	client.SetEventHandler(func(_ context.Context, evt any) {
		switch e := evt.(type) {
		case *table.LSTable:
			mu.Lock()
			for _, t := range e.LSDeleteThenInsertThread {
				threads[t.ThreadKey] = t
			}
			for _, c := range e.LSDeleteThenInsertContact {
				contacts[c.Id] = c.Name
			}
			for _, m := range e.LSDeleteThenInsertMessage {
				msgs[m.MessageId] = &table.LSDeleteThenInsertMessage{
					Text: m.Text, ThreadKey: m.ThreadKey, TimestampMs: m.TimestampMs,
					MessageId: m.MessageId, SenderId: m.SenderId, SendStatus: m.SendStatus,
				}
			}
			for _, m := range e.LSInsertMessage {
				msgs[m.MessageId] = &table.LSDeleteThenInsertMessage{
					Text: m.Text, ThreadKey: m.ThreadKey, TimestampMs: m.TimestampMs,
					MessageId: m.MessageId, SenderId: m.SenderId, SendStatus: m.SendStatus,
				}
			}
			for _, m := range e.LSUpsertMessage {
				msgs[m.MessageId] = &table.LSDeleteThenInsertMessage{
					Text: m.Text, ThreadKey: m.ThreadKey, TimestampMs: m.TimestampMs,
					MessageId: m.MessageId, SenderId: m.SenderId, SendStatus: m.SendStatus,
				}
			}
			mu.Unlock()
			client.PostHandlePublishResponse(e)
		case *messagix.ConnectedEvent:
			connOnce.Do(func() { close(connected) })
			log.Info().Msg("socket connected")
		case *messagix.TransientDisconnectEvent:
			log.Warn().Err(e.Err).Msg("transient disconnect")
		case *messagix.PermanentErrorEvent:
			log.Error().Err(e.Err).Msg("permanent socket error")
		}
	})

	if _, _, err := client.LoadMessagesPage(ctx); err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		log.Fatal().Msgf("connect: %v", err)
	}

	if verb == "messages" {
		select {
		case <-connected:
		case <-time.After(15 * time.Second):
			log.Fatal().Msg("socket never connected")
		case <-ctx.Done():
			log.Fatal().Msg("interrupted")
		}
		// First fetch for a thread = CreateThreadTask (FetchMessagesTask
		// needs a reference message id for pagination — bridge backfill.go).
		var task socket.Task = &socket.CreateThreadTask{ThreadFBID: threadKey, SyncGroup: 1}
		if _, err := client.ExecuteTasks(ctx, task); err != nil {
			log.Fatal().Msgf("CreateThreadTask: %v", err)
		}
		log.Info().Int64("thread", threadKey).Msg("requested thread history")
	}

	select {
	case <-time.After(collect):
	case <-ctx.Done():
	}

	// Cookie write-back: the server rotates cookies during the run; keep the
	// freshest set on disk or the next login rides stale credentials
	// (consult r1 Q3).
	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}

	mu.Lock()
	defer mu.Unlock()

	if verb == "threads" {
		list := make([]*table.LSDeleteThenInsertThread, 0, len(threads))
		e2ee, open := 0, 0
		for _, t := range threads {
			list = append(list, t)
			if t.ThreadType.IsWhatsApp() {
				e2ee++
			} else {
				open++
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].LastActivityTimestampMs > list[j].LastActivityTimestampMs })
		fmt.Fprintf(os.Stderr, "\n=== %d threads — E2EE: %d · open: %d · contacts: %d ===\n", len(list), e2ee, open, len(contacts))
		fmt.Println("thread_key\te2ee\tlast_activity\tname\tsnippet")
		for _, t := range list {
			flag := "open"
			if t.ThreadType.IsWhatsApp() {
				flag = "E2EE"
			}
			name := t.ThreadName
			if name == "" {
				name = contacts[t.ThreadKey] // 1:1: thread key == other participant's fbid
			}
			if name == "" {
				name = "(unknown)"
			}
			fmt.Printf("%d\t%s\t%s\t%s\t%s\n", t.ThreadKey, flag,
				time.UnixMilli(t.LastActivityTimestampMs).Format("2006-01-02 15:04"), name, trim(t.Snippet, 50))
		}
		return
	}

	// messages verb
	var list []*table.LSDeleteThenInsertMessage
	for _, m := range msgs {
		if m.ThreadKey == threadKey {
			list = append(list, m)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].TimestampMs < list[j].TimestampMs })
	fmt.Fprintf(os.Stderr, "\n=== %d messages in thread %d ===\n", len(list), threadKey)
	self := client.GetCookies().GetUserID()
	for _, m := range list {
		sender := contacts[m.SenderId]
		if sender == "" {
			if m.SenderId == self {
				sender = "YOU"
			} else {
				sender = strconv.FormatInt(m.SenderId, 10)
			}
		} else if m.SenderId == self {
			sender = "YOU (" + sender + ")"
		}
		stamp := time.UnixMilli(m.TimestampMs).Format("2006-01-02 15:04")
		fmt.Printf("%s\t%s\t%s\n", stamp, sender, m.Text)
	}
}

// sendText — one-shot text send with optimistic-ID verification.
// Exit codes: 0 = confirmed sent (message id on stdout), 1 = rejected
// by server, 3 = MAYBE sent (write attempted, confirmation lost — do
// NOT blind-retry with a fresh OTID; re-read the thread first).
func sendText(cookiePath string, threadKey int64, text string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	ck := loadCookies(log, cookiePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := messagix.NewClient(ck, log, &messagix.Config{})
	connected := make(chan struct{})
	var connOnce sync.Once
	client.SetEventHandler(func(_ context.Context, evt any) {
		if _, ok := evt.(*table.LSTable); ok {
			// keep sync cursors advancing while we hold the socket
			if tbl, ok2 := evt.(*table.LSTable); ok2 {
				client.PostHandlePublishResponse(tbl)
			}
		}
		if _, ok := evt.(*messagix.ConnectedEvent); ok {
			connOnce.Do(func() { close(connected) })
		}
	})

	if _, _, err := client.LoadMessagesPage(ctx); err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		log.Fatal().Msgf("connect: %v", err)
	}
	select {
	case <-connected:
	case <-time.After(15 * time.Second):
		log.Fatal().Msg("socket never connected")
	case <-ctx.Done():
		log.Fatal().Msg("interrupted")
	}

	if err := client.WaitUntilCanSendMessages(ctx, 15*time.Second); err != nil {
		log.Fatal().Msgf("cannot send yet: %v", err)
	}

	otid := methods.GenerateEpochID()
	task := &socket.SendMessageTask{
		ThreadId:         threadKey,
		Otid:             otid,
		Source:           table.MESSENGER_INBOX_IN_THREAD,
		InitiatingSource: table.FACEBOOK_INBOX,
		SendType:         table.TEXT,
		SyncGroup:        1,
		Text:             text,
	}
	resp, err := client.ExecuteTasks(ctx, task)
	if raw, jerr := json.Marshal(client.GetCookies()); jerr == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}
	if err != nil {
		// The write MAY have landed (bridge maybeSent semantics) — re-read
		// the thread before deciding; never blind-retry.
		fmt.Fprintf(os.Stderr, "MAYBE-SENT: ExecuteTasks failed after write: %v — re-read the thread before retrying\n", err)
		os.Exit(3)
	}
	otidStr := strconv.FormatInt(otid, 10)
	if resp != nil {
		for _, r := range resp.LSReplaceOptimsiticMessage {
			if r.OfflineThreadingId == otidStr {
				fmt.Printf("sent\t%s\t%s\n", r.MessageId, time.Now().Format(time.RFC3339))
				return
			}
		}
		for _, f := range resp.LSMarkOptimisticMessageFailed {
			fmt.Fprintf(os.Stderr, "REJECTED: %s\n", f.Message)
			os.Exit(1)
		}
		for _, f := range resp.LSHandleFailedTask {
			fmt.Fprintf(os.Stderr, "REJECTED: %s\n", f.Message)
			os.Exit(1)
		}
	}
	fmt.Fprintln(os.Stderr, "MAYBE-SENT: no confirmation in response — re-read the thread before retrying")
	os.Exit(3)
}

func igMessages(cookiePath, threadID string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	ck := loadCookies(log, cookiePath)
	ck.Platform = types.Instagram

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := instameow.NewClient(instameow.ClientParams{Cookies: ck, Log: log, DisableTyping: true})
	viewer, _, err := client.LoadIndex(ctx)
	if err != nil {
		log.Fatal().Msgf("LoadIndex: %v", err)
	}
	selfID := ""
	if viewer != nil {
		selfID = viewer.GetUserId()
	}
	// Dual-ID law (consult r1 Q9): GetThread wants the IGID (ShortID),
	// resolved from the thread's fbid key via FetchThreadID.
	igid := threadID
	if fbID, err := strconv.ParseInt(threadID, 10, 64); err == nil {
		ids, err := client.FetchThreadID(ctx, fbID)
		if err != nil {
			log.Fatal().Msgf("FetchThreadID: %v", err)
		}
		igid = ids.ShortID
		log.Info().Str("igid", igid).Str("long", ids.LongID).Msg("resolved IG thread ids")
	}
	resp, err := client.GetThread(ctx, slidetypes.MakeGetThreadInfoRequest(igid))
	if err != nil {
		log.Fatal().Msgf("GetThread: %v", err)
	}
	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}
	ti := resp.ThreadInfo.AsIGDirectThread
	if ti == nil {
		log.Fatal().Msg("thread not found (empty AsIGDirectThread)")
	}
	fmt.Fprintf(os.Stderr, "\n=== %d messages in IG thread %s ===\n", len(ti.SlideMessages.Edges), threadID)
	for _, e := range ti.SlideMessages.Edges {
		m := e.Node
		if m == nil {
			continue
		}
		sender := ""
		if m.Sender != nil {
			sender = m.Sender.Name
			if sender == "" {
				sender = m.Sender.IGID
			}
			if m.Sender.ID == selfID || m.Sender.IGID == selfID {
				sender = "YOU" + iff(sender != "", " ("+sender+")", "")
			}
		}
		text := m.TextBody
		if text == "" {
			text = m.IGDSnippet
		}
		fmt.Printf("%s\t%s\t%s\n", m.TimestampMS.Format("2006-01-02 15:04"), sender, trim(text, 120))
	}
}

func iff(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

// --- E2EE companion device (insurance lane, consult r1 finding 4) ---

func e2eeStorePath() string {
	if d := os.Getenv("PONT_META_E2EE_DIR"); d != "" {
		return filepath.Join(d, "e2ee-store.db")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pont-meta", "e2ee-store.db")
}

type e2eeDeviceRef struct {
	FBID     int64  `json:"fbid"`
	DeviceID uint16 `json:"device_id"`
}

func e2eeRefPath() string {
	if d := os.Getenv("PONT_META_E2EE_DIR"); d != "" {
		return filepath.Join(d, "e2ee-device.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pont-meta", "e2ee-device.json")
}

// loadOrCreateE2EEDevice opens the local whatsmeow device store, reuses the
// saved device (re-registering on every run would pile devices on the
// account — consult r1 risk 4), or creates+registers one on first use.
func loadOrCreateE2EEDevice(ctx context.Context, log zerolog.Logger, client *messagix.Client, fbid int64) (*store.Device, error) {
	dsn := "file:" + e2eeStorePath() + "?_foreign_keys=on"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	container := waSqlstore.NewWithDB(db, "sqlite3", waLog.Zerolog(log))
	if err := container.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("upgrade e2ee store: %w", err)
	}
	var ref e2eeDeviceRef
	refRaw, _ := os.ReadFile(e2eeRefPath())
	_ = json.Unmarshal(refRaw, &ref)

	if ref.FBID == fbid && ref.DeviceID != 0 {
		dev, err := container.GetDevice(ctx, waTypes.JID{User: strconv.FormatInt(fbid, 10), Device: ref.DeviceID, Server: waTypes.MessengerServer})
		if err == nil && dev != nil {
			// The REUSE path must attach the device to the client too —
			// only the fresh-registration path did, so every reuse left
			// c.device nil and PrepareE2EEClient crashed with "called
			// without device" (live Dec 12 2026: device 47 reuse, FTL).
			client.SetDevice(dev)
			log.Info().Uint16("device", ref.DeviceID).Msg("reusing existing E2EE device")
			return dev, nil
		}
		log.Warn().Err(err).Msg("saved device not found — registering fresh")
	}
	dev := container.NewDevice()
	dev.ID = &waTypes.JID{User: strconv.FormatInt(fbid, 10), Server: waTypes.MessengerServer}
	client.SetDevice(dev)
	log.Warn().Msg("registering NEW E2EE companion device (one-time; visible in Meta security settings)")
	if err := client.RegisterE2EE(ctx, fbid); err != nil {
		return nil, fmt.Errorf("RegisterE2EE: %w", err)
	}
	if err := dev.Save(ctx); err != nil {
		return nil, fmt.Errorf("save device: %w", err)
	}
	ref = e2eeDeviceRef{FBID: fbid, DeviceID: dev.ID.Device}
	if raw, err := json.Marshal(ref); err == nil {
		_ = os.WriteFile(e2eeRefPath(), raw, 0o600)
	}
	log.Info().Uint16("device", dev.ID.Device).Msg("E2EE device registered + persisted")
	return dev, nil
}

// connectAndWaitE2EE connects the E2EE websocket and waits for the server's
// actual verdict — <success> arrives asynchronously as *events.Connected
// (after prekey upload and SetPassive), a rejection as *events.ConnectFailure
// (415 = the companion device no longer exists server-side: the bridge's own
// remedy is delete + re-register). e2ee.Connect() returning nil proves
// NOTHING (3-lane consult E6D11F39/454E5A54/9FA91242, Dec 12 2026: the old
// prepare printed a false "e2ee-ready" that way).
// makeWAMessageID masks the web stanza-ID platform bits off an epoch OTID,
// mirroring mautrix-meta's handlematrix.go (the raw otid carries 5 random
// platform bits the server rejects; consult 2A65E297/4650CA97, Dec 12 2026).
func makeWAMessageID(otid int64) string {
	const webStanzaIDPlatformBits = 0x1f << 17
	return strconv.FormatInt(otid&^webStanzaIDPlatformBits, 10)
}

// resolveE2EETarget picks the send target for an e2ee-send invocation: a
// peer FBID (the ONLY valid 1:1 target — consult 6D1AD4B6/2A65E297/4650CA97
// unanimous: for ENCRYPTED_OVER_WA_ONE_TO_ONE the WA-side id IS the peer's
// FBID; the 16-digit /e2ee/t/ key is a browser-local thread id, and sending
// to it is a guaranteed 405 not-allowed). Fails CLOSED: a thread key with no
// peer resolution is an error, never a fallback.
func resolveE2EETarget(rawArg string) (int64, error) {
	id, err := strconv.ParseInt(rawArg, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%q is not a peer FBID — run `metactl search <cookies> <name>` to resolve the person, then e2ee-send <cookies> <fbid> <text>", rawArg)
	}
	return id, nil
}

// searchUsers is a read-only user search: SearchUserTask → name + FBID rows
// (the lane the bridge's own ResolveIdentifier uses). No mark-read, no
// thread mutation.
func searchUsers(cookiePath, query string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	ck := loadCookies(log, cookiePath)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := messagix.NewClient(ck, log, &messagix.Config{})
	connected := make(chan struct{})
	var connOnce sync.Once
	client.SetEventHandler(func(_ context.Context, evt any) {
		if tbl, ok := evt.(*table.LSTable); ok {
			client.PostHandlePublishResponse(tbl)
		}
		if _, ok := evt.(*messagix.ConnectedEvent); ok {
			connOnce.Do(func() { close(connected) })
		}
	})
	if _, _, err := client.LoadMessagesPage(ctx); err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		log.Fatal().Msgf("connect: %v", err)
	}
	defer client.Disconnect()
	select {
	case <-connected:
	case <-time.After(15 * time.Second):
		log.Fatal().Msg("socket never connected")
	case <-ctx.Done():
		log.Fatal().Msg("interrupted")
	}
	task := &socket.SearchUserTask{
		Query: query,
		SupportedTypes: []table.SearchType{
			table.SearchTypeContact, table.SearchTypeGroup, table.SearchTypePage, table.SearchTypeNonContact,
		},
		SurfaceType: 5,
	}
	resp, err := client.ExecuteTasks(ctx, task)
	if err != nil {
		log.Fatal().Msgf("search: %v", err)
	}
	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}
	fmt.Println("fbid\tname\tcan_message\te2ee_default\tcutover\tcontext")
	for _, r := range resp.LSInsertSearchResult {
		fbid := r.GetFBID()
		if fbid == 0 || !r.ThreadType.IsOneToOne() {
			continue
		}
		canMsg := r.CanViewerMessage || (r.OtherUserId != 0 && r.BlockedByViewerStatus == 0)
		ctx := r.ContextLine
		if len(ctx) > 60 {
			ctx = ctx[:60]
		}
		fmt.Printf("%d\t%s\t%v\t%v\t%v\t%s\n", fbid, r.DisplayName, canMsg, r.DefaultE2eeThreadOneToOne, r.HasCutoverThread, ctx)
	}
}

// classifyConnectFailure maps an async E2EE connect-failure reason to its
// typed error (415 names the bridge's delete-and-reregister remedy).
func classifyConnectFailure(reason events.ConnectFailureReason) error {
	if reason == events.ConnectFailureNotFound {
		return fmt.Errorf("companion device not found on server (415) — re-run e2ee-prepare --re-register")
	}
	return fmt.Errorf("e2ee connect failure: %d", reason)
}

func connectAndWaitE2EE(ctx context.Context, e2ee *whatsmeow.Client, timeout time.Duration) error {
	verdict := make(chan error, 4)
	e2ee.AddEventHandler(func(evt any) {
		switch evt.(type) {
		case *events.Connected:
			select {
			case verdict <- nil:
			default:
			}
		case *events.ConnectFailure:
			f := evt.(*events.ConnectFailure)
			select {
			case verdict <- classifyConnectFailure(f.Reason):
			default:
			}
		case *events.LoggedOut:
			select {
			case verdict <- fmt.Errorf("e2ee logged out"):
			default:
			}
		case *events.CATRefreshError:
			select {
			case verdict <- fmt.Errorf("e2ee CAT refresh: %s", evt.(*events.CATRefreshError).Error.Error()):
			default:
			}
		}
	})
	if err := e2ee.Connect(); err != nil {
		return fmt.Errorf("e2ee connect: %w", err)
	}
	select {
	case err := <-verdict:
		return err
	case <-time.After(timeout):
		return fmt.Errorf("e2ee auth verdict timeout after %s (no Connected/failure event)", timeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// deleteE2EEDevice removes the persisted device row + ref (the bridge's 415
// remedy's local half) so the next prepare registers a fresh one.
func deleteE2EEDevice(ctx context.Context, log zerolog.Logger, fbid int64) error {
	dsn := "file:" + e2eeStorePath() + "?_foreign_keys=on"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	container := waSqlstore.NewWithDB(db, "sqlite3", waLog.Zerolog(log))
	var ref e2eeDeviceRef
	refRaw, _ := os.ReadFile(e2eeRefPath())
	_ = json.Unmarshal(refRaw, &ref)
	if ref.DeviceID != 0 {
		dev, err := container.GetDevice(ctx, waTypes.JID{User: strconv.FormatInt(fbid, 10), Device: ref.DeviceID, Server: waTypes.MessengerServer})
		if err == nil && dev != nil {
			if err := dev.Delete(ctx); err != nil {
				return fmt.Errorf("delete device: %w", err)
			}
			log.Warn().Uint16("device", ref.DeviceID).Msg("deleted dead E2EE device")
		}
	}
	return os.Remove(e2eeRefPath())
}

func e2eePrepare(cookiePath string, reRegister bool) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	if os.Getenv("PONT_META_LOG") == "trace" {
		zerolog.SetGlobalLevel(zerolog.TraceLevel)
	} else {
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	}
	ck := loadCookies(log, cookiePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The library logs its E2EE HTTP round-trips via zerolog.Ctx — put our
	// logger in the context so PONT_META_LOG=trace surfaces them (the
	// request bodies carry the CAT token: grep the log narrowly, never
	// print "body").
	ctx = log.WithContext(ctx)

	client := messagix.NewClient(ck, log, &messagix.Config{})
	client.SetEventHandler(func(_ context.Context, evt any) {
		if tbl, ok := evt.(*table.LSTable); ok {
			client.PostHandlePublishResponse(tbl)
		}
	})
	ui, _, err := client.LoadMessagesPage(ctx)
	if err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	fbid := ck.GetUserID()
	if ui != nil {
		log.Info().Int64("fbid", ui.GetFBID()).Str("name", ui.GetName()).Msg("account")
	}
	if reRegister {
		if err := deleteE2EEDevice(ctx, log, fbid); err != nil {
			log.Warn().Err(err).Msg("old device cleanup (continuing)")
		}
	}
	dev, err := loadOrCreateE2EEDevice(ctx, log, client, fbid)
	if err != nil {
		log.Fatal().Msgf("e2ee device: %v", err)
	}
	e2ee, err := client.PrepareE2EEClient()
	if err != nil {
		log.Fatal().Msgf("PrepareE2EEClient: %v", err)
	}
	defer e2ee.Disconnect()
	if err := connectAndWaitE2EE(ctx, e2ee, 25*time.Second); err != nil {
		log.Fatal().Msgf("%v", err)
	}
	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}
	fmt.Printf("e2ee-ready\tdevice=%d\n", dev.ID.Device)
}

// sendE2EEText sends one text into an E2EE (ThreadType 15/16) thread through
// the companion device — the plain `send` verb rides Lightspeed only and the
// server rejects it on E2EE threads ("Couldn't send", live Dec 12 2026). The
// message shape mirrors mautrix-meta's bridge text path
// (pkg/msgconv/to-whatsapp.go: ConsumerApplication -> Content -> MessageText).
func sendE2EEText(cookiePath string, peerArg int64, text string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	if os.Getenv("PONT_META_LOG") == "debug" || os.Getenv("PONT_META_LOG") == "trace" {
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
	} else {
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	}
	ck := loadCookies(log, cookiePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := messagix.NewClient(ck, log, &messagix.Config{})
	if _, _, err := client.LoadMessagesPage(ctx); err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	fbid := ck.GetUserID()
	dev, err := loadOrCreateE2EEDevice(ctx, log, client, fbid)
	if err != nil {
		log.Fatal().Msgf("e2ee device: %v — run `metactl e2ee-prepare` once first", err)
	}
	e2ee, err := client.PrepareE2EEClient()
	if err != nil {
		log.Fatal().Msgf("PrepareE2EEClient: %v", err)
	}
	defer e2ee.Disconnect()
	if err := connectAndWaitE2EE(ctx, e2ee, 25*time.Second); err != nil {
		// Nothing was transmitted: the failure predates any message node.
		fmt.Fprintf(os.Stderr, "NOT-SENT: %v\n", err)
		os.Exit(1)
	}
	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}

	// 1:1 E2EE target = the PEER's FBID (consult 6D1AD4B6/2A65E297/4650CA97
	// unanimous; a /e2ee/t/ thread key is NOT a valid recipient). Preflight
	// the device list: zero devices = the id is not a messageable user.
	chatJID := waTypes.JID{User: strconv.FormatInt(peerArg, 10), Server: waTypes.MessengerServer}
	devices, err := e2ee.GetUserDevices(ctx, []waTypes.JID{chatJID.ToNonAD()})
	if err != nil || len(devices) == 0 {
		fmt.Fprintf(os.Stderr, "NOT-SENT: peer %d is not E2EE-addressable (devices=%d, err=%v) — resolve the person with `metactl search`\n", peerArg, len(devices), err)
		os.Exit(1)
	}
	log.Info().Int64("peer", peerArg).Int("devices", len(devices)).Msg("peer devices confirmed")

	msg := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String(text)},
					},
				},
			},
		},
	}
	otid := methods.GenerateEpochID()
	resp, err := e2ee.SendFBMessage(ctx, chatJID, msg, nil, whatsmeow.SendRequestExtra{
		ID: makeWAMessageID(otid),
	})
	if err != nil {
		if errors.Is(err, whatsmeow.ErrServerReturnedError) {
			// The bridge maps this to "certain non-delivery"
			// (mautrix-meta connector/errors.go wrapMetaError): the server
			// rejected the stanza — nothing was delivered.
			fmt.Fprintf(os.Stderr, "REJECTED: %v\n", err)
			os.Exit(1)
		}
		// Timeout/disconnect mid-flight: the write MAY have landed —
		// re-read the thread (or the web row) before any retry.
		fmt.Fprintf(os.Stderr, "MAYBE-SENT: SendFBMessage failed: %v — re-read before retry\n", err)
		os.Exit(3)
	}
	fmt.Printf("sent\t%s\t%s (e2ee, device=%d)\n", resp.ID, resp.Timestamp.Format(time.RFC3339), dev.ID.Device)
}

// --- watch — live JSONL event stream (FB Lightspeed + E2EE when present) ---

type watchEvent struct {
	Type      string `json:"type"`
	Timestamp int64  `json:"timestamp"`
	ThreadKey int64  `json:"thread_key,omitempty"`
	SenderID  int64  `json:"sender_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Text      string `json:"text,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

func emit(ev watchEvent) {
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UnixMilli()
	}
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(ev)
}

func watch(cookiePath string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.WarnLevel)
	ck := loadCookies(log, cookiePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := messagix.NewClient(ck, log, &messagix.Config{})
	var (
		mu       sync.Mutex
		contacts = map[int64]string{}
	)

	client.SetEventHandler(func(_ context.Context, evt any) {
		switch e := evt.(type) {
		case *table.LSTable:
			mu.Lock()
			for _, c := range e.LSDeleteThenInsertContact {
				contacts[c.Id] = c.Name
			}
			mu.Unlock()
			for _, m := range e.LSDeleteThenInsertMessage {
				emit(watchEvent{Type: "message", Timestamp: m.TimestampMs, ThreadKey: m.ThreadKey, SenderID: m.SenderId, MessageID: m.MessageId, Text: m.Text})
			}
			for _, m := range e.LSInsertMessage {
				emit(watchEvent{Type: "message", Timestamp: m.TimestampMs, ThreadKey: m.ThreadKey, SenderID: m.SenderId, MessageID: m.MessageId, Text: m.Text})
			}
			for _, t := range e.LSUpdateTypingIndicator {
				emit(watchEvent{Type: "typing", ThreadKey: t.ThreadKey, Detail: fmt.Sprintf("%v", t.IsTyping)})
			}
			for _, r := range e.LSUpdateReadReceipt {
				emit(watchEvent{Type: "read", ThreadKey: r.ThreadKey})
			}
			client.PostHandlePublishResponse(e)
		case *messagix.ConnectedEvent:
			emit(watchEvent{Type: "connected"})
		case *messagix.ReconnectedEvent:
			emit(watchEvent{Type: "reconnected"})
		case *messagix.TransientDisconnectEvent:
			emit(watchEvent{Type: "disconnected", Detail: e.Err.Error()})
		case *messagix.PermanentErrorEvent:
			emit(watchEvent{Type: "error", Detail: e.Err.Error()})
		}
	})

	if _, _, err := client.LoadMessagesPage(ctx); err != nil {
		log.Fatal().Msgf("LoadMessagesPage: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		log.Fatal().Msgf("connect: %v", err)
	}

	// Attach E2EE live receives when the companion device exists.
	if refRaw, _ := os.ReadFile(e2eeRefPath()); len(refRaw) > 0 {
		var ref e2eeDeviceRef
		if json.Unmarshal(refRaw, &ref) == nil && ref.DeviceID != 0 {
			dev, err := loadOrCreateE2EEDevice(ctx, log, client, ref.FBID)
			if err != nil {
				log.Error().Err(err).Msg("e2ee device load failed — watching Lightspeed only")
			} else {
				client.SetDevice(dev)
				e2ee, err := client.PrepareE2EEClient()
				if err != nil {
					log.Error().Err(err).Msg("PrepareE2EEClient failed — watching Lightspeed only")
				} else {
					e2ee.AddEventHandler(func(rawEvt any) {
						switch evt := rawEvt.(type) {
						case *events.FBMessage:
							chatKey, _ := strconv.ParseInt(evt.Info.Chat.User, 10, 64)
							senderKey, _ := strconv.ParseInt(evt.Info.Sender.User, 10, 64)
							mu.Lock()
							name := contacts[senderKey]
							mu.Unlock()
							text := "(encrypted message)"
							emit(watchEvent{Type: "message_e2ee", Timestamp: evt.Info.Timestamp.UnixMilli(),
								ThreadKey: chatKey, SenderID: senderKey, Text: text, Detail: name})
						case *events.Receipt:
							emit(watchEvent{Type: "receipt_e2ee"})
						}
					})
					if err := e2ee.Connect(); err != nil {
						log.Error().Err(err).Msg("e2ee connect failed — watching Lightspeed only")
					} else {
						emit(watchEvent{Type: "e2ee_connected"})
					}
				}
			}
		}
	}
	defer func() {
		if raw, err := json.Marshal(client.GetCookies()); err == nil {
			_ = os.WriteFile(cookiePath, raw, 0o600)
		}
	}()

	<-ctx.Done()
	emit(watchEvent{Type: "stopped"})
}

func igThreads(cookiePath string) {
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).With().Timestamp().Logger()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)

	ck := loadCookies(log, cookiePath)
	ck.Platform = types.Instagram

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// DisableTyping: skip the mqttbypass/streamcontroller side sockets
	// (consult r1 Q9) — one-shot inbox read only.
	client := instameow.NewClient(instameow.ClientParams{
		Cookies:       ck,
		Log:           log,
		DisableTyping: true,
	})

	viewer, mailbox, err := client.LoadIndex(ctx)
	if err != nil {
		log.Fatal().Msgf("LoadIndex: %v", err)
	}
	if viewer != nil {
		log.Info().Str("user_id", viewer.GetUserId()).Msg("logged in")
	}

	if raw, err := json.Marshal(client.GetCookies()); err == nil {
		_ = os.WriteFile(cookiePath, raw, 0o600)
	}

	type row struct {
		ts   int64
		line string
	}
	var rows []row
	seen := map[string]bool{}
	for _, edge := range mailbox.ThreadsByFolder.Edges {
		ti := edge.Node.AsIGDirectThread
		if ti == nil || seen[ti.ThreadID] {
			continue
		}
		seen[ti.ThreadID] = true
		name := ti.ThreadTitle
		if name == "" && len(ti.Users) > 0 {
			for _, u := range ti.Users {
				n := u.FullName
				if n == "" {
					n = u.Username
				}
				if name == "" {
					name = n
				} else {
					name += ", " + n
				}
			}
		}
		kind := "1:1"
		if ti.IsGroup {
			kind = "group"
		}
		snippet := ""
		if ti.SlideMessages != nil && len(ti.SlideMessages.Edges) > 0 {
			last := ti.SlideMessages.Edges[len(ti.SlideMessages.Edges)-1].Node
			if last != nil {
				snippet = trim(last.TextBody, 50)
				if snippet == "" {
					snippet = trim(last.IGDSnippet, 50)
				}
			}
		}
		ts := ti.LastActivityTimestampMS.UnixMilli()
		rows = append(rows, row{ts, fmt.Sprintf("%s\t%s\t%s\t%d\t%s\t%s",
			ti.ThreadID, ti.Folder, kind, ti.ThreadKey,
			time.UnixMilli(ts).Format("2006-01-02 15:04"), name+"\t"+snippet)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ts > rows[j].ts })
	fmt.Fprintf(os.Stderr, "\n=== %d IG threads ===\n", len(rows))
	fmt.Println("thread_id\tfolder\tkind\tthread_key\tlast_activity\tname\tsnippet")
	for _, r := range rows {
		fmt.Println(r.line)
	}
}

func loadCookies(log zerolog.Logger, path string) *cookies.Cookies {
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Fatal().Msgf("read cookies: %v", err)
	}
	ck := &cookies.Cookies{}
	if err := json.Unmarshal(raw, ck); err != nil {
		log.Fatal().Msgf("parse cookies: %v", err)
	}
	ck.Platform = types.Facebook
	return ck
}

func parseDur(s string) time.Duration {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 300 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	return time.Duration(n) * time.Second
}

func mustInt(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad thread_key: "+s)
		os.Exit(2)
	}
	return n
}

func trim(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
