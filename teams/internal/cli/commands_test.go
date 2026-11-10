// commands_test.go — r2 fix-round command tests: dry-run never sends,
// dry-run == wire parity, the --json top-level-array golden, dm
// ambiguity refusal, media host refusal, watch cursor semantics.
package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sinjab/pont/teams/internal/api"
	"github.com/sinjab/pont/teams/internal/auth"
)

// syntheticJWT builds an unsigned JWT with the given claims.
func syntheticJWT(claims map[string]interface{}) string {
	mk := func(v interface{}) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return mk(map[string]string{"alg": "none"}) + "." + mk(claims) + "."
}

// mockApp: an App whose chatsvc client points at the test server, with
// a live synthetic ic3 token in its state.
func mockApp(t *testing.T, handler http.HandlerFunc) (*App, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	app, _ := parseGlobals([]string{"--state-dir", t.TempDir()})
	app.Out = &strings.Builder{}
	app.Err = &strings.Builder{}
	app.chatsvcBase = srv.URL
	app.searchBase = srv.URL
	exp := json.RawMessage(`"` + fmt.Sprint(time.Now().Add(time.Hour).Unix()) + `"`)
	if err := auth.Save(app.State, &auth.TokenStore{
		IC3: &auth.TokenEntry{
			Secret:    syntheticJWT(map[string]interface{}{"oid": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}),
			ExpiresOn: exp,
		},
		Search: &auth.TokenEntry{
			Secret:    syntheticJWT(map[string]interface{}{"oid": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}),
			ExpiresOn: exp,
		},
		Region: "amer",
	}); err != nil {
		t.Fatal(err)
	}
	return app, srv
}

func outOf(a *App) string { return a.Out.(*strings.Builder).String() }

// W1.1 end-to-end: `send --html --dry-run` must ERROR (loud), never
// reach the network — and never send.
func TestSendDryRunFlagSwallowNeverSends(t *testing.T) {
	var posts int
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
		}
		_, _ = io.WriteString(w, `{"messages":[]}`)
	})
	err := dispatch(newCtx(), app, "send", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--html", "--dry-run",
	})
	if err == nil {
		t.Fatal("send --html --dry-run must error (flag-as-value), not send")
	}
	if posts != 0 {
		t.Fatalf("no POST may happen on a flag error (got %d)", posts)
	}
}

// LAW: dry-run prints the exact body and NEVER posts.
func TestSendDryRunNeverPosts(t *testing.T) {
	var posts int
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
		}
		_, _ = io.WriteString(w, `{"messages":[]}`)
	})
	err := dispatch(newCtx(), app, "send", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "hello", "--dry-run",
	})
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 {
		t.Fatalf("dry-run must never POST (got %d)", posts)
	}
	out := outOf(app)
	if !strings.Contains(out, `"content": "<p>hello</p>"`) {
		t.Errorf("dry-run must print the exact body: %s", out)
	}
	if !strings.Contains(out, `"clientmessageid"`) {
		t.Error("dry-run must show the clientmessageid")
	}
}

// W1.6: edit dry-run prints EXACTLY the wire body (single wrap, plain
// escaped once) — the double-wrap bug made dry-run lie.
func TestEditDryRunMatchesWire(t *testing.T) {
	var wireBody map[string]interface{}
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &wireBody)
		w.WriteHeader(204)
	})

	// 1) dry-run
	dr, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"messages":[]}`)
	})
	_ = dr // separate app instance for the dry-run pass (no posts)
	dryApp, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			t.Error("dry-run must not PUT")
		}
		_, _ = io.WriteString(w, `{"messages":[]}`)
	})
	err := dispatch(newCtx(), dryApp, "edit", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "1794297141615", "fix <this>", "--dry-run",
	})
	if err != nil {
		t.Fatal(err)
	}
	var dryPlan map[string]interface{}
	if err := json.Unmarshal([]byte(outOf(dryApp)), &dryPlan); err != nil {
		t.Fatalf("dry-run output not JSON: %s", outOf(dryApp))
	}
	dryBody := dryPlan["body"].(map[string]interface{})

	// 2) live wire
	err = dispatch(newCtx(), app, "edit", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "1794297141615", "fix <this>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if wireBody == nil {
		t.Fatal("no PUT reached the server")
	}
	if dryBody["content"] != wireBody["content"] {
		t.Errorf("dry-run content %v != wire content %v (single wrap, escaped once)",
			dryBody["content"], wireBody["content"])
	}
	want := "<p>fix &lt;this&gt;</p>"
	if wireBody["content"] != want {
		t.Errorf("wire content = %v, want %q", wireBody["content"], want)
	}
}

// W1.3 golden: `messages --json` prints the TOP-LEVEL ARRAY (the
// fixture shape), not the API envelope.
func TestMessagesJSONGoldenArray(t *testing.T) {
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
	if err := dispatch(newCtx(), app, "messages", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "--json",
	}); err != nil {
		t.Fatal(err)
	}
	out := strings.TrimSpace(outOf(app))
	// Top-level array, not the envelope object.
	if !strings.HasPrefix(out, "[") {
		t.Fatalf("messages --json must print a TOP-LEVEL ARRAY, got: %.80s", out)
	}
	var want, got interface{}
	_ = json.Unmarshal(fixture, &want)
	_ = json.Unmarshal([]byte(out), &got)
	if w, ok := want.([]interface{}); !ok || len(w) == 0 {
		t.Fatal("fixture must be a non-empty array")
	}
	gotArr, ok := got.([]interface{})
	if !ok {
		t.Fatalf("output is not an array: %.80s", out)
	}
	wantArr := want.([]interface{})
	if len(gotArr) != len(wantArr) {
		t.Fatalf("array length %d != fixture %d", len(gotArr), len(wantArr))
	}
	// Item-by-item tree comparison (key names, nesting, id strings).
	for i := range wantArr {
		wm := wantArr[i].(map[string]interface{})
		gm := gotArr[i].(map[string]interface{})
		for k, wv := range wm {
			gv, exists := gm[k]
			if !exists {
				t.Errorf("item %d: fixture key %q missing from output", i, k)
				continue
			}
			wb, _ := json.Marshal(wv)
			gb, _ := json.Marshal(gv)
			if string(wb) != string(gb) {
				t.Errorf("item %d key %q: %s != %s", i, k, wb, gb)
			}
		}
		for k := range gm {
			if _, exists := wm[k]; !exists {
				t.Errorf("item %d: output carries extra key %q", i, k)
			}
		}
	}
}

// W1.3: `chats --json` likewise prints the top-level conversations
// array.
func TestChatsJSONGoldenArray(t *testing.T) {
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
	if err := dispatch(newCtx(), app, "chats", []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	out := strings.TrimSpace(outOf(app))
	if !strings.HasPrefix(out, "[") {
		t.Fatalf("chats --json must print a TOP-LEVEL ARRAY, got: %.80s", out)
	}
	var want, got []interface{}
	_ = json.Unmarshal(fixture, &want)
	_ = json.Unmarshal([]byte(out), &got)
	if len(got) != len(want) {
		t.Fatalf("array length %d != fixture %d", len(got), len(want))
	}
}

// W1.5: dm refuses ambiguous people matches (wrong-recipient incident
// class) and lists the candidates with the MRI escape hatch.
func TestDMAmbiguityRefuses(t *testing.T) {
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		// people search: two matches
		fmt.Fprint(w, `{"Groups":[{"Type":"People","Suggestions":[
			{"DisplayName":"Sam One","MRI":"8:orgid:11111111-1111-1111-1111-111111111111"},
			{"DisplayName":"Sam Two","MRI":"8:orgid:22222222-2222-2222-2222-222222222222"}]}]}`)
	})
	err := dispatch(newCtx(), app, "dm", []string{"sam", "hi"})
	if err == nil {
		t.Fatal("ambiguous dm must fail")
	}
	msg := err.Error()
	for _, want := range []string{"multiple people match", "refusing", "8:orgid:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error must contain %q: %s", want, msg)
		}
	}
}

// W1.5: dm parses its flags — `--dry-run` never becomes message text
// and never creates a thread.
func TestDMDryRunFlagParsing(t *testing.T) {
	var threadCreated bool
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/threads") && r.Method == http.MethodPost {
			threadCreated = true
		}
		fmt.Fprint(w, `{"Groups":[{"Type":"People","Suggestions":[
			{"DisplayName":"Sam One","MRI":"8:orgid:11111111-1111-1111-1111-111111111111"}]}]}`)
	})
	err := dispatch(newCtx(), app, "dm", []string{"sam", "hi", "--dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	if threadCreated {
		t.Error("dm --dry-run must not create a thread")
	}
	out := outOf(app)
	if strings.Contains(out, "--dry-run") {
		t.Errorf("--dry-run leaked into the message/plan: %s", out)
	}
	if !strings.Contains(out, "8:orgid:11111111-1111-1111-1111-111111111111") {
		t.Errorf("plan must show the resolved MRI: %s", out)
	}
}

// W1.2 end-to-end: media refuses to attach the Bearer to a
// message-supplied non-AMS host (the exfiltration scenario).
func TestMediaRefusesNonAMSHost(t *testing.T) {
	// The attacker URL is never contacted — the refusal fires on the
	// host check before any request, so an https host is enough.
	app, _ := mockApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"messages":[{"id":"m1","messagetype":"RichText/Html","content":"",`+
			`"properties":{"cards":"[{\"cardClientId\":\"c\",\"content\":{\"duration\":\"PT4S\",`+
			`\"media\":[{\"url\":\"https://evil.example.com/objects/x/views/audio\"}]}}]"}}]}`)
	})
	err := dispatch(newCtx(), app, "media", []string{
		"19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", "-o", filepath.Join(t.TempDir(), "x.mp4"),
	})
	if err == nil || !strings.Contains(err.Error(), "refusing to send the Teams token") {
		t.Fatalf("media must refuse non-AMS hosts: %v", err)
	}
}

// watch cursor semantics: chronological dedupe, initial batch emitted,
// no duplicates on re-polls.
func TestWatchCursorSemantics(t *testing.T) {
	c := newMessageCursor()
	mk := func(id string) *api.Message { return &api.Message{ID: id} }

	// Initial batch (newest-first) emits chronologically.
	first := c.delta([]*api.Message{mk("3"), mk("2"), mk("1")})
	var ids []string
	for _, m := range first {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "1,2,3" {
		t.Errorf("initial batch must emit chronologically: %v", ids)
	}
	// Re-poll of the same ids emits NOTHING (no duplicate flood).
	if got := c.delta([]*api.Message{mk("2"), mk("3")}); len(got) != 0 {
		t.Errorf("re-polled ids must not re-emit: %v", got)
	}
	// A burst with an overlap emits only the new ids, chronologically.
	got := c.delta([]*api.Message{mk("5"), mk("4"), mk("3")})
	ids = nil
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "4,5" {
		t.Errorf("burst delta = %v, want [4 5]", ids)
	}
	// markSeen suppresses without emitting (history context).
	c.markSeen([]*api.Message{mk("6")})
	if got := c.delta([]*api.Message{mk("6")}); len(got) != 0 {
		t.Error("marked-seen ids must not emit")
	}
}
