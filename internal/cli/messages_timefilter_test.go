package cli

// Red-first contract tests for the messages time-filter fail-loud fix
// (dispatch INB-c98e0a75): `pont messages --after/--before` with a value
// that does not parse as RFC3339 must be a loud USAGE error (exit 2)
// naming the RFC3339 form and the rejected value — and must NOT emit the
// unfiltered rows a dropped filter used to print. Reuses the offline,
// synthetic contract fixture store (unauthenticated, so no command under
// test can reach the network or the live store).
import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sinjab/pont/internal/store"
)

// runMessagesCmd executes the root command in-process against the fixture
// store and returns (stdout, error). It is runFixtureCmd's error-path
// sibling: runFixtureCmd fails the test on any command error, which would
// hide exactly the assertions these tests exist to make.
func runMessagesCmd(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	resetFlagGlobals()
	// Cobra keeps per-flag Changed state AND cobra-owned flag values across
	// in-process Executes; mirror process-per-command semantics (the same
	// resets as runAtDir). The value reset matters for flags no package
	// variable holds: a `--help` run leaves the command's implicit help flag
	// set, and every later run through this helper would print help.
	resetAllCommandFlags()
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})

	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	rErr, wErr, _ := os.Pipe()
	os.Stdout, os.Stderr = wOut, wErr

	SetStoreDir(dir)
	rootCmd.SetArgs(args)
	cmdErr := Execute()

	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	_, _ = io.ReadAll(rErr)

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, rOut)
	return buf.String(), cmdErr
}

// unmarshalMessageRows proves the output contract callers rely on: the
// whole stdout is ONE pretty-printed JSON array document.
func unmarshalMessageRows(out string) ([]map[string]any, error) {
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("stdout is not one JSON array: %w\n%s", err, out)
	}
	return rows, nil
}

func messageRowIDs(rows []map[string]any) []string {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = fmt.Sprint(r["id"])
	}
	return ids
}

// (a) a valid RFC3339 value filters: each bound alone narrows the fixture
// chat (two rows) to exactly one row, through the real CLI call site.
func TestMessagesTimeFilterValidRFC3339(t *testing.T) {
	dir := buildFixtureStore(t)

	after, err := runMessagesCmd(t, dir, "messages", fixtureChatNamed,
		"--format", "json", "--after", "2026-10-01T09:00:30Z")
	if err != nil {
		t.Fatalf("valid --after: %v", err)
	}
	rows, err := unmarshalMessageRows(after)
	if err != nil {
		t.Fatalf("valid --after: %v", err)
	}
	if got := messageRowIDs(rows); strings.Join(got, " ") != "3EB0FIX0002" {
		t.Errorf("--after 09:00:30Z: ids %v, want [3EB0FIX0002]", got)
	}

	before, err := runMessagesCmd(t, dir, "messages", fixtureChatNamed,
		"--format", "json", "--before", "2026-10-01T09:00:30Z")
	if err != nil {
		t.Fatalf("valid --before: %v", err)
	}
	rows, err = unmarshalMessageRows(before)
	if err != nil {
		t.Fatalf("valid --before: %v", err)
	}
	if got := messageRowIDs(rows); strings.Join(got, " ") != "3EB0FIX0001" {
		t.Errorf("--before 09:00:30Z: ids %v, want [3EB0FIX0001]", got)
	}
}

// (b) an invalid value is a loud usage error and runs NO unfiltered query:
// exit 2, the typed store error, a message naming the rejected value and
// the expected RFC3339 form, and EMPTY stdout — the unfiltered chat would
// have printed its two rows.
func TestMessagesTimeFilterInvalidFailsLoud(t *testing.T) {
	dir := buildFixtureStore(t)

	for _, flag := range []string{"--after", "--before"} {
		t.Run(flag, func(t *testing.T) {
			out, err := runMessagesCmd(t, dir, "messages", fixtureChatNamed,
				"--format", "json", flag, "2026-12-03 01:01:57")
			if err == nil {
				t.Fatalf("invalid %s was silently accepted; stdout: %s", flag, out)
			}
			if out != "" {
				t.Errorf("unfiltered query ran — stdout emitted %d bytes: %.80s", len(out), out)
			}
			if code := ExitCode(err); code != 2 {
				t.Errorf("ExitCode = %d, want 2 (usage error)", code)
			}
			var invalid *store.InvalidTimeFilterError
			if !errors.As(err, &invalid) {
				t.Fatalf("want *store.InvalidTimeFilterError, got %T: %v", err, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "2026-12-03 01:01:57") {
				t.Errorf("error does not name the rejected value: %s", msg)
			}
			if !strings.Contains(msg, "RFC3339") {
				t.Errorf("error does not name the expected RFC3339 form: %s", msg)
			}
		})
	}
}

func TestSearchInvalidTimeframeExitsTwo(t *testing.T) {
	dir := buildFixtureStore(t)
	out, err := runMessagesCmd(t, dir, "search", "invoice", "--format", "json", "--timeframe", "bogus_preset")
	if err == nil {
		t.Fatalf("invalid --timeframe was accepted; stdout: %s", out)
	}
	if out != "" {
		t.Errorf("invalid --timeframe emitted stdout: %q", out)
	}
	if code := ExitCode(err); code != 2 {
		t.Errorf("search --timeframe bogus_preset ExitCode = %d, want 2 (err: %v)", code, err)
	}
}
