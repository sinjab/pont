// client_test.go — the chatsvc header laws and endpoint wiring against
// a local mock server.
package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

// TestChatClientHeaderLaws: the ic3 Bearer ALONE gets 911 — the full
// worker family must ride every request (x-ms-test-user, x-ms-migration,
// behavioroverride, clientinfo).
func TestChatClientHeaderLaws(t *testing.T) {
	var gotPath string
	var gotHeaders http.Header
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeaders = r.Header
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		_, _ = w.Write([]byte(`{"messages":[]}`))
	}))
	defer srv.Close()

	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	if _, err := GetMessages(context.Background(), c, "19:abc", 5); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/conversations/19:abc/messages" {
		t.Errorf("path = %q (conversation ids must ride the path unescaped)", gotPath)
	}
	h := gotHeaders
	if h.Get("Authorization") != "Bearer TOKEN" {
		t.Errorf("Authorization = %q", h.Get("Authorization"))
	}
	for k, want := range map[string]string{
		"X-Ms-Test-User":   "False",
		"X-Ms-Migration":   "True",
		"Behavioroverride": "redirectAs404",
	} {
		if v := h.Get(k); v != want {
			t.Errorf("header %s = %q, want %q", k, v, want)
		}
	}
	if !strings.Contains(h.Get("Clientinfo"), "clientName=skypeteams") {
		t.Errorf("clientinfo = %q", h.Get("Clientinfo"))
	}
	if gotBody != "" {
		t.Errorf("GET must carry no body, got %q", gotBody)
	}
}

// TestChatsvcBaseURL: the endpoint shape (region rides the path; the
// path is /conversations/, NOT /chats/).
func TestChatsvcBaseURL(t *testing.T) {
	base := config.ChatsvcBaseURL("amer")
	want := "https://teams.cloud.microsoft/api/chatsvc/amer/v1/users/ME"
	if base != want {
		t.Fatalf("base = %q, want %q", base, want)
	}
	if got := config.ThreadsBase(base); got != "https://teams.cloud.microsoft/api/chatsvc/amer/v1" {
		t.Errorf("threads base = %q", got)
	}
}

// TestSendWireContract: POST body shape on the wire — int64
// clientmessageid, RichText/Html, 201 envelope parses to the Arrival
// receipt.
func TestSendWireContract(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"OriginalArrivalTime":"1794297141615"}`))
	}))
	defer srv.Close()

	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	result, err := SendMessage(context.Background(), c, "19:abc", "hello", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Arrival() != "1794297141615" {
		t.Errorf("arrival receipt = %q", result.Arrival())
	}
	if got["content"] != "<p>hello</p>" {
		t.Errorf("wire content = %v", got["content"])
	}
	id, _ := got["clientmessageid"].(string)
	if len(id) != 19 || !allDigits(id) {
		t.Errorf("wire clientmessageid = %v (want 19 digits in int64 range)", id)
	}
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// TestErrorShape: non-2xx surfaces as "HTTP <status>: <body[:200]>".
func TestErrorShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte("Forbidden details here"))
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	_, err := ListConversations(context.Background(), c, 5)
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") ||
		!strings.Contains(err.Error(), "Forbidden details") {
		t.Errorf("error shape: %v", err)
	}
}

// TestMembersThreadsBase: members rides the threads base (no /users/ME).
func TestMembersThreadsBase(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"members":[{"id":"8:orgid:u1","friendlyName":"Alice","role":"Admin"},{"id":"28:bot","friendlyName":"Bot"}]}`))
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	members, err := GetThreadMembers(context.Background(), c, "19:abc")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/threads/19:abc" {
		t.Errorf("members path = %q", gotPath)
	}
	if len(members) != 2 {
		t.Fatalf("members = %d", len(members))
	}
	if members[0].MemberType() != "User" || members[0].Name() != "Alice" {
		t.Errorf("member[0]: %+v", members[0])
	}
	if members[1].MemberType() != "Bot" {
		t.Errorf("bot member type = %q", members[1].MemberType())
	}
}

// TestSearchPeopleWire: the peoplepicker body + People group extraction.
func TestSearchPeopleWire(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/search/api/v1/suggestions") {
			t.Errorf("search path = %q", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"Groups":[{"Type":"People","Suggestions":[{"DisplayName":"Alice","MRI":"8:orgid:alice","EmailAddresses":["a@x.com"]}]}]}`))
	}))
	defer srv.Close()
	c := NewSearchClient("TOKEN")
	c.BaseURL = srv.URL
	people, err := SearchPeople(context.Background(), c, "alice", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 1 || people[0].MRI != "8:orgid:alice" || people[0].Email() != "a@x.com" {
		t.Fatalf("people = %#v", people)
	}
	scenario := got["Scenario"].(map[string]interface{})
	if scenario["Name"] != "peoplepicker.newChat" {
		t.Errorf("scenario = %v", scenario)
	}
	er := got["EntityRequests"].([]interface{})[0].(map[string]interface{})
	if er["EntityType"] != "People" {
		t.Errorf("entityType = %v", er["EntityType"])
	}
}

// TestCreateDMThread: Location header parse + deterministic fallback.
func TestCreateDMThread(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/threads") {
			t.Errorf("threads path = %q", r.URL.Path)
		}
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		props := body["properties"].(map[string]interface{})
		if props["uniquerosterthread"] != true {
			t.Errorf("uniquerosterthread must be true: %v", props)
		}
		w.Header().Set("Location", srv.URL+"/threads/19:new-thread@thread.v2")
		w.WriteHeader(201)
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	id, err := CreateDMThread(context.Background(), c, "8:orgid:me", "8:orgid:them")
	if err != nil {
		t.Fatal(err)
	}
	if id != "19:new-thread@thread.v2" {
		t.Errorf("location parse: %q", id)
	}

	// Fallback: no Location → deterministic sorted-uuid id.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
	}))
	defer srv2.Close()
	c2 := NewChatClient("TOKEN", "amer")
	c2.BaseURL = srv2.URL
	id2, err := CreateDMThread(context.Background(), c2, "8:orgid:bbb", "8:orgid:aaa")
	if err != nil {
		t.Fatal(err)
	}
	if id2 != "19:aaa_bbb@unq.gbl.spaces" {
		t.Errorf("deterministic fallback: %q", id2)
	}
}

// TestEditDeleteEmptyBodyTolerance: 204-empty and 200-"null" bodies are
// successes (the naive JSON parse dies on them).
func TestEditDeleteEmptyBodyTolerance(t *testing.T) {
	var handler func(w http.ResponseWriter, r *http.Request)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	ctx := context.Background()

	handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }
	if err := EditMessage(ctx, c, "19:abc", "1", "<p>x</p>"); err != nil {
		t.Errorf("edit 204-empty: %v", err)
	}
	handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("null"))
	}
	if err := DeleteMessage(ctx, c, "19:abc", "1"); err != nil {
		t.Errorf("delete 200-null: %v", err)
	}
	handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"message":"nope"}`))
	}
	if err := EditMessage(ctx, c, "19:abc", "1", "<p>x</p>"); err == nil {
		t.Error("edit 400 must fail")
	}
	if err := DeleteMessage(ctx, c, "19:abc", "1"); err == nil {
		t.Error("delete 400 must fail")
	}
}

// TestReactPutWire: the emotions sub-resource PUT shape + headers.
func TestReactPutWire(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	var gotHeaders http.Header
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotHeaders = r.Header
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(200)
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	c := NewChatClient("TOKEN", "amer")
	c.BaseURL = srv.URL
	if err := SetReaction(context.Background(), c, "19:abc", "1794", "heart"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut {
		t.Errorf("method = %s", gotMethod)
	}
	// The sub-resource (the message-ROOT PUT 400s "Invalid message type").
	if gotPath != "/conversations/19:abc/messages/1794/properties" {
		t.Errorf("path = %q", gotPath)
	}
	if gotQuery != "name=emotions" {
		t.Errorf("query = %q", gotQuery)
	}
	emotions, ok := gotBody["emotions"].(map[string]interface{})
	if !ok || emotions["key"] != "heart" {
		t.Fatalf("body = %v (want bare {emotions:{key,value}})", gotBody)
	}
	if v, _ := emotions["value"].(float64); v < float64(time.Now().Add(-time.Minute).UnixMilli()) {
		t.Errorf("value must be near-now ms: %v", emotions["value"])
	}
	if !strings.Contains(gotHeaders.Get("Clientinfo"), "skypeteams") {
		t.Errorf("worker clientinfo missing: %q", gotHeaders.Get("Clientinfo"))
	}
}
