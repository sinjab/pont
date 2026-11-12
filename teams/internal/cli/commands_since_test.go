// commands_since_test.go — `messages --since <epoch-ms>` end to end
// (table + --json): only messages whose originalarrivaltime >= the
// epoch are EMITTED. Default (no flag) stays byte-for-byte current
// behavior.
//
// RED-FIRST receipts: Nov 9 2026 (39 no-fact dispositions in one
// close) and Nov 12 2026 twice (40 historical ids registered NEW on a
// first pull of an old DM) — first-ingest history floods.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sinceBoundary is exactly message 1784295142543's originalarrivaltime
// (2026-11-10T07:19:02.543Z) from teams/testdata/messages-sample.json.
// The fixture straddles it: two messages older, four at-or-after.
func sinceBoundary(t *testing.T) string {
	t.Helper()
	ms := time.Date(2026, time.November, 10, 7, 19, 2, 543*int(time.Millisecond), time.UTC).UnixMilli()
	if ms != 1794295142543 {
		t.Fatalf("boundary drifted: %d", ms)
	}
	return fmt.Sprint(ms)
}

func sinceApp(t *testing.T) *App {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "messages-sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("startTime") != "" {
			_, _ = io.WriteString(w, `{"messages":[]}`)
			return
		}
		fmt.Fprintf(w, `{"messages":%s,"_metadata":{"syncState":""}}`, fixture)
	})
	return app
}

var sinceKeptIDs = []string{"1784297141615", "1784296694406", "1784296455705", "1784295142543"}
var sinceDroppedIDs = []string{"1784294981086", "1784292322912"}

// Table path: pre-epoch rows disappear, boundary row stays, at-or-after
// rows stay.
func TestMessagesSinceFiltersTable(t *testing.T) {
	app := sinceApp(t)
	err := dispatch(newCtx(), app, "messages", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--since", sinceBoundary(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := outOf(app)
	// Boundary + later render (07:19 boundary row INCLUDED).
	for _, want := range []string{"2026-11-10 07:19", "2026-11-10 07:40", "2026-11-10 07:44", "2026-11-10 07:52"} {
		if !strings.Contains(out, want) {
			t.Errorf("kept row time %s missing from table:\n%s", want, out)
		}
	}
	// Pre-epoch rows gone.
	for _, gone := range []string{"2026-11-10 06:32", "2026-11-10 07:16"} {
		if strings.Contains(out, gone) {
			t.Errorf("pre-epoch row %s must not render:\n%s", gone, out)
		}
	}
}

// --json path: same filter, newest-first order preserved, exact ids.
func TestMessagesSinceFiltersJSON(t *testing.T) {
	app := sinceApp(t)
	err := dispatch(newCtx(), app, "messages", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--since", sinceBoundary(t), "--json",
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(outOf(app))), &got); err != nil {
		t.Fatalf("output not a JSON array: %s", outOf(app))
	}
	if len(got) != len(sinceKeptIDs) {
		t.Fatalf("got %d items, want %d (boundary inclusive)", len(got), len(sinceKeptIDs))
	}
	for i, m := range got {
		if m["id"] != sinceKeptIDs[i] {
			t.Errorf("item %d: id %v != %v (newest-first order preserved)", i, m["id"], sinceKeptIDs[i])
		}
	}
}

// Boundary equality, explicitly: a message EXACTLY at the epoch is
// emitted; 1ms earlier is not.
func TestMessagesSinceBoundaryInclusive(t *testing.T) {
	boundary, err := time.Parse(time.RFC3339, "2026-11-10T07:19:02.5430000Z")
	if err != nil {
		t.Fatal(err)
	}
	base := "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2"

	app := sinceApp(t)
	if err := dispatch(newCtx(), app, "messages", []string{base, "--since", fmt.Sprint(boundary.UnixMilli()), "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outOf(app), `"id": "1784295142543"`) {
		t.Errorf("boundary-equal message must be emitted:\n%s", outOf(app))
	}

	app2 := sinceApp(t)
	oneMsEarlier := boundary.UnixMilli() + 1
	if err := dispatch(newCtx(), app2, "messages", []string{base, "--since", fmt.Sprint(oneMsEarlier), "--json"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outOf(app2), `"id": "1784295142543"`) {
		t.Errorf("message 1ms before the epoch must be dropped:\n%s", outOf(app2))
	}
}

// Default (no --since): ALL fixture messages emitted, both paths.
func TestMessagesSinceDefaultUnchanged(t *testing.T) {
	base := "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2"

	app := sinceApp(t)
	if err := dispatch(newCtx(), app, "messages", []string{base, "--json"}); err != nil {
		t.Fatal(err)
	}
	var got []map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(outOf(app))), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("no-flag default must emit all 6 fixture messages, got %d", len(got))
	}

	app2 := sinceApp(t)
	if err := dispatch(newCtx(), app2, "messages", []string{base}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outOf(app2), "2026-11-10 06:32") {
		t.Errorf("no-flag default must keep the oldest row:\n%s", outOf(app2))
	}
}

// A non-numeric --since is a loud error, never a silent no-op.
func TestMessagesSinceInvalidRejected(t *testing.T) {
	app := sinceApp(t)
	err := dispatch(newCtx(), app, "messages", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--since", "not-a-number",
	})
	if err == nil || !strings.Contains(err.Error(), "--since") {
		t.Fatalf("invalid --since must error naming the flag: %v", err)
	}
}

// (hardening, review 3/3 + claude) Three LOUD rejections and one
// boundary — all *usageError (exit 2, consistent with --tz):
//
//   - explicit empty (`--since ""` / `--since=`) silently meant
//     NO filter before — reject;
//   - seconds-scale values (< 1e11: pre-1973 in epoch-ms, and any
//     plausible epoch-SECONDS value) silently filtered NOTHING before
//     — reject with the multiply-by-1000 hint;
//   - 1e11 EXACTLY (1973-03-10T01:46:40Z in ms) is the boundary and
//     passes.
func TestMessagesSinceHardRejections(t *testing.T) {
	base := []string{"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2"}
	secs := fmt.Sprint(1794295142) // the fixture boundary in SECONDS

	cases := []struct {
		name        string
		args        []string
		wantInError []string
	}{
		{"explicit empty value", append(append([]string{}, base...), "--since", ""), []string{"--since"}},
		{"explicit empty inline", append(append([]string{}, base...), "--since="), []string{"--since"}},
		{"seconds-scale value", append(append([]string{}, base...), "--since", secs), []string{"MILLISECONDS", "multiply by 1000"}},
	}
	for _, tc := range cases {
		app := sinceApp(t)
		err := dispatch(newCtx(), app, "messages", tc.args)
		if err == nil {
			t.Fatalf("%s: must be a loud error, not a silent no-filter", tc.name)
		}
		for _, want := range tc.wantInError {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error must mention %q: %v", tc.name, want, err)
			}
		}
		if _, ok := err.(*usageError); !ok {
			t.Errorf("%s: must be a *usageError (exit 2, like --tz), got %T", tc.name, err)
		}
	}

	// Unit level: absent stays no-filter; the 1e11 boundary passes;
	// one below it rejects with the hint.
	if _, ok, err := parseSinceFlag("", false); err != nil || ok {
		t.Errorf("absent flag must stay no-filter: ok=%v err=%v", ok, err)
	}
	if ms, ok, err := parseSinceFlag("100000000000", true); err != nil || !ok || ms != 100000000000 {
		t.Errorf("1e11 exactly must pass (boundary): ms=%d ok=%v err=%v", ms, ok, err)
	}
	if _, _, err := parseSinceFlag("99999999999", true); err == nil || !strings.Contains(err.Error(), "multiply by 1000") {
		t.Errorf("1e11-1 must reject with the seconds hint: %v", err)
	}
}

// Main exits 2 for the hardened rejections (usage mistake), not 1.
func TestMessagesSinceUsageExitCode(t *testing.T) {
	dir := t.TempDir()
	if code := Main([]string{"--state-dir", dir, "messages",
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--since", "1794295142"}); code != 2 {
		t.Errorf("Main exit code (seconds-scale --since) = %d, want 2 (usage error)", code)
	}
	if code := Main([]string{"--state-dir", dir, "messages",
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--since", ""}); code != 2 {
		t.Errorf("Main exit code (empty --since) = %d, want 2 (usage error)", code)
	}
}

// The flag is documented in the usage text.
func TestMessagesSinceDocumentedInUsage(t *testing.T) {
	app := testApp(t)
	if err := dispatch(newCtx(), app, "help", nil); err != nil {
		t.Fatal(err)
	}
	usage := app.Out.(*strings.Builder).String()
	if !strings.Contains(usage, "--since") {
		t.Errorf("usage must document --since:\n%s", usage)
	}
}
