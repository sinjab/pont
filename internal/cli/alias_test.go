package cli

import (
	"strings"
	"testing"
)

// TestAliasIsMarkedDeprecated: `pont alias` is kept for compatibility and
// says so — labels belong in the user's own contact store; `whois` is the
// read-side tool. Its storage is unchanged.
func TestAliasIsMarkedDeprecated(t *testing.T) {
	out, err := runAtDir(t, t.TempDir(), "alias", "--help")
	if err != nil {
		t.Fatalf("alias --help: %v", err)
	}
	for _, want := range []string{"Deprecated", "contact", "whois"} {
		if !strings.Contains(out, want) {
			t.Errorf("alias --help does not mention %q:\n%s", want, out)
		}
	}
}
