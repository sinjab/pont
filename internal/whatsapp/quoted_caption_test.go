package whatsapp

import (
	"strings"
	"testing"
)

// TestQuotedPreviewText: captioned media keeps its caption in the
// outgoing reply preview (emoji + caption), caption-less media keeps
// the emoji placeholder, plain text passes through. Pins the caption
// consult R1 (codex) fix — previews used to discard captions entirely.
func TestQuotedPreviewText(t *testing.T) {
	t.Parallel()

	if got := quotedPreviewText("image", "ملاحظات التصميم"); got != getMediaEmoji("image")+" ملاحظات التصميم" {
		t.Errorf("captioned image: got %q", got)
	}
	if got := quotedPreviewText("video", ""); got != getMediaEmoji("video") {
		t.Errorf("caption-less video: got %q", got)
	}
	if got := quotedPreviewText("", "نص عادي"); got != "نص عادي" {
		t.Errorf("plain text: got %q", got)
	}
	if got := quotedPreviewText("document", strings.Repeat("ت", 600)); len([]rune(got)) < 500 {
		t.Errorf("long caption unexpectedly shortened: %d runes", len([]rune(got)))
	}
}
