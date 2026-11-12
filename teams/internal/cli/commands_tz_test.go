// commands_tz_test.go — `--tz <IANA-name>` on chats/messages table
// output end to end: converted render, default-UTC unchanged (and the
// last_chats.json index stays canonical UTC), invalid zone = usage
// error exit 2.
package cli

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sinjab/pont/teams/internal/resolver"
)

func chatsFixtureApp(t *testing.T) *App {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "chats-sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("startTime") != "" {
			_, _ = io.WriteString(w, `{"conversations":[]}`)
			return
		}
		fmt.Fprintf(w, `{"conversations":%s,"_metadata":{"syncState":""}}`, fixture)
	})
	return app
}

// chats table converts for Asia/Dubai: 07:52Z -> 11:52, Nov 9 21:49Z
// -> Nov 10 01:49.
func TestChatsTZDubaiTable(t *testing.T) {
	app := chatsFixtureApp(t)
	if err := dispatch(newCtx(), app, "chats", []string{"--tz", "Asia/Dubai"}); err != nil {
		t.Fatal(err)
	}
	out := outOf(app)
	for _, want := range []string{"2026-11-10 11:52", "2026-11-10 01:49"} {
		if !strings.Contains(out, want) {
			t.Errorf("Dubai-rendered time %s missing:\n%s", want, out)
		}
	}
	for _, gone := range []string{"2026-11-10 07:52", "2026-11-09 21:49"} {
		if strings.Contains(out, gone) {
			t.Errorf("UTC time %s must not render under --tz Asia/Dubai:\n%s", gone, out)
		}
	}
}

// messages table converts for Asia/Dubai.
func TestMessagesTZDubaiTable(t *testing.T) {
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
	err = dispatch(newCtx(), app, "messages", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--tz", "Asia/Dubai",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := outOf(app)
	if !strings.Contains(out, "2026-11-10 11:52") {
		t.Errorf("Dubai-rendered newest row missing:\n%s", out)
	}
	if strings.Contains(out, "2026-11-10 07:52") {
		t.Errorf("UTC render must not appear under --tz Asia/Dubai:\n%s", out)
	}
}

// Default (no --tz): UTC table, pinned to a FIXED expected shape
// (review test-quality note: the old second half re-ran the command
// and compared the two outputs to each other — self-referential, it
// could not catch both runs drifting together).
func TestChatsTZDefaultUTCUnchanged(t *testing.T) {
	app := chatsFixtureApp(t)
	if err := dispatch(newCtx(), app, "chats", nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(outOf(app), "\n"), "\n")
	if len(lines) != 4 { // header, rule, one row per fixture chat
		t.Fatalf("default table must be exactly 4 lines (header/rule/2 rows), got %d:\n%s", len(lines), outOf(app))
	}
	wantRows := []struct{ id, name, typ, time string }{
		{"aaaa", "test group alpha", "Chat", "2026-11-10 07:52"},
		{"ffff", "test group beta", "Chat", "2026-11-09 21:49"},
	}
	for i, w := range wantRows {
		row := lines[2+i]
		for _, want := range []string{w.id, w.name, w.typ, w.time} {
			if !strings.Contains(row, want) {
				t.Errorf("default row %d must contain %q:\n%s", i, want, row)
			}
		}
		if strings.Contains(row, "11:52") || strings.Contains(row, "01:49") {
			t.Errorf("default row %d must not carry a zone conversion:\n%s", i, row)
		}
	}
}

// The last_chats.json index stays CANONICAL UTC even when the table
// renders Dubai (the cache must not mix zones).
func TestChatsIndexStaysUTCUnderTZ(t *testing.T) {
	app := chatsFixtureApp(t)
	if err := dispatch(newCtx(), app, "chats", []string{"--tz", "Asia/Dubai"}); err != nil {
		t.Fatal(err)
	}
	idx, err := resolver.LoadIndex(app.State.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range idx {
		if strings.Contains(e.Time, "11:52") {
			t.Errorf("index time must stay UTC, got %q", e.Time)
		}
	}
	found := false
	for _, e := range idx {
		if e.Time == "2026-11-10 07:52" {
			found = true
		}
	}
	if !found {
		t.Errorf("index must carry the UTC time of the fixture last message: %+v", idx)
	}
}

// Invalid zone names are usage errors on both commands — and Main
// exits 2 (not the runtime-failure 1).
func TestTZInvalidZoneUsageError(t *testing.T) {
	for _, cmd := range []struct {
		name string
		args []string
	}{
		{"chats", []string{"--tz", "Bogus/Zone"}},
		{"messages", []string{"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--tz", "Not/AZone"}},
	} {
		app := chatsFixtureApp(t)
		err := dispatch(newCtx(), app, cmd.name, cmd.args)
		if err == nil {
			t.Fatalf("%s with an invalid --tz must fail", cmd.name)
		}
		if !strings.Contains(err.Error(), "Bogus/Zone") && !strings.Contains(err.Error(), "Not/AZone") {
			t.Errorf("%s: error must name the bad zone: %v", cmd.name, err)
		}
		if _, ok := err.(*usageError); !ok {
			t.Errorf("%s: invalid --tz must be a *usageError (exit 2), got %T", cmd.name, err)
		}
	}

	// Main-level exit code: 2, without touching the network (the zone
	// is validated before auth/bootstrap).
	dir := t.TempDir()
	if code := Main([]string{"--state-dir", dir, "chats", "--tz", "Bogus/Zone"}); code != 2 {
		t.Errorf("Main exit code = %d, want 2 (usage error)", code)
	}
	if code := Main([]string{"--state-dir", dir, "messages", "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--tz", "Bogus/Zone"}); code != 2 {
		t.Errorf("Main exit code (messages) = %d, want 2 (usage error)", code)
	}
}

// --tz does not disturb --json: the raw originalarrivaltime field is
// the contract, always UTC.
func TestChatsTZLeavesJSONAlone(t *testing.T) {
	app := chatsFixtureApp(t)
	if err := dispatch(newCtx(), app, "chats", []string{"--json", "--tz", "Asia/Dubai"}); err != nil {
		t.Fatal(err)
	}
	out := outOf(app)
	if !strings.Contains(out, `"originalarrivaltime": "2026-11-10T07:52:21.6150000Z"`) {
		t.Errorf("--json must keep the raw UTC field under --tz:\n%.400s", out)
	}
}

// The flag is documented in the usage text.
func TestTZDocumentedInUsage(t *testing.T) {
	app := testApp(t)
	if err := dispatch(newCtx(), app, "help", nil); err != nil {
		t.Fatal(err)
	}
	usage := app.Out.(*strings.Builder).String()
	if !strings.Contains(usage, "--tz") || !strings.Contains(usage, "Asia/Dubai") {
		t.Errorf("usage must document --tz with an example zone:\n%s", usage)
	}
}
