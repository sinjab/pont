// send.go — the chatsvc write path: message bodies (int64
// clientmessageid law), post/edit/delete, reactions (REST PUT
// emotions), and DM thread creation.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

// timeNowMillis is injectable for tests.
var timeNowMillis = func() int64 { return time.Now().UnixMilli() }

// int64 sampling bounds for clientmessageid (fork api.ts
// randomClientMessageId).
var (
	cmidMin   = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil) // 10^18
	cmidMax   = new(big.Int).Sub(new(big.Int).Exp(big.NewInt(2), big.NewInt(63), nil), big.NewInt(1))
	cmidRange = new(big.Int).Add(new(big.Int).Sub(cmidMax, cmidMin), big.NewInt(1))
)

// RandomClientMessageID samples a clientmessageid in [10^18, 2^63-1]
// EXACTLY in big.Int — no float64 anywhere in the path. LAW: the id
// must fit SIGNED int64; the fork's original generator sampled up to
// 10^19-1 which overflowed int64 for ~92% of values and the server
// answered 400 StoreInvalidInput "ClientMessageId must be a number in
// string format".
func RandomClientMessageID() string {
	// 63 random bits, masked in big.Int.
	v := new(big.Int).And(new(big.Int).SetBytes(randomBytes(8)), cmidMax)
	v.Mod(v, cmidRange)
	v.Add(v, cmidMin)
	return v.String()
}

// MessageBody is the chatsvc POST body. Plain mode wraps + escapes the
// content; HTML mode posts the caller's markup VERBATIM (caller owns
// structure and escaping). AMSReferences is *[]string so a
// present-but-empty array ([]) stays on the wire — omitted when nil.
type MessageBody struct {
	Content         string            `json:"content"`
	Messagetype     string            `json:"messagetype"`
	Contenttype     string            `json:"contenttype"`
	AMSReferences   *[]string         `json:"amsreferences,omitempty"`
	Clientmessageid string            `json:"clientmessageid"`
	Properties      map[string]string `json:"properties,omitempty"`
}

// AMSRefList is a small helper for building the reference pointer. The
// slice is always non-nil so a zero-ref call serializes as [] (not
// null).
func AMSRefList(refs ...string) *[]string {
	l := append([]string{}, refs...)
	return &l
}

// BuildMessageContent produces the FINAL content for a message: plain
// text is HTML-escaped and wrapped in a single <p> (Teams renders the
// markup; unescaped plain text would inject tags); caller HTML is
// posted verbatim. This is the ONE builder shared by send, edit, and
// their dry-runs — dry-run prints exactly this, the wire posts exactly
// this.
//
// DIVERGENCE NOTE (documented in README): the fork posts plain text
// unescaped; teamsctl escapes it so literal "<b>" in a plain send
// renders as text, not markup.
func BuildMessageContent(content string, html bool) string {
	if html {
		return content
	}
	return "<p>" + EscapeHTML(content) + "</p>"
}

// BuildMessageBody builds the POST body from raw content (wraps/escapes
// unless html).
func BuildMessageBody(content string, html bool, amsReferences *[]string, properties map[string]string) MessageBody {
	b := MessageBody{
		Content:         BuildMessageContent(content, html),
		Messagetype:     "RichText/Html",
		Contenttype:     "text",
		Clientmessageid: RandomClientMessageID(),
	}
	if amsReferences != nil {
		b.AMSReferences = amsReferences
	}
	if properties != nil {
		b.Properties = properties
	}
	return b
}

// PostResult is the send receipt envelope (capitalized keys — the POST
// answers OriginalArrivalTime, NOT the lowercase GET shape). The live
// API sends the field as a NUMBER (epoch-ms string value arrives as a
// JSON number — proven live Nov 10 2026, Kinda smoke: "cannot unmarshal
// number into Go struct field"), so it tolerates both forms.
type PostResult struct {
	OriginalArrivalTime flexibleString `json:"OriginalArrivalTime"`
}

// flexibleString accepts a JSON string or number (the string-or-number
// law from tokens.go expires_on, applied to the send receipt).
type flexibleString struct {
	s string
}

func (f *flexibleString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &f.s)
	}
	f.s = string(b) // number (or null → empty-ish literal)
	return nil
}

func (f flexibleString) String() string { return f.s }

// Arrival returns the receipt id ("ok" when the server sent none —
// PostMessage errors on that case, so this is only a display
// fallback).
func (p PostResult) Arrival() string {
	if p.OriginalArrivalTime.s == "" {
		return "ok"
	}
	return p.OriginalArrivalTime.s
}

// PostMessage posts a message and returns the Arrival receipt. LAW: a
// 2xx with NO receipt is an INDETERMINATE write outcome — the caller
// must re-read and verify by id before any retry, never blind re-send
// (a resent duplicate is a real message to a real recipient).
func PostMessage(ctx context.Context, c *Client, conversationID string, body MessageBody) (*PostResult, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	respBody, err := c.JSON(ctx, http.MethodPost,
		"/conversations/"+escapePathID(conversationID)+"/messages", raw,
		map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return nil, err
	}
	var result PostResult
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf(
			"send accepted but the receipt was unreadable (%v) — indeterminate write outcome: "+
				"re-read the thread (`messages <chat> --json`) and verify by id before any retry; never blind re-send", err)
	}
	if result.OriginalArrivalTime.s == "" {
		return nil, fmt.Errorf(
			"send accepted but no Arrival receipt returned — indeterminate write outcome: " +
				"re-read the thread (`messages <chat> --json`) and verify by id before any retry; never blind re-send")
	}
	return &result, nil
}

// SendMessage posts plain or HTML content (convenience over
// BuildMessageBody + PostMessage).
func SendMessage(ctx context.Context, c *Client, conversationID, content string, html bool) (*PostResult, error) {
	return PostMessage(ctx, c, conversationID, BuildMessageBody(content, html, nil, nil))
}

// EditMessage replaces one of YOUR messages in place (PUT on the
// message resource; id/timestamps/reactions preserved server-side).
// The PUT answers 204/EMPTY on success — tolerated (the naive
// JSON-parse dies "unexpected end of input" on it). content must be
// FINAL (BuildMessageContent) — this function never re-wraps.
func EditMessage(ctx context.Context, c *Client, conversationID, messageID, finalContent string) error {
	raw, err := json.Marshal(map[string]string{
		"content":     finalContent,
		"messagetype": "RichText/Html",
		"contenttype": "text",
	})
	if err != nil {
		return err
	}
	resp, err := c.Do(ctx, http.MethodPut,
		"/conversations/"+escapePathID(conversationID)+"/messages/"+escapePathID(messageID), raw,
		map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	return emptyTolerant(resp, "Edit")
}

// DeleteMessage removes one of YOUR messages (soft-delete: leaves a
// tombstone row with properties.deletetime; 200 + `null` body =
// success). Rides the worker header family (clientinfo variant +
// behavioroverride) exactly like the fork's deleteMessage.
func DeleteMessage(ctx context.Context, c *Client, conversationID, messageID string) error {
	raw, err := json.Marshal(map[string]string{
		"messagetype": "RichText/Html",
		"contenttype": "text",
		"content":     "<p></p>",
	})
	if err != nil {
		return err
	}
	resp, err := c.Do(ctx, http.MethodDelete,
		"/conversations/"+escapePathID(conversationID)+"/messages/"+escapePathID(messageID), raw,
		map[string]string{
			"Content-Type":     "application/json",
			"behavioroverride": "redirectAs404",
			"clientinfo":       config.WorkerClientInfo,
		})
	if err != nil {
		return err
	}
	return emptyTolerant(resp, "Delete")
}

// emptyTolerant treats an empty or "null" body on 2xx as success
// (fork editMessage/deleteMessage/setReaction).
func emptyTolerant(resp *Response, what string) error {
	text := strings.TrimSpace(string(resp.Body))
	if text == "" || text == "null" {
		if resp.OK() {
			return nil
		}
		return fmt.Errorf("%s failed: HTTP %d", what, resp.StatusCode)
	}
	if !resp.OK() {
		return fmt.Errorf("%s failed: %w", what, resp.Err())
	}
	return nil
}

// SetReaction PUTs the emotions sub-resource — the REST reaction lane
// (wire-captured Oct 23 2026): the PUT targets
// /messages/<id>/properties?name=emotions (the message-ROOT PUT 400s
// "Invalid message type") with the bare body
// {"emotions":{"key":...,"value":<now-ms>}} plus the worker header
// family. The same PUT toggles: re-putting an existing reaction of
// yours removes it.
func SetReaction(ctx context.Context, c *Client, conversationID, messageID, key string) error {
	raw, err := json.Marshal(map[string]interface{}{
		"emotions": map[string]interface{}{
			"key":   key,
			"value": timeNowMillis(),
		},
	})
	if err != nil {
		return err
	}
	resp, err := c.Do(ctx, http.MethodPut,
		"/conversations/"+escapePathID(conversationID)+"/messages/"+escapePathID(messageID)+"/properties?name=emotions",
		raw,
		map[string]string{
			"Content-Type":     "application/json",
			"behavioroverride": "redirectAs404",
			"clientinfo":       config.WorkerClientInfo,
		})
	if err != nil {
		return err
	}
	return emptyTolerant(resp, "Reaction")
}

// CreateDMThread opens (or reuses) a 1:1 thread between two MRIs via
// POST /threads with uniquerosterthread properties. The thread id comes
// from the Location header; the fallback constructs the deterministic
// id from the two sorted org uuids.
func CreateDMThread(ctx context.Context, c *Client, myMRI, theirMRI string) (string, error) {
	raw, err := json.Marshal(map[string]interface{}{
		"members": []map[string]string{
			{"id": myMRI, "role": "Admin"},
			{"id": theirMRI, "role": "Admin"},
		},
		"properties": map[string]interface{}{
			"threadType":         "chat",
			"fixedRoster":        true,
			"uniquerosterthread": true,
		},
	})
	if err != nil {
		return "", err
	}
	resp, err := c.Do(ctx, http.MethodPost,
		config.ThreadsBase(c.BaseURL)+"/threads", raw,
		map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return "", err
	}
	if !resp.OK() {
		return "", resp.Err()
	}
	location := resp.Header.Get("Location")
	if location == "" {
		location = resp.Header.Get("location")
	}
	if i := strings.Index(location, "/threads/"); i >= 0 {
		return location[i+len("/threads/"):], nil
	}
	uuids := []string{
		strings.TrimPrefix(myMRI, "8:orgid:"),
		strings.TrimPrefix(theirMRI, "8:orgid:"),
	}
	if uuids[0] > uuids[1] {
		uuids[0], uuids[1] = uuids[1], uuids[0]
	}
	return "19:" + uuids[0] + "_" + uuids[1] + "@unq.gbl.spaces", nil
}

// EscapeHTML escapes text for embedding into caller-built HTML
// (fork upload.ts escapeHtml).
func EscapeHTML(text string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
	)
	return r.Replace(text)
}
