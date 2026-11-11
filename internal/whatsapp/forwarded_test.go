package whatsapp

import (
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestExtractForwardInfo: the protocol's own tri-state flag survives
// extraction verbatim — forwarded (true), original (false), and
// absent ContextInfo (nil, stored NULL, never guessed). The forwarded
// flag rides any concrete wrapper, so the walk covers the same type
// set as extractReplyInfo (proven need: an MP's voice note forwarded
// by a partner was indistinguishable from his own words, Nov 11 2026).
func TestExtractForwardInfo(t *testing.T) {
	t.Run("forwarded audio (voice note)", func(t *testing.T) {
		yes := true
		m := &waE2E.Message{
			AudioMessage: &waE2E.AudioMessage{
				ContextInfo: &waE2E.ContextInfo{IsForwarded: &yes},
			},
		}
		got := extractForwardInfo(m)
		if got == nil || !*got {
			t.Fatalf("want forwarded=true, got %v", got)
		}
	})
	t.Run("original extended text", func(t *testing.T) {
		no := false
		hello := "hello"
		m := &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        &hello,
				ContextInfo: &waE2E.ContextInfo{IsForwarded: &no},
			},
		}
		got := extractForwardInfo(m)
		if got == nil || *got {
			t.Fatalf("want forwarded=false, got %v", got)
		}
	})
	t.Run("no context info at all", func(t *testing.T) {
		bare := "bare"
		m := &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &bare},
		}
		if got := extractForwardInfo(m); got != nil {
			t.Fatalf("want nil for absent ContextInfo, got %v", *got)
		}
	})
	t.Run("nil message", func(t *testing.T) {
		if got := extractForwardInfo(nil); got != nil {
			t.Fatalf("want nil, got %v", *got)
		}
	})
	t.Run("forwarded image", func(t *testing.T) {
		yes := true
		m := &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{
				ContextInfo: &waE2E.ContextInfo{IsForwarded: &yes},
			},
		}
		got := extractForwardInfo(m)
		if got == nil || !*got {
			t.Fatalf("want forwarded=true, got %v", got)
		}
	})
}
