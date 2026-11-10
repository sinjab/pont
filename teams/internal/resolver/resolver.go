// Package resolver implements the chat-id resolution laws and the
// last_chats.json index cache.
//
// LAWS (trap catalog — encode, don't rediscover):
//  1. Full ids (anything bearing ":") pass through UNTOUCHED — a
//     recorded full id can never churn or miss.
//  2. Exact short-id hit, deduped by full id (the API returns duplicate
//     rows for the same thread).
//  3. Suffix fallback (≥4 chars) matches against the DISPLAY id column
//     only (the index's short_id or the id body after prefix/@ strip).
//     Display-id prefixes CHURN between chats runs — the fallback keeps
//     a stale short id resolving when its tail stays unique.
//  4. A suffix matching several DISTINCT threads lists candidates and
//     fails; it never guesses (wrong-thread sends are a proven incident
//     class).
package resolver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sinjab/pont/teams/internal/format"
)

// ErrNotFound is returned when no index row matches.
type ErrNotFound struct{ Query string }

func (e *ErrNotFound) Error() string {
	return fmt.Sprintf("Short ID '%s' not found. Run `chats` first.", e.Query)
}

// ErrAmbiguous lists the candidate full ids.
type ErrAmbiguous struct {
	Query      string
	Candidates []string
}

func (e *ErrAmbiguous) Error() string {
	lines := []string{fmt.Sprintf("ID '%s' matches multiple conversations:", e.Query)}
	for _, id := range e.Candidates {
		lines = append(lines, "  "+id)
	}
	return strings.Join(lines, "\n")
}

// Resolve applies the resolution laws against a chat index.
func Resolve(idOrShort string, chats []*format.FormattedChat) (string, error) {
	// LAW 1: full conversation ids pass through untouched.
	if strings.Contains(idOrShort, ":") {
		return idOrShort, nil
	}

	// LAW 2: exact short-id hit, deduped by full id (duplicate rows).
	// An exact hit colliding across DISTINCT threads is ambiguous —
	// same refusal class as the suffix ambiguity (never guess).
	exact := map[string]bool{}
	for _, c := range chats {
		if c.ShortID == idOrShort {
			exact[c.ID] = true
		}
	}
	if len(exact) == 1 {
		for id := range exact {
			return id, nil
		}
	}
	if len(exact) > 1 {
		candidates := make([]string, 0, len(exact))
		for id := range exact {
			candidates = append(candidates, id)
		}
		sort.Strings(candidates)
		return "", &ErrAmbiguous{Query: idOrShort, Candidates: candidates}
	}

	// LAW 3: unique-suffix fallback against the display id column only.
	if len(idOrShort) >= 4 {
		suffix := map[string]bool{}
		for _, c := range chats {
			if strings.HasSuffix(c.ShortID, idOrShort) ||
				strings.HasSuffix(format.MakeShortId(c.ID), idOrShort) {
				suffix[c.ID] = true
			}
		}
		if len(suffix) == 1 {
			for id := range suffix {
				return id, nil
			}
		}
		// LAW 4: ambiguity across distinct threads = hard stop, listing
		// the candidates (sorted for stable output).
		if len(suffix) > 1 {
			candidates := make([]string, 0, len(suffix))
			for id := range suffix {
				candidates = append(candidates, id)
			}
			sort.Strings(candidates)
			return "", &ErrAmbiguous{Query: idOrShort, Candidates: candidates}
		}
	}

	return "", &ErrNotFound{Query: idOrShort}
}

// SaveIndex persists the chat index (last_chats.json mirror shape).
func SaveIndex(stateDir string, chats []*format.FormattedChat) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(chats, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stateDir, "last_chats.json"), raw, 0o600)
}

// LoadIndex reads the chat index (empty when absent).
func LoadIndex(stateDir string) ([]*format.FormattedChat, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, "last_chats.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var chats []*format.FormattedChat
	if err := json.Unmarshal(raw, &chats); err != nil {
		return nil, fmt.Errorf("last_chats.json: %w", err)
	}
	return chats, nil
}

// FindByID returns the index row for a full id.
func FindByID(chats []*format.FormattedChat, id string) *format.FormattedChat {
	for _, c := range chats {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// ErrEmptyIndex: resolution needs the chat index populated first.
var ErrEmptyIndex = errors.New("chat index is empty — run `chats` first to populate it")
