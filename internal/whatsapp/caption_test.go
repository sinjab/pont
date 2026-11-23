package whatsapp

import (
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestExtractTextContentCaption covers the media-caption fallback:
// image/video/document messages with a caption extract the caption as
// their text content; without a caption they stay empty. Proven the
// hard way Nov 23 2026: an alssehafi client notes batch arrived as
// image+caption and the caption ingested as content='' — invisible to
// every read/search lane until the operator pasted it by hand.
func TestExtractTextContentCaption(t *testing.T) {
	img := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption: protoString("ملاحظات: حسابات الصحيفة في الأعلى"),
		},
	}
	if got := extractTextContent(img); got != "ملاحظات: حسابات الصحيفة في الأعلى" {
		t.Fatalf("image caption not extracted: %q", got)
	}

	vid := &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{
			Caption: protoString("شريط الأخبار — الاتجاه"),
		},
	}
	if got := extractTextContent(vid); got != "شريط الأخبار — الاتجاه" {
		t.Fatalf("video caption not extracted: %q", got)
	}

	doc := &waE2E.Message{
		DocumentMessage: &waE2E.DocumentMessage{
			Caption: protoString("تقرير الشهر"),
		},
	}
	if got := extractTextContent(doc); got != "تقرير الشهر" {
		t.Fatalf("document caption not extracted: %q", got)
	}

	bare := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{},
	}
	if got := extractTextContent(bare); got != "" {
		t.Fatalf("caption-less image must stay empty, got %q", got)
	}
}
