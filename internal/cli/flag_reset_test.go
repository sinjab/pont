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
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestResetAllCommandFlagsDoesNotCorruptSliceFlags(t *testing.T) {
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})
	watchJIDs = []string{"120363000000000001@g.us"}
	resetAllCommandFlags()
	resetAllCommandFlags()
	if len(watchJIDs) != 0 {
		t.Fatalf("resetAllCommandFlags corrupted watch --jid slice flag: got %q, want empty", watchJIDs)
	}
	if err := watchCmd.Flags().Set("jid", "120363000000000002@g.us"); err != nil {
		t.Fatalf("set --jid after reset: %v", err)
	}
	if len(watchJIDs) != 1 || watchJIDs[0] != "120363000000000002@g.us" {
		t.Fatalf("watchJIDs after setting --jid post-reset = %q, want [120363000000000002@g.us]", watchJIDs)
	}
}

func TestResetFlagGlobalsCoversAllCommandFlagGlobals(t *testing.T) {
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})
	statusFile, statusCaption, statusBackground = "/tmp/leaked.jpg", "leaked", "#000000"
	authLoginPhone = "12025550101"
	backfillCount, backfillPages, backfillWait = 99, 9, time.Second
	contextChats, contextMessages = 99, 99
	deleteChat, doctorConnect, downloadChat = "leaked@g.us", true, "leaked@g.us"
	exportOutput, forwardFrom = "/tmp/leaked.json", "leaked@g.us"
	pinChat, pinRemove = "leaked@g.us", true
	reactChat, reactRemove = "leaked@g.us", true
	sendFile, sendCaption, sendReplyTo = "/tmp/leaked", "leaked", "MSG1"
	syncFollow, syncDownloadMedia = true, true

	resetFlagGlobals()

	if statusFile != "" || statusCaption != "" || statusBackground != "" {
		t.Errorf("status flags survived resetFlagGlobals: file=%q caption=%q bg=%q", statusFile, statusCaption, statusBackground)
	}
	if authLoginPhone != "" {
		t.Errorf("authLoginPhone survived: %q", authLoginPhone)
	}
	if backfillCount != 50 || backfillPages != 1 || backfillWait != 30*time.Second {
		t.Errorf("backfill flags survived: count=%d pages=%d wait=%v", backfillCount, backfillPages, backfillWait)
	}
	if contextChats != 5 || contextMessages != 10 {
		t.Errorf("context flags survived: chats=%d messages=%d", contextChats, contextMessages)
	}
	if deleteChat != "" || doctorConnect || downloadChat != "" {
		t.Errorf("delete/doctor/download flags survived: delete=%q doctor=%v download=%q", deleteChat, doctorConnect, downloadChat)
	}
	if exportOutput != "" || forwardFrom != "" {
		t.Errorf("export/forward flags survived: export=%q forward=%q", exportOutput, forwardFrom)
	}
	if pinChat != "" || pinRemove || reactChat != "" || reactRemove {
		t.Errorf("pin/react flags survived: pin=(%q,%v) react=(%q,%v)", pinChat, pinRemove, reactChat, reactRemove)
	}
	if sendFile != "" || sendCaption != "" || sendReplyTo != "" {
		t.Errorf("send flags survived: file=%q caption=%q replyTo=%q", sendFile, sendCaption, sendReplyTo)
	}
	if syncFollow || syncDownloadMedia {
		t.Errorf("sync flags survived: follow=%v downloadMedia=%v", syncFollow, syncDownloadMedia)
	}
}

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
// the next whois is offline again. It deliberately calls ONLY
// resetFlagGlobals() (not resetAllCommandFlags()) between invocations so
// removing whoisOnline from resetFlagGlobals() causes this test to fail.
func TestWhoisOnlineFlagDoesNotLeakIntoTheNextOfflineWhois(t *testing.T) {
	t.Cleanup(func() {
		resetFlagGlobals()
		resetAllCommandFlags()
	})
	dir := t.TempDir()
	execOnlyGlobalsReset := func(args ...string) (string, error) {
		resetFlagGlobals()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe: %v", err)
		}
		oldOut := os.Stdout
		os.Stdout = w
		SetStoreDir(dir)
		rootCmd.SetArgs(args)
		cmdErr := Execute()
		_ = w.Close()
		os.Stdout = oldOut
		out, readErr := io.ReadAll(r)
		if readErr != nil {
			t.Fatalf("read stdout: %v", readErr)
		}
		return string(out), cmdErr
	}

	_, err := execOnlyGlobalsReset("whois", "12025550199", "--online")
	if ExitCode(err) != 1 || !strings.Contains(fmt.Sprint(err), "not authenticated") {
		t.Fatalf("--online on an unpaired store: exit=%d err=%v, want the auth-check exit 1", ExitCode(err), err)
	}

	out, err := execOnlyGlobalsReset("whois", "12025550199")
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
