// media_commands.go — fluid, watch, recordings, transcript.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/api"
	"github.com/sinjab/pont/teams/internal/auth"
	"github.com/sinjab/pont/teams/internal/cdp"
	"github.com/sinjab/pont/teams/internal/config"
	"github.com/sinjab/pont/teams/internal/format"
	"github.com/sinjab/pont/teams/internal/resolver"
	"github.com/sinjab/pont/teams/internal/transcript"
)

// ---------------------------------------------------------------------------
// fluid

func (a *App) cmdFluid(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"o", "out"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return fmt.Errorf("usage: fluid <chat> <msgid> [-o <file>]")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessagesForLookup(ctx, client, convID, 200)
	if err != nil {
		return err
	}
	var msg *api.Message
	for i := range result.Messages {
		if result.Messages[i].ID == p.pos[1] {
			msg = &result.Messages[i]
			break
		}
	}
	if msg == nil {
		return fmt.Errorf("no message %s within the last %d messages scanned of %s",
			p.pos[1], len(result.Messages), convID)
	}
	card := format.ExtractFluidCard(msg)
	if card == nil {
		return fmt.Errorf("message %s carries no FluidEmbedCard (properties.cards)", p.pos[1])
	}
	fmt.Fprintf(a.Err, "card %s — fetching via SSO hop...\n", card.CardClientID)
	text, err := a.fetchFluidContent(ctx, card.ComponentURL)
	if err != nil {
		return err
	}
	if out := p.value("o", "out"); out != "" {
		if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(a.Err, "saved %d chars -> %s\n", len(text), out)
		return nil
	}
	fmt.Fprintln(a.Out, text)
	return nil
}

// fetchFluidContent rides the CLI's own browser profile through an SSO
// hop (Teams first — the profile is logged in there by construction)
// before opening the SharePoint component URL (port of fluid.ts onto
// raw CDP). A timeout with NO content is an error, never ("", nil).
func (a *App) fetchFluidContent(ctx context.Context, componentURL string) (string, error) {
	launched, err := cdp.EnsureChrome(ctx, a.Port, a.State.BrowserProfilePath(), true)
	if err != nil {
		return "", err
	}
	if launched {
		defer cdp.KillChrome(a.Port, a.State.BrowserProfilePath())
	}

	conn, relaunched, err := cdp.AttachWithRecovery(ctx, a.Port, a.State.BrowserProfilePath(), true)
	if err != nil {
		return "", err
	}
	if relaunched && !launched {
		defer cdp.KillChrome(a.Port, a.State.BrowserProfilePath())
	}
	defer func() { _ = conn.Close() }()

	timeout := 45 * time.Second
	_ = conn.Navigate(ctx, config.TeamsURL)
	time.Sleep(2500 * time.Millisecond)
	_ = conn.Navigate(ctx, componentURL)

	wallRe := regexp.MustCompile(`(?i)sign in to your account|can.t access your account`)
	deadline := time.Now().Add(timeout)
	text := ""
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		var err error
		text, err = conn.EvaluateString(ctx, `document.body ? document.body.innerText : ""`)
		if err != nil {
			continue
		}
		if len(strings.TrimSpace(text)) > 40 {
			break
		}
	}
	if wallRe.MatchString(text) {
		// Rung 2: the wall often resumes SILENTLY from an active org
		// session — click the sign-in button via the DOM and re-poll. A
		// password field means no seeded session: abort honestly.
		_, _ = conn.Evaluate(ctx, `(function () {
			const btns = [...document.querySelectorAll('button, input[type=submit], a[role=button]')];
			const b = btns.find((b) => /sign in/i.test(b.innerText || b.value || ''));
			if (b) { b.click(); return true; }
			return false;
		})()`)
		time.Sleep(8 * time.Second)
		var err error
		text, err = conn.EvaluateString(ctx, `document.body ? document.body.innerText : ""`)
		if err != nil || wallRe.MatchString(text) ||
			strings.Contains(strings.ToLower(text), "password") {
			return "", fmt.Errorf(
				"fluid URL hit the sign-in wall even after the SSO hop — the profile " +
					"lacks the SharePoint session; re-run `teamsctl login --headed`, or " +
					"ask the sender to paste the content (rung 4)")
		}
	}
	if len(strings.TrimSpace(text)) == 0 {
		return "", fmt.Errorf(
			"fluid content fetch timed out after %s without rendering any text — "+
				"the component may be deleted or the profile session stale", timeout)
	}
	return text, nil
}

// ---------------------------------------------------------------------------
// watch (JSONL event stream)

type watchEvent struct {
	Event    string   `json:"event"`
	Chat     string   `json:"chat,omitempty"`
	ID       string   `json:"id,omitempty"`
	Time     string   `json:"time,omitempty"`
	Sender   string   `json:"sender,omitempty"`
	Body     string   `json:"body,omitempty"`
	Flags    []string `json:"flags,omitempty"`
	Error    string   `json:"error,omitempty"`
	Interval int      `json:"interval,omitempty"`
}

func (a *App) emitEvent(ev watchEvent) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	fmt.Fprintln(a.Out, string(raw))
}

// messageCursor dedupes by message id per conversation and yields
// CHRONOLOGICAL deltas (the API returns newest-first).
type messageCursor struct {
	seen map[string]bool
}

func newMessageCursor() *messageCursor {
	return &messageCursor{seen: map[string]bool{}}
}

// delta returns the not-yet-seen messages in chronological order
// (the API returns newest-first). The initial sync batch flows through
// the same path — a message that arrived between the poll's startTime
// and the first tick must emit, never be discarded.
func (c *messageCursor) delta(msgs []*api.Message) []*api.Message {
	var out []*api.Message
	for i := len(msgs) - 1; i >= 0; i-- { // reverse: API is newest-first
		m := msgs[i]
		if c.seen[m.ID] {
			continue
		}
		c.seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

// markSeen records ids without emitting (history context).
func (c *messageCursor) markSeen(msgs []*api.Message) {
	for _, m := range msgs {
		c.seen[m.ID] = true
	}
}

func (a *App) cmdWatch(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"i", "interval"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) > 1 {
		return fmt.Errorf("usage: watch [chat] [-i seconds]")
	}
	interval := time.Duration(atoiDefault(p.value("i", "interval"), config.DefaultWatchIntervalSecs)) * time.Second
	if len(p.pos) == 1 {
		return a.watchChat(ctx, p.pos[0], interval)
	}
	return a.watchAll(ctx, interval)
}

func (a *App) watchChat(ctx context.Context, chat string, interval time.Duration) error {
	convID, err := a.resolveChat(chat)
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	// The initial poll (startTime=now) may already carry traffic that
	// landed between startTime and now — it flows through the cursor
	// like any poll batch (initial batch never discarded).
	first, err := api.PollMessages(ctx, client, convID, "", 50)
	if err != nil {
		return err
	}
	cursor := newMessageCursor()
	syncURL := first.SyncURL
	a.emitEvent(watchEvent{Event: "started", Chat: convID, Interval: int(interval.Seconds())})
	for _, m := range cursor.delta(messagePtrs(first.Messages)) {
		if row := format.FormatMessage(m); row != nil {
			a.emitEvent(watchEvent{
				Event: "message", Chat: convID, ID: row.ID, Time: row.Time,
				Sender: row.Sender, Body: row.Body, Flags: row.Flags,
			})
		}
	}
	for {
		select {
		case <-ctx.Done():
			a.emitEvent(watchEvent{Event: "stopped", Chat: convID})
			return nil
		case <-time.After(interval):
		}
		client, _, err := a.chatClient(ctx)
		if err != nil {
			a.emitEvent(watchEvent{Event: "error", Chat: convID, Error: err.Error()})
			continue
		}
		result, err := api.PollMessages(ctx, client, convID, syncURL, 50)
		if err != nil {
			a.emitEvent(watchEvent{Event: "error", Chat: convID, Error: err.Error()})
			continue
		}
		if result.SyncURL != "" {
			syncURL = result.SyncURL
		}
		for _, m := range cursor.delta(messagePtrs(result.Messages)) {
			if row := format.FormatMessage(m); row != nil {
				a.emitEvent(watchEvent{
					Event:  "message",
					Chat:   convID,
					ID:     row.ID,
					Time:   row.Time,
					Sender: row.Sender,
					Body:   row.Body,
					Flags:  row.Flags,
				})
			}
		}
	}
}

func (a *App) watchAll(ctx context.Context, interval time.Duration) error {
	chats, _ := resolver.LoadIndex(a.State.Dir)
	names := map[string]string{}
	for _, c := range chats {
		names[c.ID] = c.Name
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	first, err := api.PollConversations(ctx, client, "", 30)
	if err != nil {
		return err
	}
	// Per-conversation cursors. The initial window only establishes the
	// sync cursor; every conversation delta (including ones already in
	// the initial batch) is fetched and emitted through its cursor —
	// nothing from the initial batch is discarded.
	cursors := map[string]*messageCursor{}
	syncURL := first.SyncURL
	a.emitEvent(watchEvent{Event: "started", Chat: "", Interval: int(interval.Seconds())})
	for {
		select {
		case <-ctx.Done():
			a.emitEvent(watchEvent{Event: "stopped"})
			return nil
		case <-time.After(interval):
		}
		client, _, err := a.chatClient(ctx)
		if err != nil {
			a.emitEvent(watchEvent{Event: "error", Error: err.Error()})
			continue
		}
		result, err := api.PollConversations(ctx, client, syncURL, 30)
		if err != nil {
			a.emitEvent(watchEvent{Event: "error", Error: err.Error()})
			continue
		}
		if result.SyncURL != "" {
			syncURL = result.SyncURL
		}
		for i := range result.Conversations {
			conv := &result.Conversations[i]
			if strings.HasPrefix(conv.ID, "48:") || conv.LastMessage == nil {
				continue
			}
			cursor, ok := cursors[conv.ID]
			if !ok {
				cursor = newMessageCursor()
				cursors[conv.ID] = cursor
			}
			// LastMessage changed (or first sighting) → fetch the
			// thread delta (the poll only carries the tip; intervening
			// messages in a burst would otherwise be lost).
			if !cursor.seen[conv.LastMessage.ID] {
				fetched, err := api.GetMessages(ctx, client, conv.ID, 30)
				if err != nil {
					a.emitEvent(watchEvent{Event: "error", Chat: conv.ID, Error: err.Error()})
					continue
				}
				name := names[conv.ID]
				if name == "" {
					name = format.ConversationDisplayName(conv)
				}
				batch := messagePtrs(fetched.Messages)
				if len(cursor.seen) == 0 {
					// First sighting: emit only through the reported tip
					// (the messages above it are history, not traffic) —
					// unless the tip is outside the window, then emit
					// the whole unseen batch (bounded, better than loss).
					for i, m := range batch { // newest-first
						if m.ID == conv.LastMessage.ID && i+1 < len(batch) {
							cursor.markSeen(batch[i+1:])
							batch = batch[:i+1]
							break
						}
					}
				}
				for _, m := range cursor.delta(batch) {
					if row := format.FormatMessage(m); row != nil {
						a.emitEvent(watchEvent{
							Event:  "message",
							Chat:   conv.ID,
							ID:     row.ID,
							Time:   row.Time,
							Sender: row.Sender + " @ " + name,
							Body:   row.Body,
							Flags:  row.Flags,
						})
					}
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// recordings / transcript

func (a *App) cmdRecordings(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"n", "limit"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("usage: recordings <chat> [-n N]")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessages(ctx, client, convID, p.limit(100))
	if err != nil {
		return err
	}
	recordings := format.ParseRecordings(messagePtrs(result.Messages))
	if len(recordings) == 0 {
		fmt.Fprintln(a.Out, "No recordings found in this conversation.")
		return nil
	}
	rows := make([][]string, 0, len(recordings))
	for i, r := range recordings {
		rows = append(rows, []string{fmt.Sprintf("%d", i), r.Name, r.Date})
	}
	a.renderTable([]string{"#", "Name", "Date"}, rows)
	fmt.Fprintf(a.Out, "\nDownload with: teamsctl transcript <chat> [#] [-f vtt|grouped|json]\n")
	return nil
}

func (a *App) cmdTranscript(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"f", "format", "o", "output"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return fmt.Errorf("usage: transcript <chat> [index] [-f vtt|grouped|json] [-o path]")
	}
	formatName := strings.ToLower(p.value("f", "format"))
	if formatName == "" {
		formatName = config.DefaultTranscriptFormat
	}
	if formatName != "vtt" && formatName != "grouped" && formatName != "json" {
		return fmt.Errorf("invalid format '%s'. Use vtt, grouped, or json", formatName)
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	chatClient, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessages(ctx, chatClient, convID, 100)
	if err != nil {
		return err
	}
	recordings := format.ParseRecordings(messagePtrs(result.Messages))
	if len(recordings) == 0 {
		return fmt.Errorf("no recordings found. Run `teamsctl recordings <chat>` to check")
	}
	idx := 0
	if len(p.pos) == 2 {
		n, convErr := strconv.Atoi(p.pos[1])
		if convErr != nil || n < 0 || n >= len(recordings) {
			return fmt.Errorf("no recording at index %s. There are %d", p.pos[1], len(recordings))
		}
		idx = n
	}
	recording := recordings[idx]

	// Host-scoped SharePoint token for the recording's host.
	token, err := auth.SharePointTokenOrAcquire(ctx, a.State, a.Port,
		recording.Host, recording.FileURL)
	if err != nil {
		return err
	}
	stream := api.NewStreamClient(recording.Host, token)

	item, err := api.ResolveDriveItem(ctx, stream, recording.FileURL)
	if err != nil {
		return err
	}
	meta, err := api.GetTranscriptMetadata(ctx, stream, item.DriveID, item.ItemID)
	if err != nil {
		return err
	}
	if meta == nil {
		return fmt.Errorf("this recording has no transcript available")
	}
	jsonText, err := api.DownloadTranscriptJSON(ctx, stream, meta.TemporaryDownloadURL)
	if err != nil {
		return err
	}

	var output string
	switch formatName {
	case "vtt":
		output, err = transcript.ToVtt(jsonText)
	case "grouped":
		output, err = transcript.ToGrouped(jsonText)
	default:
		output = string(jsonText)
	}
	if err != nil {
		return err
	}
	if p.value("o", "output") == "-" {
		fmt.Fprintln(a.Out, output)
		return nil
	}
	outPath := p.value("o", "output")
	if outPath == "" {
		outPath = transcript.Filename(recording.Name, formatName)
	}
	if err := os.WriteFile(outPath, []byte(output), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Saved transcript: %s\n", outPath)
	return nil
}
