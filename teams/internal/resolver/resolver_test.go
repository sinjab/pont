// resolver_test.go — the chat-id resolution laws (ported edge cases
// from the fork's resolve-conversation-id tests + the churn law).
package resolver

import (
	"strings"
	"testing"

	"github.com/sinjab/pont/teams/internal/api"
	"github.com/sinjab/pont/teams/internal/format"
)

func chat(id, shortID string) *format.FormattedChat {
	return &format.FormattedChat{ShortID: shortID, Name: "Chat " + shortID, Type: "Chat", ID: id}
}

const (
	// Synthetic org/thread ids (shape-true, value-fake — no real tenant
	// ids in this repo).
	osamaID = "19:aaaaaaaa-1111-2222-3333-444444444444_bbbbbbbb-5555-6666-7777-888888888888@unq.gbl.spaces"
	otherID = "19:cccccccc-9999-0000-1111-222222222222_11111111-2222-3333-4444-555555555555@unq.gbl.spaces"
)

// LAW 1: full ids pass through untouched — even against an EMPTY index
// (a recorded full id can never churn or miss).
func TestFullIDPassesThrough(t *testing.T) {
	got, err := Resolve(osamaID, nil)
	if err != nil || got != osamaID {
		t.Fatalf("full id must pass through untouched: %q, %v", got, err)
	}
	// Any ":"-bearing id (thread.v2, unq.gbl.spaces, 48: feeds).
	if got, _ := Resolve("19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2", nil); got != "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2" {
		t.Errorf("thread.v2 id must pass through: %q", got)
	}
}

// LAW 2: exact short-id hit.
func TestExactShortID(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "ab12"), chat(otherID, "cd34")}
	if got, err := Resolve("ab12", idx); err != nil || got != osamaID {
		t.Errorf("exact short id: %q, %v", got, err)
	}
}

// LAW 2 dedupe: duplicate index rows for the SAME thread still resolve.
func TestExactShortIDDuplicateRows(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "ab12"), chat(osamaID, "zz99"), chat(otherID, "cd34")}
	if got, err := Resolve("ab12", idx); err != nil || got != osamaID {
		t.Errorf("duplicate-row exact hit: %q, %v", got, err)
	}
}

// LAW 3: stale short id resolves via the unique-suffix fallback (the
// churn case: `chats` re-assigned the short id since it was captured).
func TestStaleShortIDSuffixFallback(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "01ab12"), chat(otherID, "cd34")}
	if got, err := Resolve("ab12", idx); err != nil || got != osamaID {
		t.Errorf("stale suffix: %q, %v", got, err)
	}
}

// LAW 3 dupes: rows of one thread with different prefixes share a tail
// — the shared tail still resolves (all dedupe to the same full id).
func TestSharedTailDuplicateRows(t *testing.T) {
	idx := []*format.FormattedChat{
		chat(osamaID, "c3ea6f"), chat(osamaID, "d7ea6f"), chat(otherID, "cd34"),
	}
	if got, err := Resolve("ea6f", idx); err != nil || got != osamaID {
		t.Errorf("shared tail: %q, %v", got, err)
	}
}

// LAW 3 id-body suffix: a unique tail of the full id BODY resolves via
// the display id column.
func TestConversationBodySuffix(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "ab12"), chat(otherID, "cd34")}
	// "88888888" is a tail of osamaID's body (…-888888888888) and of
	// no other row.
	if got, err := Resolve("88888888", idx); err != nil || got != osamaID {
		t.Errorf("body suffix: %q, %v", got, err)
	}
}

// LAW 4: a suffix matching DIFFERENT threads lists candidates and
// fails — never guesses (wrong-thread sends are a proven incident).
func TestAmbiguousSuffixListsCandidates(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "c3ea6f"), chat(otherID, "d7ea6f")}
	_, err := Resolve("ea6f", idx)
	if err == nil {
		t.Fatal("ambiguous suffix must fail")
	}
	amb, ok := err.(*ErrAmbiguous)
	if !ok {
		t.Fatalf("error type %T, want *ErrAmbiguous", err)
	}
	if len(amb.Candidates) != 2 {
		t.Errorf("candidates: %v", amb.Candidates)
	}
	if !strings.Contains(err.Error(), "matches multiple conversations") {
		t.Errorf("error must say matches multiple: %v", err)
	}
	for _, c := range amb.Candidates {
		if !strings.Contains(err.Error(), c) {
			t.Errorf("error must list candidate %s", c)
		}
	}
}

func TestNotFound(t *testing.T) {
	_, err := Resolve("ffff", []*format.FormattedChat{chat(osamaID, "ab12")})
	if err == nil {
		t.Fatal("no match must fail")
	}
	if _, ok := err.(*ErrNotFound); !ok {
		t.Fatalf("error type %T, want *ErrNotFound", err)
	}
	if !strings.Contains(err.Error(), "Run `chats` first") {
		t.Errorf("error must point at the chats run: %v", err)
	}
}

// Inputs shorter than 4 chars never suffix-match.
func TestNoSuffixMatchUnder4Chars(t *testing.T) {
	_, err := Resolve("f6f", []*format.FormattedChat{chat(osamaID, "c3f6f")})
	if err == nil {
		t.Fatal("3-char input must not suffix-match")
	}
}

// CHURN LAW: display-id prefixes churn between chats runs — a short id
// captured in run N (prefix c3) must still resolve in run N+1 (prefix
// d7) because suffix matching rides the id BODY tail, not the prefix.
func TestChurnProofAcrossRuns(t *testing.T) {
	run1 := []*format.FormattedChat{chat(osamaID, "c3ea6f"), chat(otherID, "c3cd34")}
	got1, err := Resolve("ea6f", run1)
	if err != nil || got1 != osamaID {
		t.Fatalf("run1: %q, %v", got1, err)
	}
	// Next run re-picks prefixes AND suffix lengths.
	run2 := []*format.FormattedChat{chat(osamaID, "d7ea6f"), chat(otherID, "d7cd34")}
	got2, err := Resolve("ea6f", run2)
	if err != nil || got2 != osamaID {
		t.Fatalf("run2 (churned prefixes): %q, %v", got2, err)
	}
	// A long stable tail survives even total re-assignment.
	run3 := []*format.FormattedChat{chat(osamaID, "888888888888"), chat(otherID, "555555555555")}
	got3, err := Resolve("888888888888", run3)
	if err != nil || got3 != osamaID {
		t.Fatalf("run3 (re-assigned length): %q, %v", got3, err)
	}
}

// The index save/load round-trip keeps the mirror shape (last_chats.json
// key names are the shadow-phase contract).
func TestIndexRoundTripShape(t *testing.T) {
	dir := t.TempDir()
	in := []*format.FormattedChat{
		{ShortID: "ea6f", Name: "Chat with Jamie Three", Type: "Chat",
			Preview: "Kinda: تم", Time: "2026-11-10 07:52", ID: osamaID},
	}
	if err := SaveIndex(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ShortID != "ea6f" || got[0].ID != osamaID {
		t.Fatalf("round-trip: %#v", got)
	}
	if FindByID(got, osamaID) == nil || FindByID(got, "nope") != nil {
		t.Error("FindByID")
	}
	empty, err := LoadIndex(t.TempDir())
	if err != nil || empty != nil {
		t.Errorf("missing index loads as nil: %v, %v", empty, err)
	}
}

// claude P3: an EXACT short-id hit that collides across DISTINCT
// threads (input < 4 chars) must be ErrAmbiguous, not ErrNotFound —
// same refusal class as the suffix ambiguity.
func TestExactShortIDCollisionIsAmbiguous(t *testing.T) {
	idx := []*format.FormattedChat{chat(osamaID, "abc"), chat(otherID, "abc")}
	_, err := Resolve("abc", idx)
	if err == nil {
		t.Fatal("colliding exact short id must fail")
	}
	if _, ok := err.(*ErrAmbiguous); !ok {
		t.Fatalf("error type %T, want *ErrAmbiguous", err)
	}
}

// Full pipeline: FormatChatList assigns the short ids, SaveIndex
// persists them, Resolve consumes them — the same path the CLI runs
// (hand-made short ids in the other tests model the fork's behavior;
// this one exercises ours end to end).
func TestResolveFullPipeline(t *testing.T) {
	dir := t.TempDir()
	convA := &api.Conversation{ID: "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@unq.gbl.spaces",
		LastMessage: &api.Message{Imdisplayname: "Person A"}}
	convB := &api.Conversation{ID: "19:bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb@unq.gbl.spaces",
		LastMessage: &api.Message{Imdisplayname: "Person B"}}
	formatted := format.FormatChatList([]*api.Conversation{convA, convB})
	if err := SaveIndex(dir, formatted); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The ASSIGNED short id resolves through the real pipeline.
	shortA := formatted[0].ShortID
	if shortA == formatted[1].ShortID {
		t.Fatalf("assigned short ids must be unique: %q", shortA)
	}
	got, err := Resolve(shortA, loaded)
	if err != nil || got != convA.ID {
		t.Errorf("pipeline resolve(%q) = %q, %v", shortA, got, err)
	}
	// A longer unique TAIL of the id body also resolves (churn
	// resilience) — the tail is a suffix, not a prefix.
	body := format.MakeShortId(convA.ID)
	tail := body[len(body)-12:]
	got2, err2 := Resolve(tail, loaded)
	if err2 != nil || got2 != convA.ID {
		t.Errorf("pipeline tail resolve(%q) = %q, %v", tail, got2, err2)
	}
}
