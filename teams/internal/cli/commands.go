// commands.go — the command implementations.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/api"
	"github.com/sinjab/pont/teams/internal/auth"
	"github.com/sinjab/pont/teams/internal/config"
	"github.com/sinjab/pont/teams/internal/format"
	"github.com/sinjab/pont/teams/internal/resolver"
)

const usageText = `teamsctl — Microsoft Teams personal chats

usage: teamsctl [global flags] <command> [args]

global flags:
  --state-dir <dir>   state directory (default ~/.config/teamsctl;
                      env TEAMSCTL_STATE_DIR). File shapes mirror the
                      fork's tokens.json + last_chats.json.
  --cdp-port <port>   Chrome debug port for the CDP lanes (default 9341)
  --profile <dir>     Chrome user-data-dir override

commands:
  login [--headed]              harvest tokens via a real Chrome (CDP)
  logout                        remove tokens + browser profile (DESTRUCTIVE)
  chats [-n N] [--tz zone] [--json]
                                list recent conversations (--tz renders
                                table times in an IANA zone, e.g.
                                Asia/Dubai; default UTC)
  messages <chat> [-n N] [--since epoch-ms] [--tz zone] [--json]
                                read a thread (--json is NEWEST-first;
                                --since keeps originalarrivaltime >=
                                epoch-ms, boundary inclusive)
  send <chat> [msg] [--html H|--html-file F] [--dry-run]
  dm <user> <msg> [--dry-run]   open/use a 1:1 and send
  members <chat>                list thread members
  find <query>                  people search
  edit <chat> <msgId> [msg] [--html H|--html-file F] [--dry-run]
  delete <chat> <msgId>         delete one of YOUR messages (tombstone)
  react <chat> [like|heart|laugh|surprised] --msg <id> [--remove]
  media <chat> [id] -o <file>   download a voice note / image
  file <chat> [match] -o <file> download a file attachment
  send-voice <chat> <file.mp4> [-d seconds]
  send-file <chat> <file> [--caption c] [--link-scope org|anon] [--dry-run]
  fluid <chat> <msgid> [-o f]   fetch hidden FluidEmbedCard content
  watch [chat] [-i seconds]     JSONL event stream
  activity [-f notifications|mentions|calllogs] [-n N]
  recordings <chat> [-n N]
  transcript <chat> [index] [-f vtt|grouped|json] [-o path]`

func dispatch(ctx context.Context, a *App, cmd string, args []string) error {
	switch cmd {
	case "", "help", "-h", "--help":
		fmt.Fprintln(a.Out, usageText)
		return nil
	case "login":
		return a.cmdLogin(ctx, args)
	case "logout":
		return a.cmdLogout(args)
	case "chats":
		return a.cmdChats(ctx, args)
	case "messages":
		return a.cmdMessages(ctx, args)
	case "send":
		return a.cmdSend(ctx, args)
	case "dm":
		return a.cmdDM(ctx, args)
	case "members":
		return a.cmdMembers(ctx, args)
	case "find":
		return a.cmdFind(ctx, args)
	case "edit":
		return a.cmdEdit(ctx, args)
	case "delete":
		return a.cmdDelete(ctx, args)
	case "react":
		return a.cmdReact(ctx, args)
	case "media":
		return a.cmdMedia(ctx, args)
	case "file":
		return a.cmdFile(ctx, args)
	case "send-voice":
		return a.cmdSendVoice(ctx, args)
	case "send-file":
		return a.cmdSendFile(ctx, args)
	case "fluid":
		return a.cmdFluid(ctx, args)
	case "watch":
		return a.cmdWatch(ctx, args)
	case "activity":
		return a.cmdActivity(ctx, args)
	case "recordings":
		return a.cmdRecordings(ctx, args)
	case "transcript":
		return a.cmdTranscript(ctx, args)
	default:
		return fmt.Errorf("unknown command %q\n\n%s", cmd, usageText)
	}
}

// parsedArgs is the result of a per-command arg scan.
type parsedArgs struct {
	values map[string]string
	bools  map[string]bool
	pos    []string
}

// parseArgs splits args into value flags, bool flags, and positionals.
// A value flag ALWAYS consumes the next arg as its value when given as
// `--name value` — EXCEPT when that next arg is itself missing or a
// recognizable flag (`--anything` or a known single-dash short flag):
// that is a LOUD ERROR, never a silent swallow. A bare "-" IS a value
// (`--html -` = read HTML from stdin). This law exists because a
// swallowed `--dry-run` used to turn a dry run into a live send.
func parseArgs(args []string, valueFlags, boolFlags []string) (*parsedArgs, error) {
	p := &parsedArgs{values: map[string]string{}, bools: map[string]bool{}}
	isValue := map[string]bool{}
	for _, f := range valueFlags {
		isValue[f] = true
	}
	isBool := map[string]bool{}
	for _, f := range boolFlags {
		isBool[f] = true
	}
	// Known short flags (for the "next arg looks like a flag" check).
	knownShort := map[string]bool{}
	for f := range isValue {
		knownShort["-"+f] = true
	}
	for f := range isBool {
		knownShort["-"+f] = true
	}

	looksLikeFlag := func(s string) bool {
		if s == "-" || s == "" {
			return false
		}
		return strings.HasPrefix(s, "--") || knownShort[s]
	}

	i := 0
	for i < len(args) {
		a := args[i]
		name := ""
		kind := "" // "value" | "bool"
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(a, "--") || (strings.HasPrefix(a, "-") && len(a) > 1) {
			flag := strings.TrimLeft(a, "-")
			if eq := strings.Index(flag, "="); eq >= 0 {
				name = flag[:eq]
				inlineVal = flag[eq+1:]
				hasInline = true
			} else {
				name = flag
			}
			if isValue[name] {
				kind = "value"
			} else if isBool[name] {
				kind = "bool"
			}
		}
		switch kind {
		case "value":
			if hasInline {
				p.values[name] = inlineVal
				i++
			} else if i+1 < len(args) && !looksLikeFlag(args[i+1]) {
				p.values[name] = args[i+1]
				i += 2
			} else {
				next := "<end of args>"
				if i+1 < len(args) {
					next = args[i+1]
				}
				return nil, fmt.Errorf(
					"flag --%s requires a value (next arg %q is not one); use --%s=<value> if the value starts with '-'",
					name, next, name)
			}
		case "bool":
			p.bools[name] = true
			i++
		default:
			p.pos = append(p.pos, a)
			i++
		}
	}
	return p, nil
}

func (p *parsedArgs) value(names ...string) string {
	for _, n := range names {
		if v, ok := p.values[n]; ok {
			return v
		}
	}
	return ""
}

// present reports whether any named value flag was GIVEN at all —
// explicit empty (`--since ""` / `--since=`) is present-but-empty and
// must be distinguishable from absent by validators.
func (p *parsedArgs) present(names ...string) bool {
	for _, n := range names {
		if _, ok := p.values[n]; ok {
			return true
		}
	}
	return false
}

func (p *parsedArgs) boolean(names ...string) bool {
	for _, n := range names {
		if p.bools[n] {
			return true
		}
	}
	return false
}

func (p *parsedArgs) limit(def int) int { return atoiDefault(p.value("n", "limit"), def) }

// ---------------------------------------------------------------------------
// login / logout

func (a *App) cmdLogin(ctx context.Context, args []string) error {
	p, err := parseArgs(args, nil, []string{"headed"})
	if err != nil {
		return err
	}
	if len(p.pos) > 0 {
		return fmt.Errorf("login takes no positional arguments")
	}
	existing, err := auth.Load(a.State)
	if err != nil {
		return err
	}

	fmt.Fprintln(a.Err, "Launching Chrome for the Teams token harvest...")
	h := &auth.CDPHarvester{
		State:     a.State,
		Port:      a.Port,
		Headed:    p.boolean("headed"),
		KillAfter: !p.boolean("headed"),
	}
	timeout := 5 * time.Minute
	if !p.boolean("headed") {
		// Silent lane: the profile should already hold a session.
		timeout = 90 * time.Second
	}
	harvested, err := h.Harvest(ctx, timeout)
	if err != nil {
		if !p.boolean("headed") {
			return fmt.Errorf("%v\n(no headed window in the silent lane — re-run `login --headed` for an interactive sign-in)",
				err)
		}
		return err
	}
	merged, err := auth.ApplyHarvestLaws(existing, harvested, time.Now())
	if err != nil {
		return fmt.Errorf("%v\nrecovery: mv %s aside, then re-run `login --headed` for a clean interactive harvest",
			err, a.State.TokenPath())
	}
	if err := auth.Save(a.State, merged); err != nil {
		return err
	}
	names := []string{}
	if merged.IC3 != nil {
		names = append(names, "ic3")
	}
	if merged.Search != nil {
		names = append(names, "search")
	}
	if merged.Presence != nil {
		names = append(names, "presence")
	}
	fmt.Fprintf(a.Out, "Logged in. Tokens saved: %s (region %s)\n",
		strings.Join(names, ", "), merged.RegionOrDefault())
	return nil
}

func (a *App) cmdLogout(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("logout takes no arguments")
	}
	// DESTRUCTIVE warning (trap catalog, proven Nov 9 2026): logout
	// removes tokens AND the browser profile's saved login — every later
	// silent login TIMES OUT and needs a real interactive sign-in.
	fmt.Fprintln(a.Err, "WARNING: logout is DESTRUCTIVE to the auto-login lane:")
	fmt.Fprintln(a.Err, "  it removes the tokens AND the browser profile's saved session,")
	fmt.Fprintln(a.Err, "  so the next login needs a real interactive sign-in (it will wait 5")
	fmt.Fprintln(a.Err, "  minutes for one). To refresh tokens, DON'T logout — re-run `login`,")
	fmt.Fprintln(a.Err, "  or move the tokens file aside for a clean harvest.")
	if err := auth.Logout(a.State); err != nil {
		return err
	}
	fmt.Fprintln(a.Out, "Logged out. Tokens and session data removed.")
	return nil
}

// ---------------------------------------------------------------------------
// chats / messages

func (a *App) cmdChats(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"n", "limit", "tz"}, []string{"json"})
	if err != nil {
		return err
	}
	// --tz <IANA-name>: render the TABLE Time column in a zone. The
	// last_chats.json index and --json stay canonical UTC. Validated
	// BEFORE any auth/network so a bad zone never costs a round trip.
	loc, err := resolveTZ(p.value("tz"))
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.ListConversations(ctx, client, p.limit(config.DefaultChatPageSize))
	if err != nil {
		return err
	}
	formatted := format.FormatChatList(conversationPtrs(result.Conversations))
	if err := resolver.SaveIndex(a.State.Dir, formatted); err != nil {
		fmt.Fprintf(a.Err, "warning: could not save chat index: %v\n", err)
	}
	if p.boolean("json") {
		// The TOP-LEVEL ARRAY of raw items (fixture shape), merged
		// across pages, limit applied after merge.
		return a.printRawArray(result.RawItems)
	}
	tableRows := formatted
	if loc != nil {
		// Zone render for the table only — the saved index above is UTC.
		tableRows = format.FormatChatListIn(conversationPtrs(result.Conversations), loc)
	}
	rows := make([][]string, 0, len(tableRows))
	for _, c := range tableRows {
		rows = append(rows, []string{c.ShortID, c.Name, c.Type, c.Preview, c.Time})
	}
	a.renderTable([]string{"ID", "Name", "Type", "Last Message", "Time"}, rows)
	return nil
}

// resolveTZ resolves --tz ("" = absent = the default UTC render; nil
// location = UTC). An unknown IANA name is a USAGE error (exit 2).
func resolveTZ(name string) (*time.Location, error) {
	if name == "" {
		return nil, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, &usageError{fmt.Errorf(
			"invalid --tz %q: unknown IANA time zone (e.g. --tz Asia/Dubai)", name)}
	}
	return loc, nil
}

func conversationPtrs(cs []api.Conversation) []*api.Conversation {
	out := make([]*api.Conversation, len(cs))
	for i := range cs {
		out[i] = &cs[i]
	}
	return out
}

func (a *App) cmdMessages(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"n", "limit", "since", "tz"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("usage: messages <chat> [-n N] [--since epoch-ms] [--tz zone] [--json]")
	}
	// --since <epoch-ms>: drop messages whose originalarrivaltime is
	// BEFORE the epoch (boundary inclusive) — the first-ingest history
	// flood guard. Applies to BOTH the table and --json emission.
	sinceMs, hasSince, err := parseSinceFlag(p.value("since"), p.present("since"))
	if err != nil {
		return err
	}
	// --tz <IANA-name>: render the TABLE Time column in a zone; --json
	// keeps the raw UTC field. Validated before auth/network.
	loc, err := resolveTZ(p.value("tz"))
	if err != nil {
		return err
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessages(ctx, client, convID, p.limit(config.DefaultMessagePageSize))
	if err != nil {
		return err
	}
	if hasSince {
		// RawItems[i] parallels Messages[i] (the paged merge appends
		// both in lockstep) — one index filter serves both paths.
		var keptMsgs []api.Message
		var keptRaw []json.RawMessage
		for i := range result.Messages {
			if !format.SinceMillis(&result.Messages[i], sinceMs) {
				continue
			}
			keptMsgs = append(keptMsgs, result.Messages[i])
			if i < len(result.RawItems) {
				keptRaw = append(keptRaw, result.RawItems[i])
			}
		}
		if keptRaw == nil {
			keptRaw = []json.RawMessage{} // never "null" in --json output
		}
		result.Messages = keptMsgs
		result.RawItems = keptRaw
	}
	if p.boolean("json") {
		// Raw TOP-LEVEL ARRAY: NEWEST-first, ids/content/properties
		// intact — the shadow-phase id-diffing contract.
		return a.printRawArray(result.RawItems)
	}
	var rows []*format.FormattedMessage
	for i := range result.Messages {
		if row := format.FormatMessageIn(&result.Messages[i], loc); row != nil {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		fmt.Fprintln(a.Out, "No displayable messages.")
		return nil
	}
	// Table output is chronological (the API is newest-first).
	for i := len(rows) - 1; i >= 0; i-- {
		m := rows[i]
		fmt.Fprintf(a.Out, "%s %s\n", m.Time, m.Sender)
		fmt.Fprintf(a.Out, "  %s\n\n", m.Body)
	}
	return nil
}

// ---------------------------------------------------------------------------
// send / dm / edit / delete

func (a *App) cmdSend(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"html", "html-file"}, []string{"dry-run"})
	if err != nil {
		return err
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return fmt.Errorf("usage: send <chat> [message] [--html H|--html-file F] [--dry-run]")
	}
	hasMsg := len(p.pos) == 2
	message := ""
	if hasMsg {
		message = p.pos[1]
	}
	content, isHTML, err := a.resolveSendContent(message, hasMsg, p.value("html"), p.value("html-file"))
	if err != nil {
		return err
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	// ONE body built ONCE: dry-run prints exactly this object; the wire
	// posts exactly this object.
	body := api.BuildMessageBody(content, isHTML, nil, nil)
	if p.boolean("dry-run") {
		// LAW: dry-run NEVER sends — it prints the exact body.
		return a.printJSONMap(map[string]interface{}{
			"conversationId": convID,
			"body":           body,
		})
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.PostMessage(ctx, client, convID, body)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Sent. Arrival: %s\n", result.Arrival())
	return nil
}

func (a *App) cmdDM(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"html", "html-file"}, []string{"dry-run"})
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return fmt.Errorf("usage: dm <user> <message> [--dry-run]")
	}
	user, message := p.pos[0], p.pos[1]
	dryRun := p.boolean("dry-run")

	// Resolve content laws first (a bad flag combination must never
	// reach identity resolution).
	var content string
	var isHTML bool
	if p.value("html") != "" || p.value("html-file") != "" {
		content, isHTML, err = a.resolveSendContent("", false, p.value("html"), p.value("html-file"))
		if err != nil {
			return err
		}
	} else {
		content, isHTML = message, false
	}

	// Identity: bootstrap auth FIRST (a silent refresh may populate
	// tokens), then derive my MRI.
	var myMRI string
	if dryRun {
		if ts, _ := auth.Load(a.State); ts != nil {
			myMRI = ts.MyMRI()
		}
		if myMRI == "" {
			myMRI = "<unresolved: run login>"
		}
	} else {
		client, _, err := a.chatClient(ctx)
		if err != nil {
			return err
		}
		_ = client
		ts, err := auth.Load(a.State)
		if err != nil {
			return err
		}
		myMRI = ts.MyMRI()
		if myMRI == "" {
			return fmt.Errorf("could not determine your user ID. Run `teamsctl login`.")
		}
		if user == myMRI {
			return fmt.Errorf("no self-chat exists (dm-to-self = 400 \"Expected two different MRIs\")")
		}
	}

	theirMRI := user
	displayName := ""
	if !strings.HasPrefix(user, "8:orgid:") {
		searchClient, err := a.searchClient(ctx)
		if err != nil {
			if !dryRun {
				return err
			}
			theirMRI = "<unresolved: run login>"
		} else {
			results, err := api.SearchPeople(ctx, searchClient, user, 5)
			if err != nil && !dryRun {
				return err
			}
			if err == nil {
				if len(results) == 0 {
					return fmt.Errorf("no user found matching '%s'", user)
				}
				// AMBIGUITY LAW: multiple people matches is a hard
				// error — "using first match" once sent to the wrong
				// recipient. Pass the full MRI (8:orgid:…) or a query
				// that matches exactly one person.
				if len(results) > 1 {
					var lines []string
					for i, r := range results {
						lines = append(lines, fmt.Sprintf("  %d. %s (%s) %s",
							i+1, r.DisplayName, r.Email(), r.MRI))
					}
					return fmt.Errorf(
						"multiple people match '%s' — refusing to pick one:\n%s\n"+
							"pass the full MRI (8:orgid:…) of the intended recipient, or a query with a single match",
						user, strings.Join(lines, "\n"))
				}
				if results[0].MRI == "" {
					return fmt.Errorf("match carried no MRI")
				}
				theirMRI = results[0].MRI
				displayName = results[0].DisplayName
			}
		}
	}

	body := api.BuildMessageBody(content, isHTML, nil, nil)
	if dryRun {
		plan := map[string]interface{}{
			"myMRI":    myMRI,
			"theirMRI": theirMRI,
			"message":  message,
			"body":     body,
			"note":     "the 1:1 thread is created on the live run (POST /threads); its full id prints to stderr then",
		}
		if displayName != "" {
			plan["displayName"] = displayName
		}
		return a.printJSONMap(plan)
	}

	fmt.Fprintf(a.Out, "Sending DM to %s...\n", orDefault(displayName, theirMRI))
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	convID, err := api.CreateDMThread(ctx, client, myMRI, theirMRI)
	if err != nil {
		return err
	}
	result, err := api.PostMessage(ctx, client, convID, body)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Sent. Arrival: %s\n", result.Arrival())
	// The fresh 1:1 does not appear in the chat index by name — surface
	// the full id for the follow-up formatted sends.
	fmt.Fprintf(a.Err, "thread id: %s\n", convID)
	return nil
}

func orDefault(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

func (a *App) cmdEdit(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"html", "html-file"}, []string{"dry-run"})
	if err != nil {
		return err
	}
	if len(p.pos) < 2 || len(p.pos) > 3 {
		return fmt.Errorf("usage: edit <chat> <messageId> [message] [--html H|--html-file F] [--dry-run]")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	messageID := p.pos[1]
	hasMsg := len(p.pos) == 3
	message := ""
	if hasMsg {
		message = p.pos[2]
	}
	content, isHTML, err := a.resolveSendContent(message, hasMsg, p.value("html"), p.value("html-file"))
	if err != nil {
		return err
	}
	// ONE content builder shared by dry-run and the wire — dry-run
	// prints exactly what the PUT would carry (plain text wrapped +
	// escaped ONCE, HTML verbatim).
	finalContent := api.BuildMessageContent(content, isHTML)
	if p.boolean("dry-run") {
		return a.printJSONMap(map[string]interface{}{
			"conversationId": convID,
			"messageId":      messageID,
			"body": map[string]string{
				"content":     finalContent,
				"messagetype": "RichText/Html",
				"contenttype": "text",
			},
		})
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	if err := api.EditMessage(ctx, client, convID, messageID, finalContent); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Edited. Message %s (verify by `messages --json` readback).\n", messageID)
	return nil
}

func (a *App) cmdDelete(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: delete <chat> <messageId>")
	}
	convID, err := a.resolveChat(args[0])
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	if err := api.DeleteMessage(ctx, client, convID, args[1]); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Deleted. Message %s (leaves a tombstone row).\n", args[1])
	return nil
}

// ---------------------------------------------------------------------------
// members / find / activity

func (a *App) cmdMembers(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: members <chat>")
	}
	convID, err := a.resolveChat(args[0])
	if err != nil {
		return err
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	members, err := api.GetThreadMembers(ctx, client, convID)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(members))
	for _, m := range members {
		role := m.Role
		if role == "" {
			role = "User"
		}
		rows = append(rows, []string{m.Name(), role, m.MemberType(), m.ID})
	}
	a.renderTable([]string{"Name", "Role", "Type", "MRI"}, rows)
	return nil
}

func (a *App) cmdFind(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"n", "limit"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("usage: find <query>")
	}
	client, err := a.searchClient(ctx)
	if err != nil {
		return err
	}
	results, err := api.SearchPeople(ctx, client, p.pos[0], p.limit(10))
	if err != nil {
		return err
	}
	if len(results) == 0 {
		fmt.Fprintln(a.Out, "No people found.")
		return nil
	}
	rows := make([][]string, 0, len(results))
	for i, r := range results {
		rows = append(rows, []string{
			strconv.Itoa(i + 1), r.DisplayName, r.Email(), r.JobTitle, r.MRI,
		})
	}
	a.renderTable([]string{"#", "Name", "Email", "Title", "MRI"}, rows)
	return nil
}

func (a *App) cmdActivity(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"f", "feed", "n", "limit"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 0 {
		return fmt.Errorf("usage: activity [-f notifications|mentions|calllogs] [-n N]")
	}
	feed := p.value("f", "feed")
	if feed == "" {
		feed = "notifications"
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetActivity(ctx, client, feed, p.limit(20))
	if err != nil {
		return err
	}
	var rows []*format.FormattedMessage
	for i := range result.Messages {
		if row := format.FormatMessage(&result.Messages[i]); row != nil {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		fmt.Fprintln(a.Out, "No activity items.")
		return nil
	}
	for i := len(rows) - 1; i >= 0; i-- {
		fmt.Fprintf(a.Out, "%s %s\n  %s\n\n", rows[i].Time, rows[i].Sender, rows[i].Body)
	}
	return nil
}

// ---------------------------------------------------------------------------
// react

func (a *App) cmdReact(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"msg", "m", "timeout", "t"}, []string{"remove", "r", "headed"})
	if err != nil {
		return err
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return fmt.Errorf("usage: react <chat> [like|heart|laugh|surprised] --msg <id> [--remove]")
	}
	name := "like"
	if len(p.pos) == 2 {
		name = strings.ToLower(p.pos[1])
	}
	if !validReaction(name) {
		return fmt.Errorf("unknown reaction '%s'. Use: like, heart, laugh, surprised", name)
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	// Bootstrap auth FIRST (silent refresh), then derive my MRI.
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	ts, err := auth.Load(a.State)
	if err != nil {
		return err
	}
	myMRI := ts.MyMRI()
	if myMRI == "" {
		return fmt.Errorf("could not determine your user ID. Run `teamsctl login`.")
	}
	// Paged lookup: targets older than the newest window must still be
	// found (200/page × 5 pages).
	result, err := api.GetMessagesForLookup(ctx, client, convID, 200)
	if err != nil {
		return err
	}
	target := format.PickTargetMessage(messagePtrs(result.Messages), p.value("msg", "m"))
	if target == nil {
		if id := p.value("msg", "m"); id != "" {
			return fmt.Errorf(
				"message '%s' not found within the last %d messages scanned of this conversation",
				id, len(result.Messages))
		}
		return fmt.Errorf("no reactable message found in this conversation")
	}
	// Card messages (VN/audio) carry no searchable text — refuse with
	// the lane hint (proven Nov 3 2026). The refusal guard exists for
	// message-location classes; the REST PUT itself works on cards.
	if _, err := format.SearchSnippet(target, 48); err != nil {
		return fmt.Errorf("%v", err)
	}

	remove := p.boolean("remove", "r")
	// Toggle no-ops.
	already := format.HasMyReaction(target, name, myMRI)
	if already && !remove {
		fmt.Fprintf(a.Out, "Already reacted with '%s' on message %s. Nothing to do.\n", name, target.ID)
		return nil
	}
	if !already && remove {
		fmt.Fprintf(a.Out, "No '%s' reaction of yours on message %s. Nothing to do.\n", name, target.ID)
		return nil
	}

	fmt.Fprintf(a.Out, "%s '%s' on message %s...\n",
		map[bool]string{true: "Removing", false: "Adding"}[remove], name, target.ID)

	if err := api.SetReaction(ctx, client, convID, target.ID, name); err != nil {
		return err
	}

	// Readback verify (retry a failed react once before diagnosing —
	// proven law).
	deadline := time.Now().Add(time.Duration(atoiDefault(p.value("timeout", "t"), 30)) * time.Second)
	verified := false
	for !verified && time.Now().Before(deadline) {
		time.Sleep(1500 * time.Millisecond)
		recheck, err := api.GetMessages(ctx, client, convID, 100)
		if err != nil {
			continue
		}
		for i := range recheck.Messages {
			if recheck.Messages[i].ID == target.ID {
				verified = format.HasMyReaction(&recheck.Messages[i], name, myMRI) == !remove
			}
		}
	}
	if !verified {
		return fmt.Errorf("reaction state could not be verified — re-run once before diagnosing")
	}
	fmt.Fprintf(a.Out, "%s %s on message %s (verified).\n",
		map[bool]string{true: "Reaction removed.", false: "Reacted."}[remove], name, target.ID)
	return nil
}

func validReaction(name string) bool {
	switch name {
	case "like", "heart", "laugh", "surprised":
		return true
	}
	return false
}

func messagePtrs(ms []api.Message) []*api.Message {
	out := make([]*api.Message, len(ms))
	for i := range ms {
		out[i] = &ms[i]
	}
	return out
}

// ---------------------------------------------------------------------------
// media / file

func (a *App) cmdMedia(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"o", "out"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return fmt.Errorf("usage: media <chat> [id] -o <file>")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	wantID := ""
	if len(p.pos) == 2 {
		wantID = p.pos[1]
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessagesForLookup(ctx, client, convID, 200)
	if err != nil {
		return err
	}
	var target *api.Message
	var media *format.MediaInfo
	for i := range result.Messages {
		m := &result.Messages[i]
		mm := format.ExtractMedia(m)
		if mm == nil {
			mm = format.ExtractImage(m)
		}
		if mm == nil {
			continue
		}
		if wantID != "" && m.ID != wantID {
			continue
		}
		target, media = m, mm
		break
	}
	if target == nil {
		if wantID != "" {
			return fmt.Errorf("no media message with id %s (within the last %d messages scanned)", wantID, len(result.Messages))
		}
		return fmt.Errorf("no media messages found (within the last %d messages scanned)", len(result.Messages))
	}
	// The AMS object URL fetches with the plain ic3 Bearer — and ONLY
	// on allowlisted AMS hosts (message-supplied URLs must never
	// exfiltrate the token).
	token, err := auth.TokenOrRefresh(ctx, a.State, a.Port, "ic3")
	if err != nil {
		return err
	}
	resp, err := api.MediaGet(ctx, token, media.URL)
	if err != nil {
		return err
	}
	if resp.StatusCode == 403 || resp.StatusCode == 401 {
		return fmt.Errorf("download failed: HTTP %d (token or object link no longer valid)", resp.StatusCode)
	}
	if !resp.OK() {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	ext := "mp4"
	switch {
	case strings.Contains(ct, "webm"):
		ext = "webm"
	case strings.Contains(ct, "jpeg"), strings.Contains(ct, "jpg"):
		ext = "jpg"
	case strings.Contains(ct, "png"):
		ext = "png"
	}
	out := p.value("o", "out")
	if out == "" {
		out = "teams-media-" + target.ID + "." + ext
	}
	if err := os.WriteFile(out, resp.Body, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Saved %s (%d bytes, %s).\n", out, len(resp.Body), media.Duration)
	return nil
}

func (a *App) cmdFile(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"o", "out"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return fmt.Errorf("usage: file <chat> [match] -o <file>")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	match := ""
	if len(p.pos) == 2 {
		match = p.pos[1]
	}
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.GetMessagesForLookup(ctx, client, convID, 200)
	if err != nil {
		return err
	}
	var target *api.Message
	var file *format.FileInfo
	for i := range result.Messages {
		m := &result.Messages[i]
		f := format.ExtractFile(m)
		if f == nil {
			continue
		}
		if match != "" && m.ID != match &&
			!strings.Contains(strings.ToLower(f.FileName), strings.ToLower(match)) {
			continue
		}
		target, file = m, f
		break
	}
	if target == nil {
		if match != "" {
			return fmt.Errorf("no file matching '%s' (within the last %d messages scanned)", match, len(result.Messages))
		}
		return fmt.Errorf("no file messages found (within the last %d messages scanned)", len(result.Messages))
	}
	fmt.Fprintf(a.Out, "File: %s\n", file.FileName)
	if file.URL == "" {
		return fmt.Errorf("no download URL on this message")
	}
	// tempauth links are pre-authed (NO credentials attached); they
	// expire ~1h after send — a 403 means the sender must re-share
	// (fresh org-scoped shares can also 403 without the tenant
	// session; the browser lane is the fallback).
	resp, err := api.PlainDownload(ctx, file.URL)
	if err != nil {
		return err
	}
	if resp.StatusCode == 403 {
		return fmt.Errorf("download failed: HTTP 403 (tempauth link likely EXPIRED - ask the sender to re-send the file)")
	}
	if !resp.OK() {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	out := p.value("o", "out")
	if out == "" {
		out = sanitizeFilename(file.FileName)
	}
	if err := os.WriteFile(out, resp.Body, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Saved %s (%d bytes).\n", out, len(resp.Body))
	return nil
}

func sanitizeFilename(name string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', '?', '%', '*', ':', '|', '"', '<', '>':
			return '_'
		}
		return r
	}, name)
}

// ---------------------------------------------------------------------------
// send-voice / send-file

func (a *App) cmdSendVoice(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"d", "duration"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return fmt.Errorf("usage: send-voice <chat> <file.mp4> [-d seconds]")
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	audio, err := os.ReadFile(p.pos[1])
	if err != nil {
		return err
	}
	token, err := auth.TokenOrRefresh(ctx, a.State, a.Port, "ic3")
	if err != nil {
		return err
	}
	// orgid = the user's oid claim from the ic3 JWT (the fork hardcoded
	// it; deriving the same value keeps secrets out of source).
	claims, err := auth.JWTClaims(token)
	if err != nil {
		return fmt.Errorf("ic3 token not decodable: %v", err)
	}
	oid, _ := claims["oid"].(string)
	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	result, err := api.SendVoiceMessage(ctx, client, api.VoiceOptions{
		Token:           token,
		OrgID:           oid,
		DurationSeconds: atoiDefault(p.value("d", "duration"), config.DefaultVoiceNoteDuration),
	}, convID, audio)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Voice note sent. Arrival: %s\n", result.Arrival())
	return nil
}

func (a *App) cmdSendFile(ctx context.Context, args []string) error {
	p, err := parseArgs(args, []string{"caption", "link-scope", "scope"}, []string{"dry-run", "headed"})
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return fmt.Errorf("usage: send-file <chat> <file> [--caption c] [--link-scope org|anon] [--dry-run]")
	}
	scopeStr := p.value("link-scope", "scope")
	if scopeStr == "" {
		scopeStr = "organization"
	}
	scope := api.ParseLinkScope(scopeStr)
	if scope == nil {
		return fmt.Errorf("invalid --link-scope '%s'. Use organization or anonymous", scopeStr)
	}
	file := p.pos[1]
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("not a file: '%s'", file)
	}
	if st.Size() > api.MaxSimpleUploadBytes {
		return fmt.Errorf("file is %d bytes; send-file supports up to %d bytes",
			st.Size(), api.MaxSimpleUploadBytes)
	}
	fileName, err := api.UploadFileName(file)
	if err != nil {
		return err
	}
	convID, err := a.resolveChat(p.pos[0])
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	// --dry-run: NO network at all — token peeked from env/cache only.
	if p.boolean("dry-run") {
		plan := a.buildSendFilePlan(convID, file, fileName, st.Size(), *scope, p.value("caption"))
		return a.printJSONMap(plan)
	}

	client, _, err := a.chatClient(ctx)
	if err != nil {
		return err
	}
	spToken, host, source, err := a.oneDriveToken(ctx, p.boolean("headed"))
	if err != nil {
		return err
	}
	site, err := api.DeriveOneDriveSite(spToken, host)
	if err != nil {
		return fmt.Errorf("%s nothing was uploaded", err)
	}
	fmt.Fprintf(a.Err, "OneDrive site %s (token: %s)\n", site.SiteURL, source)

	result, err := api.SendFile(ctx, client, convID, site, spToken, fileName, data,
		*scope, p.value("caption"), func(r api.StageReceipt) {
			fmt.Fprintf(a.Err, "[%s] %s\n", r.Stage, r.Receipt)
		})
	if err != nil {
		var se *api.StageError
		if errorsAs(err, &se) {
			fmt.Fprintf(a.Err, "Stage '%s' FAILED: %v\n", se.Stage, se.Err)
			done := []string{}
			for _, r := range se.Completed {
				done = append(done, r.Stage+": "+r.Receipt)
			}
			completed := "none"
			if len(done) > 0 {
				completed = strings.Join(done, ", ")
			}
			fmt.Fprintf(a.Err, "Succeeded: %s\n", completed)
			if len(se.Completed) > 0 {
				fmt.Fprintf(a.Err,
					"the file/link above was created but not posted; remove it from OneDrive (%s) if unwanted\n",
					api.ChatFilesFolder)
			}
		}
		return err
	}
	fmt.Fprintf(a.Out, "Sent. Arrival: %s\n", result.Arrival)
	fmt.Fprintf(a.Out, "Share URL: %s\n", result.ShareURL)
	return nil
}

func errorsAs(err error, target **api.StageError) bool {
	se, ok := err.(*api.StageError)
	if ok {
		*target = se
	}
	return ok
}

// oneDriveToken resolves the OneDrive bearer: env TEAMS_SP_TOKEN →
// cached *-my.sharepoint.com entry → CDP profile MSAL scan → CDP /_api/
// interception (the fork's 4-rung ladder).
func (a *App) oneDriveToken(ctx context.Context, headed bool) (token, host, source string, err error) {
	if env := strings.TrimSpace(os.Getenv("TEAMS_SP_TOKEN")); env != "" {
		return env, "", "env", nil
	}
	ts, lerr := auth.Load(a.State)
	if lerr != nil {
		return "", "", "", lerr
	}
	if ts != nil {
		for h, e := range ts.SharePoint {
			if strings.HasSuffix(h, "-my.sharepoint.com") && !e.Expired() {
				return e.Secret, h, "cache", nil
			}
		}
	}
	scanHost, scanToken := auth.ScanProfileForOneDrive(ctx, a.State, a.Port, headed)
	if scanToken != "" && scanHost != "" {
		final, err := auth.Update(a.State, func(st *auth.TokenStore) {
			st.SetSharePointToken(scanHost, scanToken)
		})
		if err != nil {
			return "", "", "", err
		}
		_ = final
		return scanToken, scanHost, "profile", nil
	}
	if scanHost == "" && ts != nil {
		for h := range ts.SharePoint {
			if strings.HasSuffix(h, "-my.sharepoint.com") {
				scanHost = h
				break
			}
		}
	}
	if scanHost == "" {
		return "", "", "", fmt.Errorf(
			"could not obtain a OneDrive (SharePoint) token. Set TEAMS_SP_TOKEN or re-run `teamsctl login`. Nothing was uploaded")
	}
	tok, err := auth.SharePointTokenOrAcquire(ctx, a.State, a.Port, scanHost,
		"https://"+scanHost+"/_layouts/15/onedrive.aspx")
	if err != nil {
		return "", "", "", fmt.Errorf(
			"could not obtain a OneDrive (SharePoint) token. Set TEAMS_SP_TOKEN or re-run `teamsctl login`. Nothing was uploaded")
	}
	return tok, scanHost, "intercept", nil
}

// buildSendFilePlan is the offline --dry-run plan (no network).
func (a *App) buildSendFilePlan(convID, path, fileName string, size int64, scope api.LinkScope, caption string) map[string]interface{} {
	var site *api.OneDriveSite
	if env := strings.TrimSpace(os.Getenv("TEAMS_SP_TOKEN")); env != "" {
		site, _ = api.DeriveOneDriveSite(env, "")
	}
	if site == nil {
		if ts, _ := auth.Load(a.State); ts != nil {
			for h, e := range ts.SharePoint {
				if strings.HasSuffix(h, "-my.sharepoint.com") && !e.Expired() {
					site, _ = api.DeriveOneDriveSite(e.Secret, h)
					break
				}
			}
		}
	}
	base := "<post-upload>"
	var siteOut interface{} = "not derivable offline (no TEAMS_SP_TOKEN or cached OneDrive token)"
	if site != nil {
		base = site.Base
		siteOut = map[string]string{"host": site.Host, "base": site.Base}
	}
	fileObj := api.BuildFileObject(api.FileObjectInput{
		FileName:         fileName,
		Base:             base,
		ListItemUniqueID: "<post-upload>",
		ListID:           "<post-upload>",
		SiteID:           "<post-upload>",
		ShareURL:         "<post-upload>",
		ShareID:          "<post-upload>",
		Scope:            scope,
	})
	body := api.BuildFileMessageBody([]api.FileObject{fileObj}, caption)
	return map[string]interface{}{
		"conversationId": convID,
		"site":           siteOut,
		"file": map[string]interface{}{
			"path":     path,
			"name":     fileName,
			"size":     size,
			"fileType": api.FileExtension(fileName),
			"note":     "the server may rename on conflict; the returned name is used",
		},
		"upload": map[string]interface{}{
			"method": "PUT",
			"path": "/_api/v2.1/drive/root:/" +
				api.EncodePathSegments(api.ChatFilesFolder, fileName) +
				":/content?@name.conflictBehavior=rename",
		},
		"linkScope":       string(scope),
		"permissionScope": api.PermissionScopeFor(scope),
		"body":            body,
	}
}

// sinceMinMs is the smallest plausible epoch-MILLISECONDS --since
// value: 1e11 ms = 1973-03-10. Anything smaller is seconds-scale (any
// plausible epoch-seconds value) or garbage — it would silently match
// EVERY message (filter nothing) and once meant a no-op flag.
const sinceMinMs = 100_000_000_000

// parseSinceFlag validates --since: absent = no filter; present =
// epoch MILLISECONDS (int64, >= sinceMinMs — 1e11 exactly passes).
// Explicit empty (`--since ""` / `--since=`), non-numeric values, and
// seconds-scale values are LOUD *usageError (exit 2, consistent with
// --tz) — never a silently-ignored value.
func parseSinceFlag(v string, present bool) (ms int64, ok bool, err error) {
	if !present {
		return 0, false, nil
	}
	if v == "" {
		return 0, false, &usageError{fmt.Errorf(
			"invalid --since \"\": value required (epoch milliseconds, e.g. --since 1794295142543)")}
	}
	n, perr := strconv.ParseInt(v, 10, 64)
	if perr != nil {
		return 0, false, &usageError{fmt.Errorf(
			"invalid --since %q: epoch milliseconds expected (e.g. --since 1794295142543)", v)}
	}
	if n < sinceMinMs {
		return 0, false, &usageError{fmt.Errorf(
			"invalid --since %d: epoch MILLISECONDS expected — seconds? multiply by 1000", n)}
	}
	return n, true, nil
}

func mustJSON(v interface{}) json.RawMessage {
	raw, err := marshalNoEscape(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return raw
}
