// root_test.go — arg parsing, send-source laws, global flag handling.
package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newCtx() context.Context { return context.Background() }

func TestParseArgsValueAndBoolFlags(t *testing.T) {
	p, err := parseArgs(
		[]string{"19:abc", "--json", "-n", "5", "--html-file", "/tmp/f.html", "--dry-run"},
		[]string{"n", "html", "html-file"}, []string{"json", "dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.boolean("json") || !p.boolean("dry-run") {
		t.Errorf("bool flags: %v", p.bools)
	}
	if p.value("n") != "5" {
		t.Errorf("short value flag: %q", p.value("n"))
	}
	if p.value("html-file") != "/tmp/f.html" {
		t.Errorf("long value flag: %q", p.value("html-file"))
	}
	if len(p.pos) != 1 || p.pos[0] != "19:abc" {
		t.Errorf("positionals: %v", p.pos)
	}
}

// `--html -` (stdin) must survive — "-" is a VALUE, not a flag.
func TestParseArgsDashValue(t *testing.T) {
	p, err := parseArgs([]string{"chat", "--html", "-"}, []string{"html"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.value("html") != "-" {
		t.Errorf("dash value: %q", p.value("html"))
	}
	if len(p.pos) != 1 {
		t.Errorf("positional consumed: %v", p.pos)
	}
}

// W1.1: a value flag with no value (next arg is a known flag or a
// `--anything`) is a LOUD error — a swallowed `--dry-run` used to
// become the flag's value and the send went LIVE.
func TestParseArgsRejectsFlagAsValue(t *testing.T) {
	cases := [][]string{
		{"chat", "--html", "--dry-run"},
		{"chat", "--html", "--anything"},
		{"chat", "--caption", "--dry-run"},
		{"chat", "-n", "--json"},
		{"chat", "--html"}, // value flag at end of args
	}
	for _, args := range cases {
		_, err := parseArgs(args, []string{"n", "html", "caption"}, []string{"json", "dry-run"})
		if err == nil {
			t.Errorf("parseArgs(%v) must reject a flag-shaped value", args)
		} else if !strings.Contains(err.Error(), "requires a value") {
			t.Errorf("error must say what is wrong: %v", err)
		}
	}
	// The inline form is the escape hatch for literal dash values.
	p, err := parseArgs([]string{"chat", "--html=--dry-run"}, []string{"html"}, nil)
	if err != nil || p.value("html") != "--dry-run" {
		t.Errorf("inline = form must accept flag-shaped values: %v %v", p, err)
	}
}

func TestParseArgsInlineEquals(t *testing.T) {
	p, err := parseArgs([]string{"--n=5"}, []string{"n"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.value("n") != "5" {
		t.Errorf("inline: %q", p.value("n"))
	}
}

func TestParseGlobals(t *testing.T) {
	app, rest := parseGlobals([]string{"chats", "--state-dir", "/tmp/st", "--cdp-port", "9400"})
	if app.State.Dir != "/tmp/st" || app.Port != 9400 {
		t.Errorf("globals: %q %d", app.State.Dir, app.Port)
	}
	if len(rest) != 1 || rest[0] != "chats" {
		t.Errorf("rest: %v", rest)
	}
	// Env fallback.
	t.Setenv("TEAMSCTL_STATE_DIR", "/tmp/envst")
	app2, _ := parseGlobals([]string{"chats"})
	if app2.State.Dir != "/tmp/envst" {
		t.Errorf("env state dir: %q", app2.State.Dir)
	}
	// Default: NEVER ~/.teams-cli (the live fork's runtime state) —
	// with the env var cleared for this check.
	t.Setenv("TEAMSCTL_STATE_DIR", "")
	app3, _ := parseGlobals(nil)
	if strings.Contains(app3.State.Dir, ".teams-cli") {
		t.Errorf("default state dir must not touch the live fork: %q", app3.State.Dir)
	}
	if app3.Port == 0 {
		t.Error("default port")
	}
}

// Profile override pins the Chrome profile path.
func TestProfileOverride(t *testing.T) {
	app, _ := parseGlobals([]string{"login", "--profile", "/tmp/prof"})
	if app.State.BrowserProfilePath() != "/tmp/prof" {
		t.Errorf("profile override: %q", app.State.BrowserProfilePath())
	}
}

func testApp(t *testing.T) *App {
	t.Helper()
	app, _ := parseGlobals([]string{"--state-dir", t.TempDir()})
	app.Out = &strings.Builder{}
	app.Err = &strings.Builder{}
	return app
}

// The ONE-SOURCE law: <message>, --html, --html-file are mutually
// exclusive; nothing to send = error.
func TestResolveSendContentLaws(t *testing.T) {
	app := testApp(t)

	if _, _, err := app.resolveSendContent("x", true, "<b>x</b>", "f.html"); err == nil ||
		!strings.Contains(err.Error(), "only one") {
		t.Errorf("two sources must fail: %v", err)
	}
	if _, _, err := app.resolveSendContent("x", true, "<b>x</b>", ""); err == nil {
		t.Error("message + --html must fail")
	}
	if _, _, err := app.resolveSendContent("", false, "", ""); err == nil ||
		!strings.Contains(err.Error(), "Nothing to send") {
		t.Errorf("nothing must fail: %v", err)
	}

	content, isHTML, err := app.resolveSendContent("hi", true, "", "")
	if err != nil || isHTML || content != "hi" {
		t.Errorf("plain: %q %v %v", content, isHTML, err)
	}
	content, isHTML, err = app.resolveSendContent("", false, "<b>hi</b>", "")
	if err != nil || !isHTML || content != "<b>hi</b>" {
		t.Errorf("html: %q %v %v", content, isHTML, err)
	}

	// --html-file reads the file verbatim.
	f := filepath.Join(t.TempDir(), "body.html")
	if err := os.WriteFile(f, []byte("<div><p>x</p></div>"), 0o644); err != nil {
		t.Fatal(err)
	}
	content, isHTML, err = app.resolveSendContent("", false, "", f)
	if err != nil || !isHTML || content != "<div><p>x</p></div>" {
		t.Errorf("html-file: %q %v %v", content, isHTML, err)
	}
}

func TestUsageAndUnknownCommand(t *testing.T) {
	app := testApp(t)
	if err := dispatch(newCtx(), app, "help", nil); err != nil {
		t.Errorf("help: %v", err)
	}
	if !strings.Contains(app.Out.(*strings.Builder).String(), "messages <chat>") {
		t.Error("usage must document messages")
	}
	err := dispatch(newCtx(), app, "bogus", nil)
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown: %v", err)
	}
}

// W2.25: a full (":"-bearing) id passes through WITHOUT loading the
// chat index — a corrupt/absent last_chats.json must never block it.
func TestResolveChatFullIDNoIndex(t *testing.T) {
	app := testApp(t)
	// Poison the index: garbage content.
	if err := os.MkdirAll(app.State.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.State.ChatIndexPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	full := "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2"
	got, err := app.resolveChat(full)
	if err != nil || got != full {
		t.Errorf("full id must pass through without the index: %q %v", got, err)
	}
	// Short ids still need the (loadable) index.
	if _, err := app.resolveChat("aaaa"); err == nil {
		t.Error("short id with a corrupt index must fail (index read)")
	}
}
