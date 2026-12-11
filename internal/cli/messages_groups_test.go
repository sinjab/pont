package cli

// `--no-groups` says one-to-one chats only. Through the real command path
// (messages --all --no-groups) it must return exactly the phone and LID
// threads — not the status thread, a broadcast list or a newsletter — and
// the help must say so in the same words.

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sinjab/pont/internal/store"
)

func TestMessagesAllNoGroupsIsDirectChatsOnly(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "store", "messages.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.CloseQuietly()

	for _, chat := range []string{
		allFixtureDirect1,              // phone thread
		allFixtureDirect2,              // LID thread
		allFixtureGroup1,               // group
		"status@broadcast",             // the account's own status thread
		"123456789@newsletter",         // newsletter / channel
		"120363000555000003@broadcast", // broadcast list
	} {
		if _, err := db.Messages.Exec(`INSERT INTO chats (jid, name) VALUES (?, ?)`, chat, "chat "+chat); err != nil {
			t.Fatalf("insert chat %s: %v", chat, err)
		}
		if _, err := db.Messages.Exec(
			`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?,?,?,?,?,0)`,
			"NG-"+chat, chat, allFixtureDirect1, "body "+chat, fxTime(t, "2026-10-05T10:01:00Z")); err != nil {
			t.Fatalf("insert message in %s: %v", chat, err)
		}
	}

	out, err := runMessagesCmd(t, dir, "messages", "--all", "--no-groups", "--format", "json")
	if err != nil {
		t.Fatalf("messages --all --no-groups: %v", err)
	}
	rows, err := unmarshalMessageRows(out)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := make([]string, 0, len(rows))
	for _, r := range rows {
		got = append(got, r["chat_jid"].(string))
	}
	slices.Sort(got)
	if want := []string{allFixtureDirect1, allFixtureDirect2}; !slices.Equal(got, want) {
		t.Fatalf("--no-groups chats = %v, want only the direct threads %v", got, want)
	}
}

// TestMessagesHelpStatesTheNoGroupsScope: the help says what --no-groups
// returns and what it leaves out, so "one-to-one" can never drift from the
// query again.
func TestMessagesHelpStatesTheNoGroupsScope(t *testing.T) {
	out, err := runMessagesCmd(t, t.TempDir(), "messages", "--help")
	if err != nil {
		t.Fatalf("messages --help: %v", err)
	}
	for _, want := range []string{"direct chats only", "@s.whatsapp.net", "@lid", "status@broadcast", "newsletter", "broadcast list"} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Errorf("messages --help does not say %q about --no-groups:\n%s", want, out)
		}
	}
}
