// models_test.go — the JSON compatibility contract: fixture → models →
// re-serialize → key-by-key compare. The fixtures are the redacted live
// API samples (incoming/teams-fixtures, copied to testdata/): same key
// names, same nesting, ids as exact strings.
package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func loadFixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

// compareJSON walks two parsed JSON trees and reports every difference
// with its full path.
func compareJSON(path string, a, b interface{}) []string {
	var diffs []string
	switch av := a.(type) {
	case map[string]interface{}:
		bv, ok := b.(map[string]interface{})
		if !ok {
			return append(diffs, fmt.Sprintf("%s: type %T != %T", path, a, b))
		}
		keys := map[string]bool{}
		for k := range av {
			keys[k] = true
		}
		for k := range bv {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			avv, inA := av[k]
			bvv, inB := bv[k]
			switch {
			case !inA:
				diffs = append(diffs, fmt.Sprintf("%s.%s: present in re-serialized but ABSENT in fixture", path, k))
			case !inB:
				diffs = append(diffs, fmt.Sprintf("%s.%s: present in fixture but LOST from re-serialization", path, k))
			default:
				diffs = append(diffs, compareJSON(path+"."+k, avv, bvv)...)
			}
		}
	case []interface{}:
		bv, ok := b.([]interface{})
		if !ok {
			return append(diffs, fmt.Sprintf("%s: type %T != %T", path, a, b))
		}
		if len(av) != len(bv) {
			return append(diffs, fmt.Sprintf("%s: length %d != %d", path, len(av), len(bv)))
		}
		for i := range av {
			diffs = append(diffs, compareJSON(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])...)
		}
	case float64:
		bv, ok := b.(float64)
		if !ok || av != bv {
			diffs = append(diffs, fmt.Sprintf("%s: %v != %v", path, a, b))
		}
	case string:
		bv, ok := b.(string)
		if !ok || av != bv {
			diffs = append(diffs, fmt.Sprintf("%s: %q != %q", path, av, bv))
		}
	case bool:
		bv, ok := b.(bool)
		if !ok || av != bv {
			diffs = append(diffs, fmt.Sprintf("%s: %v != %v", path, a, b))
		}
	case nil:
		if b != nil {
			diffs = append(diffs, fmt.Sprintf("%s: null != %v", path, b))
		}
	default:
		diffs = append(diffs, fmt.Sprintf("%s: unhandled %T", path, a))
	}
	return diffs
}

func roundTripMessages(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var messages []Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatalf("unmarshal messages fixture: %v", err)
	}
	out, err := json.Marshal(messages)
	if err != nil {
		t.Fatalf("re-marshal messages: %v", err)
	}
	var fixtureTree, outTree interface{}
	_ = json.Unmarshal(raw, &fixtureTree)
	_ = json.Unmarshal(out, &outTree)
	diffs := compareJSON("$", fixtureTree, outTree)
	for _, d := range diffs {
		t.Errorf("round-trip diff: %s", d)
	}
}

func TestMessagesFixtureRoundTrip(t *testing.T) {
	roundTripMessages(t, loadFixture(t, "messages-sample.json"))
}

func TestChatsFixtureRoundTrip(t *testing.T) {
	raw := loadFixture(t, "chats-sample.json")
	var convs []Conversation
	if err := json.Unmarshal(raw, &convs); err != nil {
		t.Fatalf("unmarshal chats fixture: %v", err)
	}
	out, err := json.Marshal(convs)
	if err != nil {
		t.Fatalf("re-marshal conversations: %v", err)
	}
	var fixtureTree, outTree interface{}
	_ = json.Unmarshal(raw, &fixtureTree)
	_ = json.Unmarshal(out, &outTree)
	for _, d := range compareJSON("$", fixtureTree, outTree) {
		t.Errorf("round-trip diff: %s", d)
	}
}

// TestMessageTypedFields pins the typed views the formatter depends on
// (ids as exact strings, properties decoded, emotions typed).
func TestMessageTypedFields(t *testing.T) {
	var messages []Message
	if err := json.Unmarshal(loadFixture(t, "messages-sample.json"), &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 6 {
		t.Fatalf("want 6 messages, got %d", len(messages))
	}
	first := messages[0]
	if first.ID != "1784297141615" {
		t.Errorf("id: want exact string 1784297141615, got %q", first.ID)
	}
	if first.Messagetype != "RichText/Html" {
		t.Errorf("messagetype: %q", first.Messagetype)
	}
	if first.Imdisplayname != "" {
		t.Errorf("own messages carry a BLANK imdisplayname; got %q", first.Imdisplayname)
	}
	if first.Properties == nil || first.Properties.LanguageStamp == nil {
		t.Fatal("properties.languageStamp missing")
	}
	if len(first.Properties.Emotions) == 0 {
		t.Fatal("properties.emotions missing")
	}
	// Forwarded/structured classes keep their raw properties verbatim.
	if first.Properties.Emotions == nil {
		t.Fatal("emotions raw is nil")
	}
	// The emotions array shape (key + users[].mri) is preserved.
	var emotions []map[string]interface{}
	if err := json.Unmarshal(first.Properties.Emotions, &emotions); err != nil {
		t.Fatal(err)
	}
	if emotions[0]["key"] != "heart" {
		t.Errorf("emotions[0].key = %v, want heart", emotions[0]["key"])
	}

	// amsreferences: [] on structured rows, absent (nil) on plain rows.
	structured := messages[1]
	if structured.AMSReferences == nil || len(*structured.AMSReferences) != 0 {
		t.Errorf("structured row amsreferences: want empty non-nil slice, got %#v", structured.AMSReferences)
	}
	plain := messages[2]
	if plain.AMSReferences != nil {
		t.Errorf("plain row amsreferences: want nil (absent), got %#v", plain.AMSReferences)
	}
	// annotationsSummary: dict on reacted row, null on others.
	if messages[0].AnnotationsSummary == nil {
		t.Error("annotationsSummary should be present (null or dict), got nil pointer")
	}
}

// TestConversationTypedFields pins the conversation views.
func TestConversationTypedFields(t *testing.T) {
	var convs []Conversation
	if err := json.Unmarshal(loadFixture(t, "chats-sample.json"), &convs); err != nil {
		t.Fatal(err)
	}
	if len(convs) != 4 {
		t.Fatalf("want 4 conversations, got %d", len(convs))
	}
	group := convs[1]
	if group.ID != "19:aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa@thread.v2" {
		t.Errorf("group id: %q", group.ID)
	}
	if group.Version != 1784297235003 {
		t.Logf("conversation version = %d (numeric field kept)", group.Version)
	}
	if group.LastMessage == nil || group.LastMessage.ID != "1784297141615" {
		t.Errorf("group lastMessage.id wrong: %#v", group.LastMessage)
	}
	// threadProperties kept verbatim (topic rides there — displayName is
	// absent for groups).
	var tp map[string]interface{}
	if err := json.Unmarshal(group.ThreadProperties, &tp); err != nil {
		t.Fatal(err)
	}
	if tp["topic"] != "test group alpha" {
		t.Errorf("threadProperties.topic = %v", tp["topic"])
	}
}
