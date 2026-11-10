// chatsvc.go — conversations/messages/members/activity/poll reads.
//
// JSON CONTRACT: the results carry each item's RAW bytes (RawItems) so
// `--json` can print the TOP-LEVEL ARRAY (the fixture shape), merged
// across ALL fetched pages with the caller's limit applied AFTER the
// merge.
package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

// Pagination caps: page size per request and a hard page-count ceiling
// (a hostile/hung server can never loop us).
const (
	maxFetchPages  = 10
	lookupPageSize = 200
	maxLookupPages = 5
)

// escapePathID keeps thread/message ids on the path without letting
// '?', '#', or '/' reshape the URL. ':' and '@' are legal path chars
// and stay verbatim (matching the fork's wire shape).
func escapePathID(id string) string {
	return url.PathEscape(id)
}

// numericValue coerces a JSON value (number or string-encoded number)
// to int64 — versions arrive both ways on the wire.
func numericValue(v interface{}) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case string:
		var out int64
		if _, err := fmt.Sscanf(n, "%d", &out); err == nil {
			return out
		}
	}
	return 0
}

// minVersion extracts the smallest `version` from raw items — the
// documented paging cursor (conversations: "startTime=<min version of
// last page>"; the messages endpoint takes the same param).
func minVersionMessages(items []json.RawMessage) int64 {
	var min int64
	for _, raw := range items {
		var m struct {
			Version interface{} `json:"version"`
		}
		if json.Unmarshal(raw, &m) != nil || m.Version == nil {
			continue
		}
		if v := numericValue(m.Version); v > 0 && (min == 0 || v < min) {
			min = v
		}
	}
	return min
}

func minVersionConversations(items []json.RawMessage) int64 {
	var min int64
	for _, raw := range items {
		var c struct {
			Version interface{} `json:"version"`
		}
		if json.Unmarshal(raw, &c) != nil || c.Version == nil {
			continue
		}
		if v := numericValue(c.Version); v > 0 && (min == 0 || v < min) {
			min = v
		}
	}
	return min
}

// ListConversationsResult: merged raw items + typed rows.
type ListConversationsResult struct {
	RawItems      []json.RawMessage
	Conversations []Conversation
}

// fetchConversationsPage issues one conversations request.
func fetchConversationsPage(ctx context.Context, c *Client, pageSize int, startTime int64) (items []json.RawMessage, typed []Conversation, syncURL string, err error) {
	q := url.Values{}
	q.Set("view", "msnp24Equivalent")
	q.Set("pageSize", strconv.Itoa(pageSize))
	if startTime > 0 {
		q.Set("startTime", strconv.FormatInt(startTime, 10))
	}
	body, err := c.Get(ctx, "/conversations?"+q.Encode(), nil)
	if err != nil {
		return nil, nil, "", err
	}
	var envelope struct {
		Conversations []json.RawMessage `json:"conversations"`
		Metadata      struct {
			SyncState string `json:"syncState"`
		} `json:"_metadata"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, nil, "", err
	}
	typed = make([]Conversation, len(envelope.Conversations))
	for i, raw := range envelope.Conversations {
		if err := json.Unmarshal(raw, &typed[i]); err != nil {
			return nil, nil, "", err
		}
	}
	return envelope.Conversations, typed, envelope.Metadata.SyncState, nil
}

// ListConversations fetches conversations, paginating until the limit
// is satisfied or history ends. Items are newest-first; the limit is
// applied AFTER the merge.
func ListConversations(ctx context.Context, c *Client, limit int) (*ListConversationsResult, error) {
	if limit <= 0 {
		limit = 30
	}
	pageSize := limit
	if pageSize > 200 {
		pageSize = 200
	}
	var (
		rawItems []json.RawMessage
		typed    []Conversation
		seenIDs  = map[string]bool{}
		appended int
	)
	startTime := int64(0)
	for page := 0; page < maxFetchPages; page++ {
		items, pageTyped, _, err := fetchConversationsPage(ctx, c, pageSize, startTime)
		if err != nil {
			return nil, err
		}
		// Dedupe by id: a server that ignores the paging cursor would
		// otherwise duplicate every page into the merge.
		newThisPage := 0
		for i, raw := range items {
			var probe struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &probe)
			if probe.ID != "" && seenIDs[probe.ID] {
				continue
			}
			if probe.ID != "" {
				seenIDs[probe.ID] = true
			}
			rawItems = append(rawItems, raw)
			if i < len(pageTyped) {
				typed = append(typed, pageTyped[i])
			}
			appended++
			newThisPage++
		}
		if len(items) == 0 || newThisPage == 0 {
			break // end of history / cursor not advancing
		}
		// Continue while the limit is unmet (a server-side page cap
		// below our pageSize is not the end of history).
		if appended >= limit {
			break
		}
		startTime = minVersionConversations(items)
		if startTime == 0 {
			break // no usable cursor — cannot page further
		}
	}
	if len(rawItems) > limit {
		rawItems = rawItems[:limit]
		typed = typed[:limit]
	}
	return &ListConversationsResult{RawItems: rawItems, Conversations: typed}, nil
}

// GetConversation fetches one conversation.
func GetConversation(ctx context.Context, c *Client, conversationID string) (*Conversation, error) {
	q := url.Values{}
	q.Set("view", "msnp24Equivalent")
	body, err := c.Get(ctx, "/conversations/"+escapePathID(conversationID)+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var conv Conversation
	if err := json.Unmarshal(body, &conv); err != nil {
		return nil, err
	}
	return &conv, nil
}

// MessagesResult: merged raw items + typed rows + sync cursor.
type MessagesResult struct {
	RawItems []json.RawMessage
	Messages []Message
	SyncURL  string
}

// fetchMessagesPage issues one messages request.
func fetchMessagesPage(ctx context.Context, c *Client, conversationID string, pageSize int, startTime int64) (items []json.RawMessage, typed []Message, syncURL string, err error) {
	q := url.Values{}
	q.Set("view", "msnp24Equivalent|supportsMessageProperties")
	q.Set("pageSize", strconv.Itoa(pageSize))
	if startTime > 0 {
		q.Set("startTime", strconv.FormatInt(startTime, 10))
	}
	body, err := c.Get(ctx, "/conversations/"+escapePathID(conversationID)+"/messages?"+q.Encode(), nil)
	if err != nil {
		return nil, nil, "", err
	}
	return parseMessagesEnvelope(body)
}

func parseMessagesEnvelope(body json.RawMessage) ([]json.RawMessage, []Message, string, error) {
	var envelope struct {
		Messages []json.RawMessage `json:"messages"`
		Metadata struct {
			SyncState string `json:"syncState"`
		} `json:"_metadata"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, nil, "", err
	}
	typed := make([]Message, len(envelope.Messages))
	for i, raw := range envelope.Messages {
		if err := json.Unmarshal(raw, &typed[i]); err != nil {
			return nil, nil, "", err
		}
	}
	return envelope.Messages, typed, envelope.Metadata.SyncState, nil
}

// GetMessages fetches a thread's messages, paginating until the limit
// is satisfied or history ends. NEWEST-first; limit applied AFTER the
// merge (the --json contract).
func GetMessages(ctx context.Context, c *Client, conversationID string, limit int) (*MessagesResult, error) {
	return getMessagesPaged(ctx, c, conversationID, limit, maxFetchPages)
}

// GetMessagesForLookup is the windowed fetch for target lookups
// (react/media/file/fluid): bigger pages, fewer round trips.
func GetMessagesForLookup(ctx context.Context, c *Client, conversationID string, minCount int) (*MessagesResult, error) {
	return getMessagesPaged(ctx, c, conversationID, lookupPageSize, maxLookupPages)
}

func getMessagesPaged(ctx context.Context, c *Client, conversationID string, limit, maxPages int) (*MessagesResult, error) {
	if limit <= 0 {
		limit = 20
	}
	pageSize := limit
	if pageSize > lookupPageSize {
		pageSize = lookupPageSize
	}
	var (
		rawItems []json.RawMessage
		typed    []Message
		syncURL  string
		seenIDs  = map[string]bool{}
		appended int
	)
	startTime := int64(0)
	for page := 0; page < maxPages; page++ {
		items, pageTyped, sync, err := fetchMessagesPage(ctx, c, conversationID, pageSize, startTime)
		if err != nil {
			return nil, err
		}
		if page == 0 {
			syncURL = sync
		}
		// Dedupe by id (cursor-ignoring servers must not duplicate
		// pages into the merge); newThisPage tracks what THIS page
		// contributed.
		newThisPage := 0
		for i, raw := range items {
			var probe struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &probe)
			if probe.ID != "" && seenIDs[probe.ID] {
				continue
			}
			if probe.ID != "" {
				seenIDs[probe.ID] = true
			}
			rawItems = append(rawItems, raw)
			if i < len(pageTyped) {
				typed = append(typed, pageTyped[i])
			}
			appended++
			newThisPage++
		}
		if len(items) == 0 || newThisPage == 0 {
			break // end of history / cursor not advancing
		}
		// Continue while the limit is unmet; the limit applies AFTER
		// the merge (trim below).
		if appended >= limit {
			break
		}
		startTime = minVersionMessages(items)
		if startTime == 0 {
			break
		}
	}
	if len(rawItems) > limit {
		rawItems = rawItems[:limit]
		typed = typed[:limit]
	}
	return &MessagesResult{RawItems: rawItems, Messages: typed, SyncURL: syncURL}, nil
}

// PollMessages fetches the initial sync window (startTime=now) or
// follows a syncState URL. Returns raw items + typed rows.
func PollMessages(ctx context.Context, c *Client, conversationID, syncURL string, pageSize int) (*MessagesResult, error) {
	if syncURL != "" {
		resp, err := c.Do(ctx, http.MethodGet, syncURL, nil, map[string]string{"Content-Type": "application/json"})
		if err != nil {
			return nil, err
		}
		if !resp.OK() {
			return nil, resp.Err()
		}
		items, typed, sync, err := parseMessagesEnvelope(resp.Body)
		if err != nil {
			return nil, err
		}
		return &MessagesResult{RawItems: items, Messages: typed, SyncURL: sync}, nil
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	return getMessagesPaged(ctx, c, conversationID, pageSize, 1)
}

// PollConversationsResult is the watch-all poll envelope.
type PollConversationsResult struct {
	RawItems      []json.RawMessage
	Conversations []Conversation
	SyncURL       string
}

// PollConversations follows the conversation sync window.
func PollConversations(ctx context.Context, c *Client, syncURL string, pageSize int) (*PollConversationsResult, error) {
	if syncURL != "" {
		resp, err := c.Do(ctx, http.MethodGet, syncURL, nil, map[string]string{"Content-Type": "application/json"})
		if err != nil {
			return nil, err
		}
		if !resp.OK() {
			return nil, resp.Err()
		}
		var envelope struct {
			Conversations []json.RawMessage `json:"conversations"`
			Metadata      struct {
				SyncState string `json:"syncState"`
			} `json:"_metadata"`
		}
		if err := json.Unmarshal(resp.Body, &envelope); err != nil {
			return nil, err
		}
		typed := make([]Conversation, len(envelope.Conversations))
		for i, raw := range envelope.Conversations {
			if err := json.Unmarshal(raw, &typed[i]); err != nil {
				return nil, err
			}
		}
		return &PollConversationsResult{
			RawItems: envelope.Conversations, Conversations: typed,
			SyncURL: envelope.Metadata.SyncState,
		}, nil
	}
	if pageSize <= 0 {
		pageSize = 30
	}
	items, typed, sync, err := fetchConversationsPage(ctx, c, pageSize, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return &PollConversationsResult{RawItems: items, Conversations: typed, SyncURL: sync}, nil
}

// Member is one thread member row (GET /threads/<id> → members[]).
type Member struct {
	ID           string `json:"id"`
	FriendlyName string `json:"friendlyName"`
	Role         string `json:"role"`
}

// Name returns friendlyName or the raw MRI when absent (fork
// formatMember).
func (m Member) Name() string {
	if m.FriendlyName != "" {
		return m.FriendlyName
	}
	return m.ID
}

// MemberType classifies the MRI prefix (fork formatMember).
func (m Member) MemberType() string {
	switch {
	case hasPrefix(m.ID, "28:"):
		return "Bot"
	case hasPrefix(m.ID, "8:orgid:"):
		return "User"
	default:
		return "Other"
	}
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

// GetThreadMembers lists a thread's members via the threads base
// (chatsvc base with /users/ME stripped — fork getThreadMembers).
func GetThreadMembers(ctx context.Context, c *Client, conversationID string) ([]Member, error) {
	path := config.ThreadsBase(c.BaseURL) + "/threads/" + escapePathID(conversationID)
	body, err := c.Get(ctx, path, nil)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Members []Member `json:"members"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	return envelope.Members, nil
}

// GetActivity reads an activity feed (48:<feed> pseudo-thread).
func GetActivity(ctx context.Context, c *Client, feed string, pageSize int) (*MessagesResult, error) {
	return GetMessages(ctx, c, "48:"+feed, pageSize)
}

// Person is one people-search suggestion (substrate shapes).
type Person struct {
	DisplayName       string   `json:"DisplayName"`
	MRI               string   `json:"MRI"`
	EmailAddresses    []string `json:"EmailAddresses"`
	JobTitle          string   `json:"JobTitle"`
	Department        string   `json:"Department"`
	CompanyName       string   `json:"CompanyName"`
	PeopleSubtype     string   `json:"PeopleSubtype"`
	UserPrincipalName string   `json:"UserPrincipalName"`
}

// Email returns the first email address (fork formatPerson).
func (p Person) Email() string {
	if len(p.EmailAddresses) > 0 {
		return p.EmailAddresses[0]
	}
	return ""
}

// SearchPeople runs the peoplepicker.newChat suggestion query (exact
// body the fork sends — filter/fields/provenances all load-bearing).
func SearchPeople(ctx context.Context, c *Client, query string, size int) ([]Person, error) {
	if size <= 0 {
		size = 10
	}
	cvid := newUUID()
	logicalID := newUUID()
	body := map[string]interface{}{
		"EntityRequests": []interface{}{
			map[string]interface{}{
				"Query":      map[string]string{"QueryString": query, "DisplayQueryString": query},
				"EntityType": "People",
				"Size":       size,
				"Fields": []string{
					"Id", "MRI", "DisplayName", "EmailAddresses",
					"PeopleType", "PeopleSubtype", "UserPrincipalName",
					"GivenName", "Surname", "ExternalDirectoryObjectId",
					"CompanyName", "JobTitle", "Department",
				},
				"Filter": map[string]interface{}{
					"And": []interface{}{
						map[string]interface{}{"Or": []interface{}{
							map[string]interface{}{"Term": map[string]string{"PeopleType": "Person"}},
							map[string]interface{}{"Term": map[string]string{"PeopleType": "Other"}},
						}},
						map[string]interface{}{"Or": []interface{}{
							map[string]interface{}{"Term": map[string]string{"PeopleSubtype": "OrganizationUser"}},
							map[string]interface{}{"Term": map[string]string{"PeopleSubtype": "MTOUser"}},
							map[string]interface{}{"Term": map[string]string{"PeopleSubtype": "Guest"}},
						}},
						map[string]interface{}{"Or": []interface{}{
							map[string]interface{}{"Term": map[string]string{"Flags": "NonHidden"}},
						}},
					},
				},
				"Provenances":          []string{"Mailbox", "Directory"},
				"From":                 0,
				"ServeNoEmailContacts": true,
			},
		},
		"Scenario":  map[string]string{"Name": "peoplepicker.newChat"},
		"Cvid":      cvid,
		"AppName":   "Microsoft Teams",
		"LogicalId": logicalID,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	respBody, err := c.JSON(ctx, http.MethodPost,
		"/search/api/v1/suggestions?scenario=peoplepicker.newChat", raw,
		map[string]string{
			"x-client-flights": "EnableSelfSuggestion,TeamsHiddenPeopleDirectorySearch",
		})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Groups []struct {
			Type        string   `json:"Type"`
			Suggestions []Person `json:"Suggestions"`
		} `json:"Groups"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, err
	}
	for _, g := range envelope.Groups {
		if g.Type == "People" {
			return g.Suggestions, nil
		}
	}
	return nil, nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func newUUID() string {
	b := randomBytes(16)
	// RFC 4122 version 4 shape.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
