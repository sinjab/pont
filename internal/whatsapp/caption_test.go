package whatsapp

import (
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestExtractTextContentCaption covers the media-caption fallback
// (table-driven; consult R1 upgrade): image/video/document messages
// with a caption extract the caption as their text content; without a
// caption they stay empty; text forms always win over captions.
// Proven the hard way Nov 23 2026: a newsletter's client notes batch
// arrived as image+caption and the caption ingested as content='' —
// invisible to every read/search lane until the operator pasted it
// by hand.
func TestExtractTextContentCaption(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{"image caption", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: protoString("ملاحظات: حسابات الصحيفة في الأعلى")}}, "ملاحظات: حسابات الصحيفة في الأعلى"},
		{"video caption", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: protoString("شريط الأخبار — الاتجاه")}}, "شريط الأخبار — الاتجاه"},
		{"document caption", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: protoString("تقرير الشهر")}}, "تقرير الشهر"},
		{"caption-less image", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, ""},
		{"caption-less video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}, ""},
		{"caption-less document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, ""},
		{"explicit empty caption", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: protoString("")}}, ""},
		{"nil message", nil, ""},
		{"conversation wins over caption", &waE2E.Message{
			Conversation:  protoString("النص الأساسي"),
			ImageMessage:  &waE2E.ImageMessage{Caption: protoString("كابشن")},
		}, "النص الأساسي"},
		{"extended text wins over caption", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: protoString("نص موسع")},
			ImageMessage:        &waE2E.ImageMessage{Caption: protoString("كابشن")},
		}, "نص موسع"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := extractTextContent(tc.msg); got != tc.want {
				t.Errorf("extractTextContent(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}

	// Long caption survives unclipped at the extractor level.
	long := strings.Repeat("ت", 600)
	if got := extractTextContent(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: protoString(long)}}); got != long {
		t.Errorf("long caption mutated at extractor level")
	}
}
