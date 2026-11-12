// format_test.go — rendering laws: UTC timestamps, marker rows,
// tombstones, emotions, recordings parsing.
package format

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sinjab/pont/teams/internal/api"
)

func ptr[T any](v T) *T { return &v }

func msg(mt, content string) *api.Message {
	return &api.Message{Messagetype: mt, Content: content, ID: "1000"}
}

// UTC LAW: table timestamps render UTC by default — the API's
// originalarrivaltime is already UTC; --tz converts the TABLE render
// only (raw JSON and indexes stay UTC).
func TestFormatTimestampUTC(t *testing.T) {
	if got := FormatTimestamp("2026-11-10T07:53:53.9540000Z"); got != "2026-11-10 07:53" {
		t.Errorf("UTC render = %q, want 2026-11-10 07:53", got)
	}
	// A +04:00 offset input still renders its UTC instant.
	if got := FormatTimestamp("2026-11-10T11:53:53.9540000+04:00"); got != "2026-11-10 07:53" {
		t.Errorf("offset input renders UTC: %q", got)
	}
	if got := FormatTimestamp(""); got != "" {
		t.Errorf("empty: %q", got)
	}
	if got := FormatTimestamp("garbage"); got != "garbage" {
		t.Errorf("unparseable falls back verbatim: %q", got)
	}
}

func TestStripHTML(t *testing.T) {
	if got := StripHTML("<div>\r\n<p>hello <b>world</b></p>\r\n</div>"); got != "hello world" {
		t.Errorf("StripHTML = %q", got)
	}
	if got := StripHTML("<p>a&lt;b</p>"); got != "a&lt;b" {
		t.Errorf("entities are NOT decoded here (searchSnippet handles that): %q", got)
	}
}

func TestMakeShortId(t *testing.T) {
	// Fork-exact: strips only the prefix before the FIRST ":" (an MRI
	// keeps its "orgid:" part) and the domain after "@".
	cases := map[string]string{
		"19:aaaaaaaa-abc@unq.gbl.spaces": "aaaaaaaa-abc",
		"19:abcdef01234@thread.v2":       "abcdef01234",
		"8:orgid:aaaaaaaa-bbbb":          "orgid:aaaaaaaa-bbbb",
		"48:notifications":               "notifications",
	}
	for in, want := range cases {
		if got := MakeShortId(in); got != want {
			t.Errorf("MakeShortId(%q) = %q, want %q", in, got, want)
		}
	}
}

// AssignShortIDs: minimal ≥4 unique suffixes; churn re-picks lengths.
func TestAssignShortIDs(t *testing.T) {
	entries := []*FormattedChat{
		{ID: "19:aaaaaaaa@unq.gbl.spaces"},
		{ID: "19:bbbbbbbb@unq.gbl.spaces"},
	}
	AssignShortIDs(entries, 4)
	if entries[0].ShortID != "aaaa" || entries[1].ShortID != "bbbb" {
		t.Errorf("short ids: %q %q", entries[0].ShortID, entries[1].ShortID)
	}
	// Collision forces longer suffixes.
	col := []*FormattedChat{
		{ID: "19:x-ea6f@unq.gbl.spaces"},
		{ID: "19:y-ea6f@unq.gbl.spaces"},
	}
	AssignShortIDs(col, 4)
	if col[0].ShortID == col[1].ShortID {
		t.Errorf("colliding suffixes must lengthen: %q", col[0].ShortID)
	}
	if len(col[0].ShortID) != 6 { // x-ea6f / y-ea6f
		t.Errorf("expected 6-char suffixes, got %q %q", col[0].ShortID, col[1].ShortID)
	}
}

func vnMessage() *api.Message {
	cards := `[{"cardClientId":"abc123","content":{"duration":"PT1M41S","contentType":"application/vnd.microsoft.card.audio","media":[{"url":"https://eu-prod.asyncgw.teams.microsoft.com/v1/objects/OBJ1/views/audio"}]},"contentType":"application/vnd.microsoft.card.audio"}]`
	return &api.Message{
		Messagetype: "RichText/Html",
		Content:     "",
		ID:          "1793864837889",
		Properties:  &api.MessageProperties{Cards: json.RawMessage(strconv.Quote(cards))},
	}
}

func TestFormatMessageMarkerRows(t *testing.T) {
	// Voice note: empty content + cards → marker row, never dropped.
	row := FormatMessage(vnMessage())
	if row == nil {
		t.Fatal("VN row must not be dropped")
	}
	if !strings.Contains(row.Body, "[voice note 1m41s") || !strings.Contains(row.Body, "media id 1793864837889") {
		t.Errorf("VN marker: %q", row.Body)
	}

	// File attachment.
	files := `[{"fileName":"report.pdf","objectUrl":"https://x/obj","botFileProperties":{"url":"https://tempauth"}}]`
	fmsg := &api.Message{Messagetype: "RichText/Html", ID: "22",
		Properties: &api.MessageProperties{Files: json.RawMessage(strconv.Quote(files))}}
	frow := FormatMessage(fmsg)
	if frow == nil || !strings.Contains(frow.Body, "[file: report.pdf — file id 22]") {
		t.Fatalf("file marker: %#v", frow)
	}

	// Inline image (img src in content).
	imsg := msg("RichText/Html",
		`<p>caption</p><img src="https://eu-api.asm.skype.com/v1/objects/O9/views/imgo" width="800">`)
	irow := FormatMessage(imsg)
	if irow == nil || !strings.Contains(irow.Body, "caption [image 800w — img id 1000]") {
		t.Fatalf("image marker: %q", irow.Body)
	}

	// FluidEmbedCard: hidden content flagged.
	fluid := `[{"appId":"FluidEmbedCard","cardClientId":"fluid1234567890","content":{"componentUrl":"https://x/f"}}]`
	flmsg := &api.Message{Messagetype: "RichText/Html", ID: "33", Content: "<p>see this query</p>",
		Properties: &api.MessageProperties{Cards: json.RawMessage(strconv.Quote(fluid))}}
	flrow := FormatMessage(flmsg)
	if flrow == nil || !strings.Contains(flrow.Body, "[FLUID-CARD fluid123") ||
		!strings.Contains(flrow.Body, "teamsctl fluid <chat> 33") {
		t.Fatalf("fluid flag: %q", flrow.Body)
	}

	// TOMBSTONE LAW: empty content + properties.deletetime = surfaced
	// tombstone, not a crash, not dropped.
	tomb := &api.Message{Messagetype: "RichText/Html", ID: "44",
		Properties: &api.MessageProperties{Deletetime: json.RawMessage(`"1794297000000"`)}}
	trow := FormatMessage(tomb)
	if trow == nil || !strings.Contains(trow.Body, "[deleted — tombstone id 44]") {
		t.Fatalf("tombstone must surface: %#v", trow)
	}
	if !IsTombstone(tomb) {
		t.Error("IsTombstone")
	}
	if IsTombstone(vnMessage()) {
		t.Error("a VN is NOT a tombstone (no deletetime)")
	}
}

func TestFormatMessageOwnSenderBlank(t *testing.T) {
	// Own messages show a BLANK imdisplayname in the raw — the table
	// KEEPS it blank (fork parity: `imdisplayname ?? ""`); body +
	// position confirm delivery. Watch JSONL consumers rely on the
	// distinction between own ("") and unknown senders.
	m := msg("RichText/Html", "<p>تم</p>")
	m.Imdisplayname = ""
	row := FormatMessage(m)
	if row == nil {
		t.Fatal("own row dropped")
	}
	if row.Sender != "" {
		t.Errorf("own-message sender must render BLANK, got %q", row.Sender)
	}
	if row.Body != "تم" {
		t.Fatalf("own row body: %#v", row)
	}
	// Non-displayable types dropped (reaction events, read receipts).
	if FormatMessage(msg("RichText/Media_Card", "<x/>")) != nil {
		t.Error("non-displayable messagetype must drop")
	}
}

func TestEmotionsAndHasMyReaction(t *testing.T) {
	emotions := json.RawMessage(`[{"key":"heart","users":[{"mri":"8:orgid:ME"}]}]`)
	m := &api.Message{Properties: &api.MessageProperties{Emotions: emotions}}
	if !HasMyReaction(m, "heart", "8:orgid:ME") {
		t.Error("my heart must register")
	}
	if HasMyReaction(m, "heart", "8:orgid:SOMEONE") {
		t.Error("someone else's heart must not register as mine")
	}
	if HasMyReaction(m, "like", "8:orgid:ME") {
		t.Error("wrong key must not register")
	}
	// Stringified emotions variant tolerated.
	m2 := &api.Message{Properties: &api.MessageProperties{
		Emotions: json.RawMessage(`"[{\"key\":\"like\",\"users\":[{\"mri\":\"8:orgid:ME\"}]}]"`)}}
	if !HasMyReaction(m2, "like", "8:orgid:ME") {
		t.Error("stringified emotions must parse")
	}
}

func TestSearchSnippet(t *testing.T) {
	m := msg("RichText/Html", "<p>Hello&nbsp;&amp;&nbsp;welcome &quot;friends&quot;</p>")
	got, err := SearchSnippet(m, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != `Hello & welcome "friends"` {
		t.Errorf("snippet = %q", got)
	}
	// Truncation.
	long := msg("RichText/Html", "<p>"+strings.Repeat("x", 80)+"</p>")
	s, _ := SearchSnippet(long, 48)
	if len(s) != 48 {
		t.Errorf("truncation: %d", len(s))
	}
	// No searchable text (VN) = refusal error.
	if _, err := SearchSnippet(vnMessage(), 0); err == nil ||
		!strings.Contains(err.Error(), "no searchable text") {
		t.Errorf("VN must refuse: %v", err)
	}
}

func TestPickTargetMessage(t *testing.T) {
	msgs := []*api.Message{
		{ID: "1", Type: "Message", Content: ""},
		msg2("2", "RichText/Html", "newest content"),
		{ID: "0", Type: "Message", Content: "older"},
	}
	if got := PickTargetMessage(msgs, ""); got == nil || got.ID != "2" {
		t.Errorf("default target = newest content-bearing row, got %#v", got)
	}
	if got := PickTargetMessage(msgs, "0"); got == nil || got.ID != "0" {
		t.Errorf("explicit id target, got %#v", got)
	}
	if PickTargetMessage(msgs, "missing") != nil {
		t.Error("unknown id = nil")
	}
}

func msg2(id, mt, content string) *api.Message {
	return &api.Message{ID: id, Type: "Message", Messagetype: mt, Content: content}
}

func TestFormatChatList(t *testing.T) {
	raw := json.RawMessage(`{"topic":"test group alpha","threadType":"space"}`)
	conv := &api.Conversation{
		ID:               "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2",
		Version:          1794297235154,
		ThreadProperties: raw,
		LastMessage: &api.Message{
			Imdisplayname:       "Test Person One",
			Content:             "<p>تم المعالجة</p>",
			Originalarrivaltime: "2026-11-10T07:52:21.6150000Z",
		},
	}
	sys := &api.Conversation{ID: "48:notifications"}
	rows := FormatChatList([]*api.Conversation{sys, conv})
	if len(rows) != 1 {
		t.Fatalf("48: system feeds hidden from the table (kept in --json): %d rows", len(rows))
	}
	r := rows[0]
	if r.Name != "test group alpha" {
		t.Errorf("group title rides threadProperties.topic: %q", r.Name)
	}
	if r.Type != "Channel" {
		t.Errorf("threadType=space maps to Channel: %q", r.Type)
	}
	if !strings.HasPrefix(r.Preview, "Test Person One: ") {
		t.Errorf("preview: %q", r.Preview)
	}
	if r.Time != "2026-11-10 07:52" {
		t.Errorf("UTC time: %q", r.Time)
	}
	if r.ID != conv.ID || r.ShortID == "" {
		t.Errorf("full id + assigned short id: %+v", r)
	}

	// 1:1 naming: "Chat with <last sender>".
	oneToOne := &api.Conversation{ID: "19:a_b@unq.gbl.spaces", LastMessage: &api.Message{
		Imdisplayname: "Jamie Three"}}
	rows2 := FormatChatList([]*api.Conversation{oneToOne})
	if rows2[0].Name != "Chat with Jamie Three" {
		t.Errorf("1:1 name: %q", rows2[0].Name)
	}
}

func TestParseRecordings(t *testing.T) {
	xmlContent := `<URIObject uri="https://ams/x" type="Video.1080p.MP4" url="https://ams/x">` +
		`<OriginalName v="Weekly sync 2026-11-09.mp4"/>` +
		`<Title>Weekly sync</Title>` +
		`<a href="https://contoso-my.sharepoint.com/:u:/g/personal/k/abc?e=share">Watch recording</a>` +
		`</URIObject>`
	msgs := []*api.Message{
		{Messagetype: "RichText/Media_CallRecording", Content: xmlContent,
			Originalarrivaltime: "2026-11-09T21:49:17.2000000Z"},
		// duplicate URL → deduped
		{Messagetype: "RichText/Media_CallRecording", Content: xmlContent},
		// unfinished recording (empty href) → skipped
		{Messagetype: "RichText/Media_CallRecording",
			Content: `<URIObject><a href="">x</a></URIObject>`},
		// non-sharepoint link → skipped
		{Messagetype: "RichText/Media_CallRecording",
			Content: `<URIObject><a href="https://ams/x">y</a></URIObject>`},
	}
	recs := ParseRecordings(msgs)
	if len(recs) != 1 {
		t.Fatalf("want 1 deduped recording, got %d", len(recs))
	}
	r := recs[0]
	if r.Name != "Weekly sync 2026-11-09.mp4" {
		t.Errorf("OriginalName preferred: %q", r.Name)
	}
	if r.Host != "contoso-my.sharepoint.com" {
		t.Errorf("host: %q", r.Host)
	}
	if r.Date != "2026-11-09 21:49" {
		t.Errorf("date: %q", r.Date)
	}
}

// Captioned attachments keep their routing FLAGS (media/file flags are
// derived independently of the text rendering — a captioned file row
// is routable in the watch stream).
func TestCaptionedAttachmentKeepsFlags(t *testing.T) {
	files := `[{"fileName":"data.zip","objectUrl":"https://x/obj","botFileProperties":{"url":"https://tempauth"}}]`
	captioned := &api.Message{
		Messagetype: "RichText/Html",
		ID:          "77",
		Content:     "<p>here is the export</p>",
		Properties:  &api.MessageProperties{Files: json.RawMessage(strconv.Quote(files))},
	}
	row := FormatMessage(captioned)
	if row == nil {
		t.Fatal("captioned file row dropped")
	}
	if !row.FlagsContains("file") {
		t.Errorf("captioned file row must carry the file flag: %v", row.Flags)
	}
	if row.Body != "here is the export" {
		t.Errorf("caption text: %q", row.Body)
	}
}

func (r *FormattedMessage) FlagsContains(f string) bool {
	for _, x := range r.Flags {
		if x == f {
			return true
		}
	}
	return false
}

// Voice-card classification reads the TOP-LEVEL contentType too (our
// own send-voice cards put it there, not inside content).
func TestVoiceCardTopLevelContentType(t *testing.T) {
	cards := `[{"cardClientId":"c1","contentType":"application/vnd.microsoft.card.audio","content":{"duration":"PT8S","media":[{"url":"https://eu-prod.asyncgw.teams.microsoft.com/v1/objects/O/views/audio"}]}}]`
	m := &api.Message{
		Messagetype: "RichText/Html", ID: "88",
		Properties: &api.MessageProperties{Cards: json.RawMessage(strconv.Quote(cards))},
	}
	media := ExtractMedia(m)
	if media == nil {
		t.Fatal("media missing")
	}
	if media.Kind != "voice note" {
		t.Errorf("top-level audio card must classify as voice note, got %q", media.Kind)
	}
}

// Rune truncation: Arabic previews/snippets must never emit invalid
// UTF-8 (byte slicing splits multi-byte characters).
func TestRuneTruncation(t *testing.T) {
	arabic := strings.Repeat("ت", 100)
	if got := truncateStr(arabic, 60); !utf8Valid(got) || runeCount(got) != 60 {
		t.Errorf("preview truncation broke UTF-8 or length: valid=%v runes=%d", utf8Valid(got), runeCount(got))
	}
	long := msg("RichText/Html", "<p>"+strings.Repeat("ت", 80)+"</p>")
	s, err := SearchSnippet(long, 48)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8Valid(s) || runeCount(s) != 48 {
		t.Errorf("snippet truncation broke UTF-8 or length: valid=%v runes=%d", utf8Valid(s), runeCount(s))
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

func runeCount(s string) int { return len([]rune(s)) }

// Numeric deletetime (live variant shape) must not break tombstone
// detection or parsing.
func TestTombstoneNumericDeletetime(t *testing.T) {
	tomb := &api.Message{Messagetype: "RichText/Html", ID: "99",
		Properties: &api.MessageProperties{Deletetime: json.RawMessage(`1794297000000`)}}
	if !IsTombstone(tomb) {
		t.Error("numeric deletetime is a tombstone too")
	}
	row := FormatMessage(tomb)
	if row == nil || !strings.Contains(row.Body, "[deleted — tombstone id 99]") {
		t.Fatalf("numeric-deletetime tombstone must surface: %#v", row)
	}
	// Explicit null deletetime is NOT a tombstone.
	notTomb := &api.Message{Messagetype: "RichText/Html", ID: "98",
		Properties: &api.MessageProperties{Deletetime: json.RawMessage(`null`)}}
	if IsTombstone(notTomb) {
		t.Error("null deletetime must not be a tombstone")
	}
}
