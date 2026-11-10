// wire_test.go — r2 fix-round tests: send-receipt law, media Bearer
// allowlist, URL redaction, pagination merge, path escaping.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// W2.16: a 2xx send with NO receipt is an indeterminate write outcome —
// an error, never "Arrival: ok".
func TestPostMessageRequiresReceipt(t *testing.T) {
	var handler func(w http.ResponseWriter, r *http.Request)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	ctx := context.Background()

	handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{}`))
	}
	_, err := SendMessage(ctx, c, "19:abc", "hi", false)
	if err == nil || !strings.Contains(err.Error(), "indeterminate write outcome") {
		t.Errorf("empty receipt must be an indeterminate-outcome error: %v", err)
	}

	handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = io.WriteString(w, "not json at all")
	}
	_, err = SendMessage(ctx, c, "19:abc", "hi", false)
	if err == nil || !strings.Contains(err.Error(), "indeterminate write outcome") {
		t.Errorf("unreadable receipt must be an indeterminate-outcome error: %v", err)
	}

	handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"OriginalArrivalTime":"1794297141615"}`))
	}
	if _, err := SendMessage(ctx, c, "19:abc", "hi", false); err != nil {
		t.Errorf("good receipt must pass: %v", err)
	}
}

// W1.2: the ic3 Bearer goes ONLY to AMS hosts — never to a host a chat
// participant put in a message.
func TestMediaGetHostAllowlist(t *testing.T) {
	ctx := context.Background()

	// An attacker host: refused BEFORE any request is issued (https so
	// the scheme check does not fire first; nothing is contacted).
	_, err := MediaGet(ctx, "SECRET", "https://evil.example.com/objects/x/views/imgo")
	if err == nil || !strings.Contains(err.Error(), "refusing to send the Teams token") {
		t.Fatalf("non-AMS host must be refused: %v", err)
	}
	if _, err := MediaGet(ctx, "SECRET", "http://eu-prod.asyncgw.teams.microsoft.com/v1/objects/x"); err == nil ||
		!strings.Contains(err.Error(), "https") {
		t.Errorf("non-https must be refused: %v", err)
	}

	// Allowlist classification.
	for host, ok := range map[string]bool{
		"eu-prod.asyncgw.teams.microsoft.com":     true,
		"eu-api.asm.skype.com":                    true,
		"eu-prod.asyncgw.teams.microsoft.com:443": true,
		"evil.example.com":                        false,
		"asyncgw.teams.microsoft.com.evil.io":     false, // suffix must anchor at a dot
	} {
		if got := HostAllowsBearer(host); got != ok {
			t.Errorf("HostAllowsBearer(%q) = %v, want %v", host, got, ok)
		}
	}
}

// W1.2: redirects out of the allowlist are refused mid-chain.
func TestMediaGetRedirectPolicy(t *testing.T) {
	var evil *httptest.Server
	ams := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/exfil", http.StatusFound)
	}))
	defer ams.Close()
	evil = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the Bearer must never REACH the redirect target")
		w.WriteHeader(200)
	}))
	defer evil.Close()

	// The ams test server's host is not allowlisted either — reach the
	// redirect logic by allowlisting... we cannot bypass the entry
	// check; verify the policy function directly instead.
	client := mediaHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, "https://eu-prod.asyncgw.teams.microsoft.com/x", nil)
	err := client.CheckRedirect(req, []*http.Request{})
	if err != nil {
		t.Errorf("in-allowlist redirect must be allowed: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodGet, "https://evil.example.com/x", nil)
	err = client.CheckRedirect(req2, []*http.Request{})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("out-of-allowlist redirect must be refused: %v", err)
	}
}

// W2.21: transport errors never leak URL query strings (tempauth
// credentials).
func TestRedactURLError(t *testing.T) {
	_, err := PlainDownload(context.Background(),
		"http://127.0.0.1:1/nope?tempauth=eyJzZWNyZXQifQ&e=supersecret")
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	if strings.Contains(msg, "supersecret") || strings.Contains(msg, "tempauth=eyJ") {
		t.Errorf("error leaks query credentials: %s", msg)
	}
	if !strings.Contains(msg, "/nope") {
		t.Errorf("error should still name the path: %s", msg)
	}
}

// W1.3: pagination merges pages newest-first and applies the limit
// AFTER the merge (a server-side page cap below the requested size is
// not the end of history).
func TestGetMessagesPaginationMerge(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			// Server caps pages at 5 regardless of pageSize.
			_, _ = io.WriteString(w, `{"messages":[
				{"id":"5","version":"50"},{"id":"4","version":"40"},
				{"id":"3","version":"30"},{"id":"2","version":"20"},
				{"id":"1","version":"10"}],"_metadata":{"syncState":"s1"}}`)
		case 2:
			if r.URL.Query().Get("startTime") != "10" {
				t.Errorf("page 2 must page from the min version of page 1, got startTime=%s",
					r.URL.Query().Get("startTime"))
			}
			_, _ = io.WriteString(w, `{"messages":[
				{"id":"0","version":"5"},{"id":"-1","version":"4"},
				{"id":"-2","version":"3"},{"id":"-3","version":"2"},
				{"id":"-4","version":"1"}],"_metadata":{"syncState":"s2"}}`)
		default:
			_, _ = io.WriteString(w, `{"messages":[]}`)
		}
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL

	// 10 items fetched across 2 pages; the limit (7) applies AFTER the
	// merge — the 3 oldest are trimmed.
	result, err := GetMessages(context.Background(), c, "19:abc", 7)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 pages, got %d calls", calls)
	}
	var ids []string
	for _, m := range result.Messages {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "5,4,3,2,1,0,-1" {
		t.Errorf("merged+trimmed order = %v, want [5 4 3 2 1 0 -1] (newest-first)", ids)
	}
	// Raw items merged and trimmed identically.
	if len(result.RawItems) != 7 {
		t.Fatalf("raw items merged = %d", len(result.RawItems))
	}
	var firstRaw map[string]interface{}
	_ = json.Unmarshal(result.RawItems[0], &firstRaw)
	if firstRaw["id"] != "5" {
		t.Errorf("raw item 0 = %v", firstRaw)
	}

	// A satisfied limit after page 1 ends pagination — page 2 never
	// fires.
	calls = 0
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"messages":[{"id":"9","version":"90"},{"id":"8","version":"80"}]}`)
	}))
	defer srv2.Close()
	c2 := NewChatClient("TOKEN", "amer")
	c2.BaseURL = srv2.URL
	if _, err := GetMessages(context.Background(), c2, "19:abc", 2); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("a satisfied limit must end pagination (got %d calls)", calls)
	}
}

// The --json raw array equals the fixture array bytes (envelope →
// parse → merged raw → output must match the input array modulo
// whitespace canonicalization).
func TestRawItemsPreserveFixtureBytes(t *testing.T) {
	fixture := loadFixture(t, "messages-sample.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("startTime") != "" {
			// A paged follow-up on a complete first page: end of history.
			_, _ = io.WriteString(w, `{"messages":[]}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"messages":%s,"_metadata":{"syncState":""}}`, fixture)
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	result, err := GetMessages(context.Background(), c, "19:abc", 100)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(result.RawItems)
	if err != nil {
		t.Fatal(err)
	}
	var wantTree, gotTree interface{}
	_ = json.Unmarshal(fixture, &wantTree)
	_ = json.Unmarshal(out, &gotTree)
	if diffs := compareJSON("$", wantTree, gotTree); len(diffs) > 0 {
		for _, d := range diffs {
			t.Errorf("raw-array diff: %s", d)
		}
	}
}

// Path escaping: ids with '?', '#', '/' cannot reshape the request
// path; legal id punctuation stays verbatim.
func TestPathIDEscaping(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, `{"messages":[]}`)
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL

	if _, err := GetMessages(context.Background(), c, "19:abc@unq.gbl.spaces", 5); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/conversations/19:abc@unq.gbl.spaces/messages" {
		t.Errorf("legal id punctuation must stay verbatim: %q", gotPath)
	}

	gotPath = ""
	if _, err := GetMessages(context.Background(), c, `19:abc?x=1#f`, 5); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/conversations/19:abc%3Fx=1%23f/messages" {
		t.Errorf("dangerous id chars must be escaped: %q", gotPath)
	}
}

// Models preserve an explicit null (annotationsSummary) and a
// present-but-empty array (amsreferences) — pointer-vs-null and
// absent-vs-empty distinctions survive the round trip.
func TestModelsPreserveNullAndEmptyArray(t *testing.T) {
	doc := `[{
		"id": "1", "contenttype": "text", "content": "", "messagetype": "RichText/Html",
		"type": "Message", "sequenceId": 1, "conversationid": "19:a",
		"conversationLink": "https://x", "from": "https://x/contacts/8:orgid:a",
		"imdisplayname": "", "composetime": "t", "originalarrivaltime": "t",
		"clientmessageid": "9",
		"annotationsSummary": null, "amsreferences": []
	}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(doc), &msgs); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	var wantTree, gotTree interface{}
	_ = json.Unmarshal([]byte(doc), &wantTree)
	_ = json.Unmarshal(out, &gotTree)
	if diffs := compareJSON("$", wantTree, gotTree); len(diffs) > 0 {
		for _, d := range diffs {
			t.Errorf("null/empty diff: %s", d)
		}
	}
}

// Variant live shapes (numeric deletetime, non-stringified cards,
// numeric version) must not fail a typed read.
func TestModelsTolerateVariantShapes(t *testing.T) {
	doc := `[{
		"id": "2", "contenttype": "text", "content": "", "messagetype": "RichText/Html",
		"type": "Message", "sequenceId": 1, "conversationid": "19:a",
		"conversationLink": "https://x", "from": "https://x/contacts/8:orgid:a",
		"imdisplayname": "", "composetime": "t", "originalarrivaltime": "t",
		"clientmessageid": "9",
		"version": 1794297141615,
		"annotationsSummary": {"emotions": {"heart": 1}},
		"properties": {"deletetime": 1794297000000, "cards": [], "files": {}}
	}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(doc), &msgs); err != nil {
		t.Fatalf("variant shapes must parse: %v", err)
	}
	m := msgs[0]
	if len(m.Properties.Deletetime) == 0 {
		t.Error("numeric deletetime must be kept")
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]interface{}
	_ = json.Unmarshal(out, &back)
	if back["version"] != 1794297141615.0 {
		t.Errorf("numeric version must round-trip: %v", back["version"])
	}
}
