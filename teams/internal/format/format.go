// Package format renders raw chatsvc objects into table rows and
// extracts the media/file/fluid payloads (port of the fork's
// formatting.ts + react.ts pure functions).
//
// LAWS encoded here:
//   - table timestamps render UTC by default; `--tz` converts the
//     TABLE render only — raw JSON fields and cached indexes stay UTC
//   - own messages show a BLANK sender (body + position confirm delivery)
//   - media/file/image-only messages render marker rows, never dropped
//   - FluidEmbedCard content NEVER renders into chatsvc HTML — flag it
//   - tombstones (empty content + properties.deletetime) are surfaced,
//     not hidden, not crashed on.
package format

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/sinjab/pont/teams/internal/api"
)

func urlParse(rawURL string) (*url.URL, error) { return url.Parse(rawURL) }

func lastPathSegment(u *url.URL) string {
	seg := path.Base(u.Path)
	if decoded, err := url.QueryUnescape(seg); err == nil {
		seg = decoded
	}
	return seg
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// StripHTML removes all tags (repeatedly, for nested/partial tags) and
// trims.
func StripHTML(text string) string {
	result := text
	tagRe := regexp.MustCompile(`<[^>]+>`)
	for {
		next := tagRe.ReplaceAllString(result, "")
		if next == result {
			break
		}
		result = next
	}
	return strings.TrimSpace(result)
}

// FormatTimestamp renders "2006-01-02 15:04" in UTC; falls back to the
// first 16 chars when the value is unparseable (fork formatTimestamp).
func FormatTimestamp(ts string) string {
	return FormatTimestampIn(ts, nil)
}

// FormatTimestampIn renders "2006-01-02 15:04" in loc (nil = UTC, the
// default render — byte-identical to FormatTimestamp); falls back to
// the first 16 chars when the value is unparseable. The --tz flag
// converts the RENDER only: stored/emitted instants stay UTC.
func FormatTimestampIn(ts string, loc *time.Location) string {
	if ts == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		if loc == nil {
			loc = time.UTC
		}
		return t.In(loc).Format("2006-01-02 15:04")
	}
	if len(ts) >= 16 {
		return ts[:16]
	}
	return ts
}

// ArrivalMillis parses an originalarrivaltime (RFC3339, any fractional
// width, offset or Z) into epoch MILLISECONDS.
func ArrivalMillis(ts string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return 0, false
	}
	return t.UnixMilli(), true
}

// SinceMillis reports whether the message's originalarrivaltime is at
// or after sinceMs — boundary INCLUSIVE (a message exactly at the
// epoch is kept). Messages with an absent/unparseable time are KEPT:
// the filter exists to drop provably-old history on a first ingest,
// not to hide unreadable real arrivals.
func SinceMillis(m *api.Message, sinceMs int64) bool {
	if m == nil {
		return true
	}
	ms, ok := ArrivalMillis(m.Originalarrivaltime)
	if !ok {
		return true
	}
	return ms >= sinceMs
}

// MakeShortId strips the prefix before the first ":" (e.g. "19:" or
// "8:orgid:") and the domain after "@" — the DISPLAY id body.
func MakeShortId(convID string) string {
	body := convID
	if i := strings.Index(body, ":"); i != -1 {
		body = body[i+1:]
	}
	if i := strings.Index(body, "@"); i != -1 {
		body = body[:i]
	}
	return body
}

// FormattedChat is one chats-table row (also the last_chats.json
// mirror shape — key names are the shadow-phase contract).
type FormattedChat struct {
	ShortID string `json:"short_id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Preview string `json:"preview"`
	Time    string `json:"time"`
	ID      string `json:"id"`
}

// ThreadProps decodes a conversation's threadProperties blob.
func ThreadProps(c *api.Conversation) map[string]interface{} {
	if c == nil || len(c.ThreadProperties) == 0 || string(c.ThreadProperties) == "null" {
		return map[string]interface{}{}
	}
	var m map[string]interface{}
	if err := json.Unmarshal(c.ThreadProperties, &m); err != nil {
		return map[string]interface{}{}
	}
	return m
}

func propString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// ConversationDisplayName derives the table name: topic (groups carry
// titles in threadProperties — displayName is absent), then "Chat with
// <lastMessage sender>", then the truncated id.
func ConversationDisplayName(c *api.Conversation) string {
	topic := strings.TrimSpace(propString(ThreadProps(c), "topic"))
	if topic != "" {
		return topic
	}
	if c.LastMessage != nil && c.LastMessage.Imdisplayname != "" {
		return "Chat with " + c.LastMessage.Imdisplayname
	}
	id := c.ID
	if len(id) > 50 {
		id = id[:50]
	}
	return id
}

// ConversationType maps thread properties to a type label.
func ConversationType(c *api.Conversation) string {
	tp := ThreadProps(c)
	if pt := propString(tp, "productThreadType"); pt != "" {
		return pt
	}
	switch propString(tp, "threadType") {
	case "meeting":
		return "Meeting"
	case "chat":
		return "Chat"
	case "space":
		return "Channel"
	case "streamofnotifications", "streamofmentions":
		return "System"
	}
	return "Chat"
}

// AssignShortIDs picks the minimal ≥4-char unique suffix per entry
// (mutates entries). Display-id prefixes CHURN between chats runs —
// that churn is why the resolver suffix-matches and why callers should
// record full ids.
func AssignShortIDs(entries []*FormattedChat, minLen int) {
	if minLen <= 0 {
		minLen = 4
	}
	if len(entries) == 0 {
		return
	}
	maxLen := minLen
	for _, e := range entries {
		if l := len(MakeShortId(e.ID)); l > maxLen {
			maxLen = l
		}
	}
	length := minLen
	for length <= maxLen {
		seen := map[string]int{}
		for _, e := range entries {
			h := MakeShortId(e.ID)
			suffix := h
			if len(h) > length {
				suffix = h[len(h)-length:]
			}
			seen[suffix]++
		}
		unique := true
		for _, n := range seen {
			if n > 1 {
				unique = false
				break
			}
		}
		if unique {
			break
		}
		length++
	}
	for _, e := range entries {
		h := MakeShortId(e.ID)
		if len(h) > length {
			e.ShortID = h[len(h)-length:]
		} else {
			e.ShortID = h
		}
	}
}

// FormatChatList builds the chats-table rows, skipping 48: system
// feeds (they stay in --json output — raw includes system
// conversations the table hides).
func FormatChatList(conversations []*api.Conversation) []*FormattedChat {
	return FormatChatListIn(conversations, nil)
}

// FormatChatListIn is FormatChatList with a render zone for the Time
// column (nil = UTC, the default law). The last_chats.json mirror
// stays UTC — callers saving the index use the default variant.
func FormatChatListIn(conversations []*api.Conversation, loc *time.Location) []*FormattedChat {
	var out []*FormattedChat
	for _, conv := range conversations {
		if conv == nil || strings.HasPrefix(conv.ID, "48:") {
			continue
		}
		preview := ""
		var lastBody, lastSender, lastTime string
		if conv.LastMessage != nil {
			lastBody = StripHTML(conv.LastMessage.Content)
			lastSender = conv.LastMessage.Imdisplayname
			lastTime = FormatTimestampIn(conv.LastMessage.Originalarrivaltime, loc)
		}
		if lastSender != "" && lastBody != "" {
			preview = lastSender + ": " + truncateStr(lastBody, 60)
		} else if lastBody != "" {
			preview = truncateStr(lastBody, 80)
		}
		out = append(out, &FormattedChat{
			ShortID: "",
			Name:    ConversationDisplayName(conv),
			Type:    ConversationType(conv),
			Preview: preview,
			Time:    lastTime,
			ID:      conv.ID,
		})
	}
	AssignShortIDs(out, 4)
	return out
}

// truncateStr truncates by RUNES — byte slicing splits multi-byte
// UTF-8 (Arabic) mid-character and writes invalid UTF-8 into
// last_chats.json and terminal output.
func truncateStr(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// FormattedMessage is one messages-table row.
type FormattedMessage struct {
	Time   string
	Sender string
	Body   string
	ID     string
	Flags  []string // watch-stream markers: media/file/image/fluid/tombstone
}

// MediaInfo is an extracted playable media payload.
type MediaInfo struct {
	URL      string
	Duration string
	Kind     string
}

type cardEntry struct {
	CardClientID string `json:"cardClientId"`
	AppID        string `json:"appId"`
	ContentType  string `json:"contentType"` // top-level (our own voice cards)
	Content      struct {
		Duration     string `json:"duration"`
		ContentType  string `json:"contentType"`
		ComponentURL string `json:"componentUrl"`
		Media        []struct {
			URL string `json:"url"`
		} `json:"media"`
	} `json:"content"`
}

func parseCards(m *api.Message) []cardEntry {
	if m == nil || m.Properties == nil || len(m.Properties.Cards) == 0 {
		return nil
	}
	var cards []cardEntry
	if err := json.Unmarshal([]byte(m.Properties.CardsStr()), &cards); err != nil {
		return nil
	}
	return cards
}

var durationRe = regexp.MustCompile(`PT(?:(\d+)M)?(\d+)S`)
var imgSrcRe = regexp.MustCompile(`<img[^>]+src="(https://[^"]+/objects/[^"]+)"`)
var imgWidthRe = regexp.MustCompile(`<img[^>]+width="(\d+)"`)

// ExtractMedia pulls the playable URL + duration out of the message's
// properties.cards (voice notes and card-based media). The audio-card
// contentType can ride the TOP-LEVEL card field (our own voice cards)
// or the nested content object (received cards) — both classify.
func ExtractMedia(m *api.Message) *MediaInfo {
	for _, c := range parseCards(m) {
		if len(c.Content.Media) > 0 && c.Content.Media[0].URL != "" {
			dur := "?"
			if dm := durationRe.FindStringSubmatch(c.Content.Duration); dm != nil {
				dur = ""
				if dm[1] != "" {
					dur = dm[1] + "m"
				}
				dur += dm[2] + "s"
			}
			kind := "media"
			if strings.Contains(c.ContentType, "audio") ||
				strings.Contains(c.Content.ContentType, "audio") {
				kind = "voice note"
			}
			return &MediaInfo{URL: c.Content.Media[0].URL, Duration: dur, Kind: kind}
		}
	}
	return nil
}

// ExtractImage pulls the inline-image object URL out of the raw HTML
// (the downloadable /objects/…/views/imgo sits in the <img src>).
func ExtractImage(m *api.Message) *MediaInfo {
	if m == nil {
		return nil
	}
	if match := imgSrcRe.FindStringSubmatch(m.Content); match != nil {
		url := strings.ReplaceAll(match[1], "&amp;", "&")
		dim := "?"
		if dm := imgWidthRe.FindStringSubmatch(m.Content); dm != nil {
			dim = dm[1] + "w"
		}
		return &MediaInfo{URL: url, Duration: dim, Kind: "image"}
	}
	return nil
}

// FileInfo is an extracted file attachment.
type FileInfo struct {
	FileName  string
	ObjectURL string
	URL       string
}

type fileEntry struct {
	FileName          string `json:"fileName"`
	ObjectURL         string `json:"objectUrl"`
	BotFileProperties struct {
		URL string `json:"url"`
	} `json:"botFileProperties"`
}

// ExtractFile pulls the first file attachment (name + pre-authed
// tempauth URL with the SharePoint objectUrl as fallback).
func ExtractFile(m *api.Message) *FileInfo {
	if m == nil || m.Properties == nil || len(m.Properties.Files) == 0 {
		return nil
	}
	var files []fileEntry
	if err := json.Unmarshal([]byte(m.Properties.FilesStr()), &files); err != nil {
		return nil
	}
	for _, f := range files {
		if f.FileName != "" {
			url := f.BotFileProperties.URL
			if url == "" {
				url = f.ObjectURL
			}
			return &FileInfo{FileName: f.FileName, ObjectURL: f.ObjectURL, URL: url}
		}
	}
	return nil
}

// FluidCardInfo identifies a FluidEmbedCard on a message.
type FluidCardInfo struct {
	CardClientID string
	ComponentURL string
}

// ExtractFluidCard finds the FluidEmbedCard (live code-block/Loop
// component) whose content NEVER renders into the chatsvc HTML.
func ExtractFluidCard(m *api.Message) *FluidCardInfo {
	for _, c := range parseCards(m) {
		if c.AppID == "FluidEmbedCard" && c.Content.ComponentURL != "" {
			return &FluidCardInfo{CardClientID: c.CardClientID, ComponentURL: c.Content.ComponentURL}
		}
	}
	return nil
}

// IsTombstone: empty content + properties.deletetime = a deleted
// message (content unrecoverable via the API). The property has been
// observed as a string epoch; a numeric variant still matches (the
// raw value is non-empty and not null).
func IsTombstone(m *api.Message) bool {
	if m == nil || m.Properties == nil || len(m.Properties.Deletetime) == 0 {
		return false
	}
	raw := string(m.Properties.Deletetime)
	return raw != "" && raw != "null"
}

// displayable messagetypes (fork formatMessage filter).
func displayableMessageType(t string) bool {
	switch t {
	case "RichText/Html", "Text", "RichText":
		return true
	}
	return false
}

// FormatMessage renders one table row; nil only for rows that are
// neither displayable text nor a recognizable marker class. OWN
// messages keep their BLANK sender (the API leaves imdisplayname empty
// for the authenticated user — body + position confirm delivery).
func FormatMessage(m *api.Message) *FormattedMessage {
	return FormatMessageIn(m, nil)
}

// FormatMessageIn is FormatMessage with a render zone for the Time
// column (nil = UTC, the default law).
func FormatMessageIn(m *api.Message, loc *time.Location) *FormattedMessage {
	if m == nil || !displayableMessageType(m.Messagetype) {
		return nil
	}
	row := &FormattedMessage{
		Time:   FormatTimestampIn(m.Originalarrivaltime, loc),
		Sender: m.Imdisplayname, // verbatim — "" for own messages
		ID:     m.ID,
	}
	content := StripHTML(m.Content)

	// Attachment flags are derived INDEPENDENTLY of the text so
	// captioned media/file rows keep their routing flags.
	media := ExtractMedia(m)
	file := ExtractFile(m)
	img := ExtractImage(m)
	fluid := ExtractFluidCard(m)
	if media != nil {
		row.Flags = append(row.Flags, "media")
	}
	if file != nil {
		row.Flags = append(row.Flags, "file")
	}
	if img != nil {
		row.Flags = append(row.Flags, "image")
	}
	if fluid != nil {
		row.Flags = append(row.Flags, "fluid")
	}

	if content == "" {
		// Media/file/image-only messages carry no text — marker rows.
		switch {
		case media != nil:
			row.Body = "[" + media.Kind + " " + media.Duration + " — media id " + m.ID + "]"
		case file != nil:
			row.Body = "[file: " + file.FileName + " — file id " + m.ID + "]"
		case img != nil:
			row.Body = "[" + img.Kind + " " + img.Duration + " — img id " + m.ID + "]"
		case fluid != nil:
			row.Body = "[FLUID-CARD " + truncateStr(fluid.CardClientID, 8) +
				" — content hidden from the API; run: teamsctl fluid <chat> " + m.ID + "]"
		case IsTombstone(m):
			row.Body = "[deleted — tombstone id " + m.ID + "]"
			row.Flags = append(row.Flags, "tombstone")
		default:
			return nil
		}
		return row
	}

	if img != nil {
		content += " [" + img.Kind + " " + img.Duration + " — img id " + m.ID + "]"
	}
	if fluid != nil {
		content += " [FLUID-CARD " + truncateStr(fluid.CardClientID, 8) +
			" — hidden content; teamsctl fluid <chat> " + m.ID + "]"
	}
	row.Body = content
	return row
}

// EmotionUser is one reactor inside an emotion.
type EmotionUser struct {
	MRI string `json:"mri"`
}

// Emotion is one emotions[] entry.
type Emotion struct {
	Key   string        `json:"key"`
	Users []EmotionUser `json:"users"`
}

// GetEmotions reads the emotions property, tolerating stringified JSON.
func GetEmotions(m *api.Message) []Emotion {
	if m == nil || m.Properties == nil || len(m.Properties.Emotions) == 0 {
		return nil
	}
	raw := m.Properties.Emotions
	var emotions []Emotion
	if err := json.Unmarshal(raw, &emotions); err == nil {
		return emotions
	}
	// stringified variant
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		_ = json.Unmarshal([]byte(s), &emotions)
	}
	return emotions
}

// HasMyReaction reports whether myMRI currently holds the reaction.
func HasMyReaction(m *api.Message, key, myMRI string) bool {
	for _, e := range GetEmotions(m) {
		if e.Key != key {
			continue
		}
		for _, u := range e.Users {
			if u.MRI == myMRI {
				return true
			}
		}
	}
	return false
}

// PickTargetMessage picks the react target: the message with the given
// id (content-bearing), else the newest renderable Message row.
func PickTargetMessage(messages []*api.Message, messageID string) *api.Message {
	if messageID != "" {
		for _, m := range messages {
			if m.ID == messageID && m.Content != "" {
				return m
			}
		}
		return nil
	}
	for _, m := range messages {
		if m.Type != "Message" || m.Content == "" {
			continue
		}
		return m
	}
	return nil
}

var entityRes = strings.NewReplacer(
	"&nbsp;", " ",
	"&amp;", "&",
	"&lt;", "<",
	"&gt;", ">",
	"&quot;", `"`,
	"&#39;", "'",
)

// SearchSnippet strips HTML + entities and collapses whitespace to a
// short distinctive snippet (for locating the row). Errors on card
// messages that carry no searchable text — the pre-flight guard.
// Truncation is by RUNES (Arabic content must stay valid UTF-8).
func SearchSnippet(m *api.Message, maxLen int) (string, error) {
	if maxLen <= 0 {
		maxLen = 48
	}
	wsRe := regexp.MustCompile(`\s+`)
	text := strings.TrimSpace(wsRe.ReplaceAllString(entityRes.Replace(StripHTML(m.Content)), " "))
	if text == "" {
		return "", errNoSearchableText
	}
	if runes := []rune(text); len(runes) > maxLen {
		text = string(runes[:maxLen])
	}
	return text, nil
}

// ErrNoSearchableText: VN/audio-card messages carry no text — react
// refuses them (proven Nov 3 2026); the raw PUT lane still works.
var errNoSearchableText = &simpleError{"Target message has no searchable text content."}

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

// RecordingRef is one meeting recording found in a thread.
type RecordingRef struct {
	Name    string
	Date    string
	FileURL string
	Host    string
}

var (
	origNameRe   = regexp.MustCompile(`<OriginalName\s+v="([^"]*)"`)
	titleRe      = regexp.MustCompile(`<Title>([^<]*)</Title>`)
	anchorRe     = regexp.MustCompile(`<a\s+href="([^"]*)"`)
	sharePointRe = regexp.MustCompile(`sharepoint\.com`)
)

func matchAttr(xml string, re *regexp.Regexp) string {
	if m := re.FindStringSubmatch(xml); m != nil {
		return strings.TrimSpace(strings.ReplaceAll(m[1], "&amp;", "&"))
	}
	return ""
}

// RecordingName derives a human name: OriginalName, then Title, then
// the URL's last path segment.
func RecordingName(xml, fileURL string) string {
	if original := matchAttr(xml, origNameRe); original != "" {
		return original
	}
	if title := matchAttr(xml, titleRe); title != "" {
		return title
	}
	if u, err := urlParse(fileURL); err == nil {
		seg := lastPathSegment(u)
		if seg != "" {
			return seg
		}
	}
	return "Recording"
}

// ParseRecordings scans a thread for RichText/Media_CallRecording
// messages with finished (non-empty href) SharePoint sharing links;
// deduped by URL.
func ParseRecordings(messages []*api.Message) []*RecordingRef {
	seen := map[string]bool{}
	var out []*RecordingRef
	for _, m := range messages {
		if m == nil || m.Messagetype != "RichText/Media_CallRecording" {
			continue
		}
		fileURL := matchAttr(m.Content, anchorRe)
		if fileURL == "" || !sharePointRe.MatchString(strings.ToLower(fileURL)) {
			continue
		}
		if seen[fileURL] {
			continue
		}
		seen[fileURL] = true
		host := hostOf(fileURL)
		if host == "" {
			continue
		}
		out = append(out, &RecordingRef{
			Name:    RecordingName(m.Content, fileURL),
			Date:    FormatTimestamp(m.Originalarrivaltime),
			FileURL: fileURL,
			Host:    host,
		})
	}
	return out
}
