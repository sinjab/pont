package whatsapp

import (
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestWrappedMessagesExtract covers WhatsApp's envelope wrappers —
// document-with-caption, ephemeral (disappearing), view-once v1/v2 —
// which history sync delivers STILL WRAPPED (live events arrive
// already unwrapped by whatsmeow). Red-first proven Nov 23 2026
// (caption consult R1, 3/3 lanes): the extractors only inspected
// top-level wrappers, so a wrapped captioned document produced empty
// text AND empty media type and the history-ingest skip condition
// dropped the row entirely.
func TestWrappedMessagesExtract(t *testing.T) {
	t.Parallel()

	inner := &waE2E.Message{
		DocumentMessage: &waE2E.DocumentMessage{
			Caption: protoString("تقرير الشهر الماضي"),
			FileName: protoString("report.pdf"),
		},
	}
	wrappedDoc := &waE2E.Message{
		DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: inner},
	}
	if got := extractTextContent(wrappedDoc); got != "تقرير الشهر الماضي" {
		t.Errorf("document-with-caption wrapper: text = %q, want caption", got)
	}
	if mt, _, _, _, _, _, _, _, _ := extractMediaInfo(wrappedDoc); mt != "document" {
		t.Errorf("document-with-caption wrapper: media type = %q, want document", mt)
	}

	img := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: protoString("ملاحظات التصميم")},
	}
	ephemeral := &waE2E.Message{
		EphemeralMessage: &waE2E.FutureProofMessage{Message: img},
	}
	if got := extractTextContent(ephemeral); got != "ملاحظات التصميم" {
		t.Errorf("ephemeral wrapper: text = %q, want caption", got)
	}
	if mt, _, _, _, _, _, _, _, _ := extractMediaInfo(ephemeral); mt != "image" {
		t.Errorf("ephemeral wrapper: media type = %q, want image", mt)
	}

	vid := &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: protoString("شرح الشريط")},
	}
	viewOnce := &waE2E.Message{
		ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: vid},
	}
	if got := extractTextContent(viewOnce); got != "شرح الشريط" {
		t.Errorf("view-once v2 wrapper: text = %q, want caption", got)
	}

	// Nested wrappers (ephemeral around view-once around an image).
	nested := &waE2E.Message{
		EphemeralMessage: &waE2E.FutureProofMessage{Message: viewOnce},
	}
	if got := extractTextContent(nested); got != "شرح الشريط" {
		t.Errorf("nested wrappers: text = %q, want caption", got)
	}

	// Unwrapped messages pass through unchanged.
	if got := extractTextContent(img); got != "ملاحظات التصميم" {
		t.Errorf("plain image: text = %q, want caption", got)
	}
}
