package cli

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestHumanFormatTruncatesByRunes: --format human truncation must
// never split a multi-byte rune. Red-first proven Nov 23 2026 (caption
// consult R1): byte slicing turned a 61-byte Arabic caption into
// invalid UTF-8 at the 47-byte cut.
func TestHumanFormatTruncatesByRunes(t *testing.T) {
	long := strings.Repeat("ملاحظات", 12) // 72 runes, 144 bytes
	got := formatValue(reflect.ValueOf(long), humanFormatterConfig)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated value is not valid UTF-8: %q", got)
	}
	if r := []rune(got); len(r) != 50 || !strings.HasSuffix(got, "...") {
		t.Fatalf("expected 50 runes ending '...', got %d runes: %q", len(r), got)
	}
}
