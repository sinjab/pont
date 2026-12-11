package whatsapp

import "testing"

// getChatName's last resort is the JID's user part. It was cut at the last
// "@" with no guard: a chat JID that carries no server made
// strings.LastIndex return -1 and the slice panic. Nothing here may ever
// panic on a malformed address — a chat row's label is cosmetics.
func TestGetChatNameNeverPanicsOnAJIDWithoutServer(t *testing.T) {
	c := newSessionClient(t)
	for _, tc := range []struct{ jid, want string }{
		{"12025550102", "12025550102"}, // no server at all: the whole string is the user part
		{"", ""},                       // empty address: empty label
		{"@", ""},                      // a server with no user
		{"12025550102@", "12025550102"},
		{"12025550102@s.whatsapp.net", "12025550102"}, // the well-formed case, as a control
	} {
		got := func() (name string) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("getChatName(%q) panicked: %v", tc.jid, r)
				}
			}()
			return c.getChatName(tc.jid, nil)
		}()
		if got != tc.want {
			t.Errorf("getChatName(%q) = %q, want %q", tc.jid, got, tc.want)
		}
	}
}
