// ams.go — the native voice-note chain over the AMS media service.
//
// Wire format (reverse-engineered Oct 23 2026 from a real VN + live
// probes; every step proven on-thread):
//  1. POST /v1/<orgid>/aadtokenauth (ic3 Bearer, UA "skypeteams/<ver>",
//     clientinfo hdr) → 204 + AMS session cookies (authtoken_asm*).
//     orgid = the USER's oid from the ic3 JWT (the fork hardcoded it;
//     teamsctl derives it — same value, no secret in source).
//  2. POST /v1/objects/ {"model":"default","type":"sharing/audio",
//     "permissions":{"anyone":["read"]}} → object id. type
//     sharing/audio (NOT audio/mp4) is the key: it materializes the
//     /views/audio slot real VNs serve from.
//  3. PUT /v1/objects/<id>/content/audio (audio/mp4 bytes) → 201.
//  4. chatsvc POST: amsreferences=[oid]; content span whose itemid ==
//     cardClientId (the renderer binding — without it the message
//     renders as "something, not a voice message"); properties.cards
//     JSON-string audio card pointing at /views/audio with ISO duration.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/sinjab/pont/teams/internal/config"
)

// doHTTP issues a raw request against an absolute URL with explicit
// headers (used by the AMS + SharePoint lanes, which must NOT ride the
// chatsvc client's default header set).
func doHTTP(ctx context.Context, hc *http.Client, method, url string, body []byte, headers map[string]string) (*Response, error) {
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: resp.StatusCode, Body: raw, Header: resp.Header}, nil
}

// VoiceOptions carries the voice-note parameters.
type VoiceOptions struct {
	Token           string // ic3 bearer
	OrgID           string // user oid (from the ic3 JWT claims)
	DurationSeconds int
}

// SendVoiceMessage runs the full AMS chain and posts the audio card.
// Returns the Arrival receipt.
func SendVoiceMessage(ctx context.Context, c *Client, opts VoiceOptions, conversationID string, audio []byte) (*PostResult, error) {
	if opts.OrgID == "" {
		return nil, fmt.Errorf("voice: no org id (ic3 token carried no oid claim)")
	}
	if opts.DurationSeconds < 1 {
		opts.DurationSeconds = 1
	}

	// 1. AMS session registration (tenant-scoped path).
	regResp, err := doHTTP(ctx, c.HTTP, http.MethodPost,
		config.AMSBase+"/"+opts.OrgID+"/aadtokenauth", []byte(""),
		map[string]string{
			"Authorization": "Bearer " + opts.Token,
			"User-Agent":    config.AMSUserAgent,
			"clientinfo":    config.WorkerClientInfo,
			"Content-Type":  "application/json",
		})
	if err != nil {
		return nil, fmt.Errorf("AMS registration failed: %w", err)
	}
	// 204 is the proven success; accept the whole 2xx family.
	if regResp.StatusCode < 200 || regResp.StatusCode >= 300 {
		return nil, fmt.Errorf("AMS registration failed: HTTP %d", regResp.StatusCode)
	}
	var cookieParts []string
	for _, v := range regResp.Header.Values("Set-Cookie") {
		nameVal := strings.SplitN(v, ";", 2)[0]
		if nameVal != "" && !containsCookie(cookieParts, nameVal) {
			cookieParts = append(cookieParts, nameVal)
		}
	}
	cookie := strings.Join(cookieParts, "; ")

	amsHeaders := func(extra map[string]string) map[string]string {
		h := map[string]string{
			"Authorization": "Bearer " + opts.Token,
			"User-Agent":    config.AMSUserAgent,
			"clientinfo":    config.WorkerClientInfo,
			"Cookie":        cookie,
		}
		for k, v := range extra {
			h[k] = v
		}
		return h
	}

	// 2. Allocate a sharing/audio object.
	allocBody, _ := json.Marshal(map[string]interface{}{
		"model":       "default",
		"type":        "sharing/audio",
		"permissions": map[string][]string{"anyone": {"read"}},
	})
	allocResp, err := doHTTP(ctx, c.HTTP, http.MethodPost,
		config.AMSBase+"/objects/", allocBody,
		amsHeaders(map[string]string{"Content-Type": "application/json"}))
	if err != nil {
		return nil, err
	}
	if !allocResp.OK() {
		return nil, fmt.Errorf("AMS allocation failed: %s", allocResp.Err())
	}
	var alloc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(allocResp.Body, &alloc); err != nil {
		return nil, err
	}
	if alloc.ID == "" {
		return nil, fmt.Errorf("AMS allocation returned no object id")
	}

	// 3. Upload the bytes into the audio slot.
	upResp, err := doHTTP(ctx, c.HTTP, http.MethodPut,
		config.AMSBase+"/objects/"+alloc.ID+"/content/audio", audio,
		amsHeaders(map[string]string{"Content-Type": "audio/mp4"}))
	if err != nil {
		return nil, err
	}
	if !upResp.OK() {
		return nil, fmt.Errorf("AMS upload failed: %s", upResp.Err())
	}

	// 4. Post the itemid-bound audio-card message.
	cardID := strings.ReplaceAll(newUUID(), "-", "")
	duration := "PT" + strconv.Itoa(opts.DurationSeconds) + "S"
	cards, err := json.Marshal([]map[string]interface{}{
		{
			"cardClientId": cardID,
			"content": map[string]interface{}{
				"duration": duration,
				"media":    []map[string]string{{"url": config.AMSBase + "/objects/" + alloc.ID + "/views/audio"}},
			},
			"contentType": "application/vnd.microsoft.card.audio",
		},
	})
	if err != nil {
		return nil, err
	}
	body := MessageBody{
		Content: fmt.Sprintf(
			`<div><span itemscope="" itemid="%s" itemtype="http://schema.skype.com/InputExtension"></span></div>`,
			cardID),
		Messagetype:     "RichText/Html",
		Contenttype:     "text",
		AMSReferences:   AMSRefList(alloc.ID),
		Clientmessageid: RandomClientMessageID(),
		Properties:      map[string]string{"cards": string(cards)},
	}
	return PostMessage(ctx, c, conversationID, body)
}

func containsCookie(parts []string, nameVal string) bool {
	name := strings.SplitN(nameVal, "=", 2)[0]
	for _, p := range parts {
		if strings.SplitN(p, "=", 2)[0] == name {
			return true
		}
	}
	return false
}
