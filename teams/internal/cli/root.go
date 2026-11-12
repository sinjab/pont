// Package cli implements the teamsctl command surface (full parity
// with the teams-cli fork's integration branch, e08b507).
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/sinjab/pont/teams/internal/api"
	"github.com/sinjab/pont/teams/internal/auth"
	"github.com/sinjab/pont/teams/internal/config"
	"github.com/sinjab/pont/teams/internal/resolver"
)

// usageError marks a command-line USAGE mistake (bad flag value, bad
// zone name) — Main exits 2 for it, distinct from runtime failures'
// exit 1, so callers can distinguish "fix the invocation" from
// "retry later".
type usageError struct{ err error }

func (e *usageError) Error() string { return e.err.Error() }
func (e *usageError) Unwrap() error { return e.err }

// App carries resolved globals for the command implementations.
type App struct {
	State *config.State
	Port  int
	Out   io.Writer
	Err   io.Writer

	// chatsvcBase, when set, overrides the region-derived chatsvc base
	// (tests point it at a mock server).
	chatsvcBase string
	// searchBase, likewise, for the people-search client (tests must
	// never reach substrate.office.com).
	searchBase string
}

// Main is the entry point; returns the process exit code.
func Main(args []string) int {
	app, rest := parseGlobals(args)
	cmd := ""
	var cmdArgs []string
	if len(rest) > 0 {
		cmd = rest[0]
		cmdArgs = rest[1:]
	}

	if app.Out == nil {
		app.Out = os.Stdout
	}
	if app.Err == nil {
		app.Err = os.Stderr
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := dispatch(ctx, app, cmd, cmdArgs)
	if err != nil {
		fmt.Fprintln(app.Err, err.Error())
		var ue *usageError
		if errors.As(err, &ue) {
			return 2
		}
		return 1
	}
	return 0
}

// parseGlobals extracts the global flags (--state-dir, --cdp-port,
// --profile) from anywhere in the arg list and resolves the state.
func parseGlobals(args []string) (*App, []string) {
	var stateDir, port, profile string
	var rest []string
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--state-dir" && i+1 < len(args):
			stateDir = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--state-dir="):
			stateDir = strings.TrimPrefix(a, "--state-dir=")
			i++
		case a == "--cdp-port" && i+1 < len(args):
			port = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--cdp-port="):
			port = strings.TrimPrefix(a, "--cdp-port=")
			i++
		case a == "--profile" && i+1 < len(args):
			profile = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--profile="):
			profile = strings.TrimPrefix(a, "--profile=")
			i++
		default:
			rest = append(rest, a)
			i++
		}
	}
	st := config.ResolveState(stateDir)
	if profile != "" {
		// Custom Chrome profile (e.g. pointing at the fork's profile for
		// a phase-2 shadow harvest — operator-gated).
		st.SetBrowserProfileOverride(profile)
	}
	return &App{State: st, Port: config.CDPPort(port)}, rest
}

// chatClient bootstraps the chatsvc client (ic3 token with silent
// refresh + region).
func (a *App) chatClient(ctx context.Context) (*api.Client, *auth.TokenStore, error) {
	tok, err := auth.TokenOrRefresh(ctx, a.State, a.Port, "ic3")
	if err != nil {
		return nil, nil, err
	}
	ts, err := auth.Load(a.State)
	if err != nil {
		return nil, nil, err
	}
	client := api.NewChatClient(tok, ts.RegionOrDefault())
	if a.chatsvcBase != "" {
		client.BaseURL = a.chatsvcBase
	}
	return client, ts, nil
}

// searchClient bootstraps the people-search client.
func (a *App) searchClient(ctx context.Context) (*api.Client, error) {
	tok, err := auth.TokenOrRefresh(ctx, a.State, a.Port, "search")
	if err != nil {
		return nil, err
	}
	client := api.NewSearchClient(tok)
	if a.searchBase != "" {
		client.BaseURL = a.searchBase
	}
	return client, nil
}

// resolveChat applies the resolver laws against the chat index. LAW 1
// first: a full (":"-bearing) id passes through WITHOUT touching the
// index — a malformed or missing cache must never block a recorded
// full id.
func (a *App) resolveChat(idOrShort string) (string, error) {
	if strings.Contains(idOrShort, ":") {
		return idOrShort, nil
	}
	chats, err := resolver.LoadIndex(a.State.Dir)
	if err != nil {
		return "", err
	}
	return resolver.Resolve(idOrShort, chats)
}

// printJSONMap emits exactly one JSON document (2-space indented) for a
// Go value; writer errors propagate (a truncated document must not
// exit 0).
func (a *App) printJSONMap(v interface{}) error {
	return a.printJSONRaw(mustJSON(v))
}

// printRawArray emits the TOP-LEVEL ARRAY of raw API items — the
// fixture/`--json` contract shape. Each item's original bytes are
// preserved (the marshaler only canonicalizes whitespace).
func (a *App) printRawArray(items []json.RawMessage) error {
	return a.printJSONRaw(json.RawMessage(mustJSON(items)))
}

// marshalNoEscape marshals WITHOUT Go's default HTML escaping — the
// fixtures carry raw `<div>` in message content and JSON.stringify
// (the fork's printer) does not escape either; \u003c soup would break
// byte-parity and readability.
func marshalNoEscape(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Encode appends a newline; Marshal semantics = without it.
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (a *App) printJSONRaw(raw json.RawMessage) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(a.Out, buf.String()); err != nil {
		return err
	}
	return nil
}

// renderTable prints aligned columns (plain text — machine-parseable,
// no ANSI).
func (a *App) renderTable(headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = runeLen(h)
	}
	for _, r := range rows {
		for i, c := range r {
			if i < len(widths) && runeLen(c) > widths[i] {
				widths[i] = runeLen(c)
			}
		}
	}
	line := func(cells []string) {
		parts := make([]string, len(headers))
		for i := range headers {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			pad := widths[i] - runeLen(c)
			if pad < 0 {
				pad = 0
			}
			parts[i] = c + strings.Repeat(" ", pad)
		}
		fmt.Fprintln(a.Out, strings.Join(parts, "  "))
	}
	line(headers)
	sep := make([]string, len(headers))
	for i := range headers {
		sep[i] = strings.Repeat("-", widths[i])
	}
	line(sep)
	for _, r := range rows {
		line(r)
	}
}

func runeLen(s string) int { return len([]rune(s)) }

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// resolveSendContent decides what send/edit posts: the positional text
// (plain) or caller-owned HTML from --html/--html-file. Exactly ONE
// source is allowed (fork resolveSendContent).
func (a *App) resolveSendContent(message string, hasMessage bool, htmlOpt, htmlFile string) (content string, isHTML bool, err error) {
	var sources []string
	if hasMessage {
		sources = append(sources, "<message>")
	}
	if htmlOpt != "" {
		sources = append(sources, "--html")
	}
	if htmlFile != "" {
		sources = append(sources, "--html-file")
	}
	if len(sources) > 1 {
		return "", false, fmt.Errorf(
			"Use only one of <message>, --html, --html-file (got %s).",
			strings.Join(sources, ", "))
	}
	if htmlFile != "" {
		raw, err := os.ReadFile(htmlFile)
		if err != nil {
			return "", false, err
		}
		return string(raw), true, nil
	}
	if htmlOpt != "" {
		if htmlOpt == "-" {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return "", false, err
			}
			return string(raw), true, nil
		}
		return htmlOpt, true, nil
	}
	if !hasMessage {
		return "", false, fmt.Errorf("Nothing to send: give <message>, --html or --html-file.")
	}
	return message, false, nil
}
