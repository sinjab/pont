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
