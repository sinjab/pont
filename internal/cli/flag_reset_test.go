package cli

// In-process Cobra tests share one process, and cobra binds every flag to
// a package-level variable once at init — a flag set by one invocation
// outlives it. resetFlagGlobals (contract_test.go) restores
// process-per-command semantics, and it can only do that for the variables
// it names: whois*, contacts* and aliasRemove were bound after it was
// written, so `whois --online` leaked into the next whois, `contacts
// --sync` into the next contacts and `alias --remove` into the next alias.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestResetFlagGlobalsCoversWhoisContactsAndAlias(t *testing.T) {
	whoisOnline, whoisSaveAvatar = true, "/tmp/leaked-avatar"
	contactsQuery, contactsSync = "leaked-query", true
	aliasRemove = true

	resetFlagGlobals()

	if whoisOnline || whoisSaveAvatar != "" {
		t.Errorf("whois flags survived resetFlagGlobals: online=%v save-avatar=%q", whoisOnline, whoisSaveAvatar)
	}
	if contactsQuery != "" || contactsSync {
		t.Errorf("contacts flags survived resetFlagGlobals: query=%q sync=%v", contactsQuery, contactsSync)
	}
	if aliasRemove {
		t.Errorf("alias --remove survived resetFlagGlobals")
	}
}

// TestWhoisOnlineFlagDoesNotLeakIntoTheNextOfflineWhois is the failure the
// reset exists for, through the real command path: after an online whois,
// the next whois is offline again. The directory is never paired, so the
// connected lane stops at the auth check — no socket is ever opened.
func TestWhoisOnlineFlagDoesNotLeakIntoTheNextOfflineWhois(t *testing.T) {
	dir := t.TempDir()

	_, err := runMessagesCmd(t, dir, "whois", "12025550199", "--online")
	if ExitCode(err) != 1 || !strings.Contains(fmt.Sprint(err), "not authenticated") {
		t.Fatalf("--online on an unpaired store: exit=%d err=%v, want the auth-check exit 1", ExitCode(err), err)
	}

	out, err := runMessagesCmd(t, dir, "whois", "12025550199")
	if err != nil {
		t.Fatalf("the offline whois after an online one failed — --online leaked into it: %v", err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("offline whois did not print one JSON object: %q (%v)", out, err)
	}
	if report["jid"] != "12025550199@s.whatsapp.net" || report["message_count"] != float64(0) {
		t.Fatalf("offline report = %s", out)
	}
	if _, ok := report["on_whatsapp"]; ok {
		t.Fatalf("an offline report carried the --online field on_whatsapp: %s", out)
	}
}
