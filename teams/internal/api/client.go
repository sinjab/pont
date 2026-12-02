// client.go — HTTP clients carrying the chatsvc header laws, plus the
// credential-safe media download lane and URL redaction.
//
// LAW (proven, cli-internals "raw chatsvc recipe"): the ic3 Bearer
// ALONE gets 911 Authentication failed. The full worker header family
// must ride every chatsvc request: x-ms-test-user: False,
// x-ms-migration: True, behavioroverride: redirectAs404, clientinfo
// (constant lifted from the fork bundle — config.ClientInfo).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/config"
)

// Client is a scoped API client (base URL + per-request headers).
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Headers map[string]string
}

// Response is a completed request.
type Response struct {
	StatusCode int
	Body       []byte
	Header     http.Header
}

// OK reports 2xx.
func (r *Response) OK() bool { return r.StatusCode >= 200 && r.StatusCode < 300 }

// Err builds the fork's error shape: "HTTP <status>: <body[:200]>".
func (r *Response) Err() error {
	return fmt.Errorf("HTTP %d: %s", r.StatusCode, truncate(string(r.Body), 200))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func newClient(base string, headers map[string]string) *Client {
	return &Client{
		BaseURL: base,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		Headers: headers,
	}
}

// NewChatClient builds the chatsvc client for a region + ic3 token.
func NewChatClient(token, region string) *Client {
	return newClient(config.ChatsvcBaseURL(region), map[string]string{
		"Authorization":    "Bearer " + token,
		"x-ms-test-user":   "False",
		"x-ms-migration":   "True",
		"behavioroverride": "redirectAs404",
		"clientinfo":       config.ClientInfo,
	})
}

// NewSearchClient builds the substrate people-search client.
func NewSearchClient(token string) *Client {
	return newClient(config.SearchBase, map[string]string{
		"Authorization":    "Bearer " + token,
		"Content-Type":     "application/json",
		"x-client-version": "T2.1",
	})
}

// NewStreamClient builds the SharePoint/Stream client (host-scoped
// Bearer for recordings/transcripts).
func NewStreamClient(host, token string) *Client {
	return newClient("https://"+host, map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	})
}

// Do issues a request. path may be absolute (syncState URLs) or
// relative to BaseURL. extra headers merge over the client defaults.
// Transport errors are redacted (URL query strings can carry tempauth
// credentials).
func (c *Client) Do(ctx context.Context, method, path string, body []byte, extra map[string]string) (*Response, error) {
	full := path
	if !bytes.HasPrefix([]byte(path), []byte("http")) {
		full = c.BaseURL + path
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, full, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, RedactURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, RedactURLError(err)
	}
	return &Response{StatusCode: resp.StatusCode, Body: raw, Header: resp.Header}, nil
}

// JSON issues a request and asserts 2xx (fork assertOk +
// jsonOrThrow behavior).
func (c *Client) JSON(ctx context.Context, method, path string, body []byte, extra map[string]string) (json.RawMessage, error) {
	resp, err := c.Do(ctx, method, path, body, extra)
	if err != nil {
		return nil, err
	}
	if !resp.OK() {
		return nil, resp.Err()
	}
	return json.RawMessage(resp.Body), nil
}

// Get issues a GET with the JSON content type and asserts 2xx.
func (c *Client) Get(ctx context.Context, path string, extra map[string]string) (json.RawMessage, error) {
	hdrs := map[string]string{"Content-Type": "application/json"}
	for k, v := range extra {
		hdrs[k] = v
	}
	return c.JSON(ctx, http.MethodGet, path, nil, hdrs)
}

// ---------------------------------------------------------------------------
// Credential-safe media downloads

// mediaHostSuffixes are the ONLY hosts the ic3 Bearer may ever be sent
// to: Teams' AMS object stores. A message sender controls card/image
// URLs — attaching the Bearer anywhere else is token exfiltration.
var mediaHostSuffixes = []string{
	".asyncgw.teams.microsoft.com",
	".asm.skype.com",
}

// HostAllowsBearer reports whether a host is in the AMS allowlist.
func HostAllowsBearer(host string) bool {
	host = strings.ToLower(host)
	// Strip port if present.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	for _, suffix := range mediaHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// mediaHTTPClient follows redirects ONLY while every hop stays inside
// the Bearer allowlist (credentials ride the redirect chain).
func mediaHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !HostAllowsBearer(req.URL.Host) {
				return fmt.Errorf(
					"redirect to non-Teams host %s refused (the Bearer may only reach *.asyncgw.teams.microsoft.com / *.asm.skype.com)",
					redactURL(req.URL))
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// MediaGet downloads an AMS media object with the ic3 Bearer — only on
// allowlisted hosts. Any other host is refused BEFORE any network
// contact.
func MediaGet(ctx context.Context, token, rawURL string) (*Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("media URL unparseable")
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("refusing non-https media URL")
	}
	if !HostAllowsBearer(u.Host) {
		return nil, fmt.Errorf(
			"refusing to send the Teams token to %s — not an AMS media host "+
				"(*.asyncgw.teams.microsoft.com / *.asm.skype.com); the URL came from a chat message",
			redactURL(u))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := mediaHTTPClient().Do(req)
	if err != nil {
		return nil, RedactURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, RedactURLError(err)
	}
	return &Response{StatusCode: resp.StatusCode, Body: body, Header: resp.Header}, nil
}

// PlainDownload downloads a pre-authed URL (file-card tempauth links)
// with NO credentials attached; redirects are followed (download.aspx
// hops), still https-only, with a timeout.
func PlainDownload(ctx context.Context, rawURL string) (*Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("download URL unparseable")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("refusing non-http(s) download URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, RedactURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, RedactURLError(err)
	}
	return &Response{StatusCode: resp.StatusCode, Body: body, Header: resp.Header}, nil
}

// ---------------------------------------------------------------------------
// URL redaction

// redactURLStr is the string form of redactURL.
func redactURLStr(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return redactURL(u)
	}
	return "(unparseable url)"
}

// redactURL strips the query (tempauth tokens, SAS signatures) and any
// credentials from a URL for safe display.
func redactURL(u *url.URL) string {
	if u == nil {
		return "(nil)"
	}
	safe := *u
	safe.User = nil
	if safe.RawQuery != "" {
		safe.RawQuery = "…"
	}
	return safe.String()
}

// RedactURLError makes a transport error safe to print: *url.Error
// embeds the full request URL (query strings can carry tempauth
// credentials), so the URL is reduced to scheme://host/path?…
func RedactURLError(err error) error {
	if err == nil {
		return nil
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s %s: %v",
			uerr.Op, redactURLStr(uerr.URL), uerr.Err)
	}
	return err
}
