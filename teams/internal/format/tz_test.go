// tz_test.go — timezone-aware rendering laws.
//
// RED-FIRST: every consumer currently converts Dubai +4 by hand
// because chats/messages tables render UTC only. --tz converts the
// RENDER; the DEFAULT stays UTC byte-identical (law 5: the API's
// originalarrivaltime is UTC; --json keeps the raw field).
package format

import (
	"testing"
	"time"

	"github.com/sinjab/pont/teams/internal/api"
)

func dubai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Dubai")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	return loc
}

// Default (nil loc) rendering is pinned to FIXED expected strings per
// input class (review test-quality note: the old form compared
// FormatTimestampIn against FormatTimestamp — self-referential, it
// could never catch both drifting together).
func TestFormatTimestampInDefaultExactRenders(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"2026-11-10T07:53:53.9540000Z", "2026-11-10 07:53"},
		{"2026-11-10T11:53:53.9540000+04:00", "2026-11-10 07:53"}, // offset input resolves to its UTC instant
		{"", ""},
		{"garbage", "garbage"}, // verbatim fallback (shorter than 16 chars)
		{"2026-11-10T07:53:53.95", "2026-11-10T07:53"}, // unparseable-but-16-chars: first 16 verbatim
	}
	for _, tc := range cases {
		if got := FormatTimestampIn(tc.in, nil); got != tc.want {
			t.Errorf("FormatTimestampIn(%q, nil) = %q, want %q", tc.in, got, tc.want)
		}
		if got := FormatTimestampIn(tc.in, time.UTC); got != tc.want {
			t.Errorf("FormatTimestampIn(%q, UTC) = %q, want %q (explicit UTC = default)", tc.in, got, tc.want)
		}
	}
}

// A fixture UTC time renders converted for Asia/Dubai (+4, no DST).
func TestFormatTimestampInDubai(t *testing.T) {
	loc := dubai(t)
	if got := FormatTimestampIn("2026-11-10T07:53:53.9540000Z", loc); got != "2026-11-10 11:53" {
		t.Errorf("Dubai render = %q, want 2026-11-10 11:53", got)
	}
	// The offset-bearing input resolves to the SAME instant, then
	// renders in the zone (not verbatim).
	if got := FormatTimestampIn("2026-11-10T11:53:53.9540000+04:00", loc); got != "2026-11-10 11:53" {
		t.Errorf("offset input Dubai render = %q, want 2026-11-10 11:53", got)
	}
	// Day boundary crosses with the zone (23:30Z -> 03:30+1).
	if got := FormatTimestampIn("2026-11-10T23:30:00.0000000Z", loc); got != "2026-11-11 03:30" {
		t.Errorf("day-crossing Dubai render = %q, want 2026-11-11 03:30", got)
	}
	// Unparseable values keep the verbatim fallback (a zone cannot
	// convert what has no instant).
	if got := FormatTimestampIn("garbage", loc); got != "garbage" {
		t.Errorf("garbage fallback = %q", got)
	}
}

// The chats-table Time column converts; the default variant stays UTC.
func TestFormatChatListInTimeColumn(t *testing.T) {
	conv := &api.Conversation{
		ID: "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2",
		LastMessage: &api.Message{
			Imdisplayname:       "Test Person One",
			Content:             "<p>hi</p>",
			Originalarrivaltime: "2026-11-10T07:52:21.6150000Z",
		},
	}
	if got := FormatChatListIn([]*api.Conversation{conv}, dubai(t))[0].Time; got != "2026-11-10 11:52" {
		t.Errorf("chats Time in Dubai = %q, want 2026-11-10 11:52", got)
	}
	if got := FormatChatList([]*api.Conversation{conv})[0].Time; got != "2026-11-10 07:52" {
		t.Errorf("chats default Time = %q, want 2026-11-10 07:52 (UTC unchanged)", got)
	}
}

// The messages-table row Time converts; the default variant stays UTC.
func TestFormatMessageInTime(t *testing.T) {
	m := &api.Message{
		ID:                  "1",
		Type:                "Message",
		Messagetype:         "RichText/Html",
		Content:             "<p>hi</p>",
		Originalarrivaltime: "2026-11-10T07:52:21.6150000Z",
	}
	if got := FormatMessageIn(m, dubai(t)).Time; got != "2026-11-10 11:52" {
		t.Errorf("message Time in Dubai = %q, want 2026-11-10 11:52", got)
	}
	if got := FormatMessage(m).Time; got != "2026-11-10 07:52" {
		t.Errorf("message default Time = %q, want 2026-11-10 07:52 (UTC unchanged)", got)
	}
}
