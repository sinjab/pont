// recover_test.go — stale page-less port-holder recovery.
//
// RED-FIRST receipt (live, Nov 12 2026 16:33 GST): the previous day's
// refresh Chrome (launched Nov 11 16:32, --remote-debugging-port=9341
// --user-data-dir=<profile> --headless=new about:blank) sat 24h with
// NO page target while still holding port 9341. Every teamsctl call
// then failed "cdp attach: no page target on port 9341" — the
// refresher neither attached (no target) nor relaunched (port held),
// and recovery meant killing the PID by hand. These tests pin the
// replacement laws: our own stale instance is terminated and replaced;
// a foreign process is NEVER killed — the error names its PID and
// cmdline; no holder means a plain relaunch.
package cdp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testProfile = "/Users/op/.config/teamsctl/browser-profile"

// chromeCmdline rebuilds the exact LaunchChrome shape for the port and
// profile (headed and headless variants both occur in the wild).
func chromeCmdline(port int, profile string, headless bool) string {
	cmd := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" +
		" --remote-debugging-port=" + strconv.Itoa(port) +
		" --user-data-dir=" + profile +
		" --no-first-run"
	if headless {
		cmd += " --headless=new"
	}
	return cmd + " about:blank"
}

// (predicate) The cmdline-match law: BOTH the exact port flag and the
// exact profile flag must appear as whole argv ARGUMENTS, and a
// profile match only counts when the argument provably ENDS at the
// match (next span a flag or end-of-cmdline).
func TestOwnLaunchShapeMatches(t *testing.T) {
	cases := []struct {
		name    string
		cmdline string
		port    int
		profile string
		want    bool
	}{
		{"headless refresh shape", chromeCmdline(9341, testProfile, true), 9341, testProfile, true},
		{"headed login shape", chromeCmdline(9341, testProfile, false), 9341, testProfile, true},
		{"profile flag last (end of cmdline proves the argument)", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome --remote-debugging-port=9341 --user-data-dir=" + testProfile, 9341, testProfile, true},
		{"longer port must not match", chromeCmdline(93410, testProfile, true), 9341, testProfile, false},
		{"longer profile must not match (path extends past the flag)", chromeCmdline(9341, testProfile+"-other", true), 9341, testProfile, false},
		{"different port", chromeCmdline(9342, testProfile, true), 9341, testProfile, false},
		{"different profile", chromeCmdline(9341, "/Users/op/other-profile", true), 9341, testProfile, false},
		{"foreign server on the port", "/usr/local/bin/node server.js --port 9341", 9341, testProfile, false},
		{"port flag only (no profile)", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome --remote-debugging-port=9341 --headless=new", 9341, testProfile, false},
		{"profile flag only (no port)", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome --user-data-dir=" + testProfile, 9341, testProfile, false},
		{"empty cmdline", "", 9341, testProfile, false},
		// PREFIX AMBIGUITY (review 3-lane, codex variant): a FOREIGN
		// process whose profile is "/tmp/team other" (one space-bearing
		// argv) renders as "--user-data-dir=/tmp/team" + "other" in ps
		// output — token-presence matching classifies it OWN and kills
		// it. It must classify foreign: the span after the match is
		// "other" (not a flag), so the argument may continue.
		{"foreign space-bearing profile spans two tokens", chromeCmdline(9341, "/tmp/team other", true), 9341, "/tmp/team", false},
		// A Chrome CHILD (renderer/gpu/utility) inherits the browser
		// argv — never the main process we launched.
		{"renderer child echoing the argv", chromeCmdline(9341, testProfile, true) + " --type=renderer", 9341, testProfile, false},
		{"gpu child echoing the argv", chromeCmdline(9341, testProfile, true) + " --type=gpu-process", 9341, testProfile, false},
	}
	for _, tc := range cases {
		got, err := OwnLaunchShape(tc.cmdline, tc.port, tc.profile)
		if err != nil {
			t.Errorf("%s: unexpected refusal: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: OwnLaunchShape = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// (predicate refusal) A requested profile containing whitespace can
// never be proven from ps output (no argv boundaries): REFUSE with a
// pointed error — not a silent foreign (misleading) or own (unsafe)
// verdict. RED-FIRST: the r1 tokenizer returned a bare false here,
// silently misclassifying our own launch.
func TestOwnLaunchShapeRefusesSpaceProfile(t *testing.T) {
	for _, profile := range []string{
		"/Users/op/my profile",
		"/Users/op/my\tprofile",
	} {
		own, err := OwnLaunchShape(chromeCmdline(9341, profile, true), 9341, profile)
		if err == nil {
			t.Fatalf("profile %q: a whitespace-bearing profile must refuse with an error", profile)
		}
		if own {
			t.Errorf("profile %q: refused verdict must not be own", profile)
		}
		for _, want := range []string{"whitespace", "rename", "refuse"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("profile %q: pointed error must say %q: %v", profile, want, err)
			}
		}
	}
	// The refusal propagates through classification: nothing is Own,
	// nothing is Foreign, the caller gets the error.
	_, err := ClassifyPortHolders(9341, "/Users/op/my profile", []PortHolder{
		{PID: 4242, Cmdline: chromeCmdline(9341, "/Users/op/my profile", true)},
	})
	if err == nil {
		t.Fatal("ClassifyPortHolders must propagate the whitespace-profile refusal")
	}
}

// (classification) Own vs foreign sorting is pure holder-by-holder.
func TestClassifyPortHolders(t *testing.T) {
	own := PortHolder{PID: 4242, Cmdline: chromeCmdline(9341, testProfile, true)}
	foreign := PortHolder{PID: 9999, Cmdline: "/usr/local/bin/node dev-server.js"}

	// (a) our stale instance classifies Own.
	c, err := ClassifyPortHolders(9341, testProfile, []PortHolder{own})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Own) != 1 || len(c.Foreign) != 0 || c.Own[0].PID != 4242 {
		t.Errorf("own holder: %+v", c)
	}
	// (b) a foreign process classifies Foreign (never killed).
	c, err = ClassifyPortHolders(9341, testProfile, []PortHolder{foreign})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Foreign) != 1 || len(c.Own) != 0 || c.Foreign[0].PID != 9999 {
		t.Errorf("foreign holder: %+v", c)
	}
	// Mixed: sorted, both preserved — the policy in RecoverPort refuses.
	c, err = ClassifyPortHolders(9341, testProfile, []PortHolder{own, foreign})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Own) != 1 || len(c.Foreign) != 1 {
		t.Errorf("mixed holders: %+v", c)
	}
	// Unidentifiable cmdline (ps failed) is FOREIGN — never kill what
	// cannot be proven ours.
	c, err = ClassifyPortHolders(9341, testProfile, []PortHolder{{PID: 777, Cmdline: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Foreign) != 1 {
		t.Errorf("empty cmdline must classify foreign: %+v", c)
	}
	// (c) no holders at all.
	c, err = ClassifyPortHolders(9341, testProfile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Own) != 0 || len(c.Foreign) != 0 {
		t.Errorf("no holders: %+v", c)
	}
}

// recoverHarness swaps the process-touching seams for fakes.
type recoverHarness struct {
	mu           sync.Mutex
	holders      []PortHolder // current holder list (mutated by kills)
	killed       []int
	launched     int
	launchArgs   []interface{}
	terminateErr error
}

func withRecoverHarness(t *testing.T, holders []PortHolder) *recoverHarness {
	t.Helper()
	h := &recoverHarness{holders: holders}
	oldList, oldTerm, oldLaunch := listPortHolders, terminateHolder, launchChromeLane
	listPortHolders = func(port int) []PortHolder {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := make([]PortHolder, len(h.holders))
		copy(out, h.holders)
		return out
	}
	terminateHolder = func(pid int) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.killed = append(h.killed, pid)
		var kept []PortHolder
		for _, ph := range h.holders {
			if ph.PID != pid {
				kept = append(kept, ph)
			}
		}
		h.holders = kept
		return h.terminateErr
	}
	launchChromeLane = func(port int, profileDir string, headless bool) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.launched++
		h.launchArgs = []interface{}{port, profileDir, headless}
		return nil
	}
	t.Cleanup(func() {
		listPortHolders, terminateHolder, launchChromeLane = oldList, oldTerm, oldLaunch
	})
	return h
}

// (a) stale own instance detected -> terminated + fresh relaunch.
func TestRecoverPortReplacesOwnStaleInstance(t *testing.T) {
	h := withRecoverHarness(t, []PortHolder{
		{PID: 4242, Cmdline: chromeCmdline(9341, testProfile, true)},
	})
	if err := RecoverPort(context.Background(), 9341, testProfile, true); err != nil {
		t.Fatalf("own stale instance must recover, got: %v", err)
	}
	if len(h.killed) != 1 || h.killed[0] != 4242 {
		t.Errorf("the own stale PID must be terminated, killed=%v", h.killed)
	}
	if h.launched != 1 {
		t.Errorf("a fresh Chrome must be relaunched, launches=%d", h.launched)
	}
	if h.launchArgs[0] != 9341 || h.launchArgs[1] != testProfile || h.launchArgs[2] != true {
		t.Errorf("relaunch must reuse port+profile+headless: %v", h.launchArgs)
	}
}

// (b) foreign process on the port -> pointed error naming PID +
// cmdline; NEVER killed, nothing relaunched.
func TestRecoverPortRefusesForeign(t *testing.T) {
	cmdline := "/usr/local/bin/node dev-server.js --listen 9341"
	h := withRecoverHarness(t, []PortHolder{{PID: 9999, Cmdline: cmdline}})
	err := RecoverPort(context.Background(), 9341, testProfile, true)
	if err == nil {
		t.Fatal("a foreign holder must fail, not be killed")
	}
	msg := err.Error()
	for _, want := range []string{"9999", cmdline, "foreign"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error must name %q: %s", want, msg)
		}
	}
	if len(h.killed) != 0 {
		t.Errorf("no process may be killed for a foreign holder, killed=%v", h.killed)
	}
	if h.launched != 0 {
		t.Errorf("nothing may be relaunched onto a foreign-held port, launches=%d", h.launched)
	}
}

// (c) no holder -> normal relaunch path (the holder died mid-flight).
func TestRecoverPortNoHolderRelaunches(t *testing.T) {
	h := withRecoverHarness(t, nil)
	if err := RecoverPort(context.Background(), 9341, testProfile, true); err != nil {
		t.Fatalf("no holder must relaunch cleanly: %v", err)
	}
	if len(h.killed) != 0 {
		t.Errorf("nothing to kill, killed=%v", h.killed)
	}
	if h.launched != 1 {
		t.Errorf("exactly one relaunch expected, got %d", h.launched)
	}
}

// A killed own instance that never releases the port is an error, not
// an infinite wait.
func TestRecoverPortTimeoutWhenPortHeld(t *testing.T) {
	sticky := []PortHolder{{PID: 4242, Cmdline: chromeCmdline(9341, testProfile, true)}}
	h := withRecoverHarness(t, sticky)
	// The fake keeps the holder listed even after the kill (wedged).
	terminateHolder = func(pid int) error {
		h.mu.Lock()
		h.killed = append(h.killed, pid)
		h.mu.Unlock()
		return nil
	}
	oldWait := holderReleaseWait
	holderReleaseWait = 60 * time.Millisecond
	t.Cleanup(func() { holderReleaseWait = oldWait })
	err := RecoverPort(context.Background(), 9341, testProfile, true)
	if err == nil || !strings.Contains(err.Error(), "9341") {
		t.Fatalf("wedged holder must error naming the port: %v", err)
	}
}

// (KillChrome own-only law, review top finding 3/3) The cleanup path
// kills ONLY proven-own holders: a foreign process on the port is
// never killed; an own holder is. RED-FIRST: the r1 KillChrome
// pgrep-killed EVERY pid matching the port pattern — no profile
// check, renderer children included.
func TestKillChromeKillsOnlyOwnHolders(t *testing.T) {
	h := withRecoverHarness(t, []PortHolder{
		{PID: 9999, Cmdline: "/usr/local/bin/node dev-server.js --listen 9341"},
		{PID: 4242, Cmdline: chromeCmdline(9341, testProfile, true)},
	})
	KillChrome(9341, testProfile)
	if len(h.killed) != 1 || h.killed[0] != 4242 {
		t.Errorf("only the own holder may die, killed=%v (want [4242])", h.killed)
	}
	foreignSurvived := false
	for _, kept := range h.holders {
		if kept.PID == 9999 {
			foreignSurvived = true
		}
	}
	if !foreignSurvived {
		t.Error("the foreign holder (pid 9999) must survive KillChrome")
	}
}

// No holders (nothing listening on the port): KillChrome is a no-op.
func TestKillChromeNoHoldersIsNoop(t *testing.T) {
	h := withRecoverHarness(t, nil)
	KillChrome(9341, testProfile)
	if len(h.killed) != 0 {
		t.Errorf("nothing to kill, killed=%v", h.killed)
	}
}

// An unprovable profile (whitespace) refuses: KillChrome kills
// NOTHING — including a holder that is really ours — rather than
// guess.
func TestKillChromeRefusesSpaceProfile(t *testing.T) {
	profile := "/Users/op/my profile"
	h := withRecoverHarness(t, []PortHolder{
		{PID: 4242, Cmdline: chromeCmdline(9341, profile, true)},
	})
	KillChrome(9341, profile)
	if len(h.killed) != 0 {
		t.Errorf("unprovable profile must kill nothing, killed=%v", h.killed)
	}
}

// RecoverPort surfaces the whitespace-profile refusal as a pointed
// error instead of a misleading "foreign process" verdict.
func TestRecoverPortRefusesSpaceProfile(t *testing.T) {
	profile := "/Users/op/my profile"
	h := withRecoverHarness(t, []PortHolder{
		{PID: 4242, Cmdline: chromeCmdline(9341, profile, true)},
	})
	err := RecoverPort(context.Background(), 9341, profile, true)
	if err == nil {
		t.Fatal("whitespace profile must refuse recovery")
	}
	for _, want := range []string{"whitespace", "rename"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal must say %q: %v", want, err)
		}
	}
	if len(h.killed) != 0 {
		t.Errorf("refusal must kill nothing, killed=%v", h.killed)
	}
}

// (page-target check) The receipt scenario itself: the debug endpoint
// ANSWERS but /json/list carries no page target.
func TestPagelessHolderSignature(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"Browser":"Chrome/1415"}`)
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		// Page target GONE (the 24h corpse): only a background target.
		fmt.Fprint(w, `[{"id":"b1","type":"browser","webSocketDebuggerUrl":"ws://127.0.0.1:1","url":""}]`)
	})
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":"b1","type":"browser","webSocketDebuggerUrl":"ws://127.0.0.1:1","url":""}]`)
	}))
	dead.Close() // nothing listens anymore
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/json/list") {
			fmt.Fprint(w, `[{"id":"p1","type":"page","webSocketDebuggerUrl":"ws://127.0.0.1:2","url":"about:blank"}]`)
			return
		}
		fmt.Fprint(w, `{"Browser":"Chrome/1415"}`)
	}))
	defer healthy.Close()

	corpse := httptest.NewServer(mux)
	defer corpse.Close()

	ctx := context.Background()
	if !PagelessHolder(ctx, portOfServer(corpse)) {
		t.Error("endpoint alive + no page target = the stale-corpse signature")
	}
	if PagelessHolder(ctx, portOfServer(healthy)) {
		t.Error("a healthy browser with a page target is not stale")
	}
	if PagelessHolder(ctx, portOfServer(dead)) {
		t.Error("a dead endpoint is a launch/boot case, not a stale holder")
	}
	if PageTargetAlive(ctx, portOfServer(corpse)) {
		t.Error("PageTargetAlive must be false when no page target exists")
	}
	if !PageTargetAlive(ctx, portOfServer(healthy)) {
		t.Error("PageTargetAlive must see the page target")
	}
}

func portOfServer(srv *httptest.Server) int {
	parts := strings.Split(srv.URL, ":")
	n, _ := strconv.Atoi(parts[len(parts)-1])
	return n
}

// (orchestration) AttachWithRecovery: suspect fast path, plain-attach
// path, foreign refusal surfacing, and no-new-corpse cleanup.
func TestAttachWithRecovery(t *testing.T) {
	t.Run("stale suspect recovers without the 20s attach burn", func(t *testing.T) {
		restore := swapAttachSeams(t)
		restore.pageless = true
		attachCalls := 0
		attachFn = func(ctx context.Context, port int) (*Conn, error) {
			attachCalls++
			return &Conn{}, nil // the post-recovery attach succeeds
		}
		recovered := false
		recoverPort = func(ctx context.Context, port int, profileDir string, headless bool) error {
			recovered = true
			return nil
		}
		conn, relaunched, err := AttachWithRecovery(context.Background(), 9341, testProfile, true)
		if err != nil || conn == nil || !relaunched {
			t.Fatalf("recovery path: conn=%v relaunched=%v err=%v", conn, relaunched, err)
		}
		if !recovered {
			t.Fatal("the suspect signature must trigger recovery")
		}
		if attachCalls != 1 {
			t.Errorf("only the post-recovery attach may run (no 20s burn), calls=%d", attachCalls)
		}
	})

	t.Run("transient boot window is rechecked, not recovered (review P3)", func(t *testing.T) {
		restore := swapAttachSeams(t)
		restore.pageless = true
		probes := 0
		pagelessHolder = func(ctx context.Context, port int) bool {
			probes++
			return probes == 1 // /json/version answers before the first page target registers; healthy on recheck
		}
		attachFn = func(ctx context.Context, port int) (*Conn, error) {
			return &Conn{}, nil
		}
		recoverPort = func(ctx context.Context, port int, profileDir string, headless bool) error {
			t.Fatal("a transient boot window must NOT trigger recovery (it would kill our own booting Chrome)")
			return nil
		}
		conn, relaunched, err := AttachWithRecovery(context.Background(), 9341, testProfile, true)
		if err != nil || conn == nil || relaunched {
			t.Fatalf("transient window: conn=%v relaunched=%v err=%v", conn, relaunched, err)
		}
		if probes != 2 {
			t.Errorf("the signature must be probed twice (recheck), probes=%d", probes)
		}
	})

	t.Run("healthy attach skips recovery entirely", func(t *testing.T) {
		restore := swapAttachSeams(t)
		restore.pageless = false
		attachFn = func(ctx context.Context, port int) (*Conn, error) {
			return &Conn{}, nil
		}
		recoverPort = func(ctx context.Context, port int, profileDir string, headless bool) error {
			t.Fatal("a healthy attach must not recover")
			return nil
		}
		conn, relaunched, err := AttachWithRecovery(context.Background(), 9341, testProfile, true)
		if err != nil || conn == nil || relaunched {
			t.Fatalf("healthy path: conn=%v relaunched=%v err=%v", conn, relaunched, err)
		}
	})

	t.Run("foreign holder error keeps the attach context", func(t *testing.T) {
		restore := swapAttachSeams(t)
		restore.pageless = false
		attachFn = func(ctx context.Context, port int) (*Conn, error) {
			return nil, fmt.Errorf("cdp attach: no page target on port %d", port)
		}
		recoverPort = func(ctx context.Context, port int, profileDir string, headless bool) error {
			return fmt.Errorf("port 9341 is held by a foreign process — refusing to kill: pid 9999 (node dev-server.js)")
		}
		_, _, err := AttachWithRecovery(context.Background(), 9341, testProfile, true)
		if err == nil {
			t.Fatal("foreign holder must surface an error")
		}
		msg := err.Error()
		for _, want := range []string{"no page target", "9999", "foreign"} {
			if !strings.Contains(msg, want) {
				t.Errorf("combined error must keep %q: %s", want, msg)
			}
		}
	})

	t.Run("failed retry after relaunch kills the replacement (no new corpse)", func(t *testing.T) {
		restore := swapAttachSeams(t)
		restore.pageless = true
		attachFn = func(ctx context.Context, port int) (*Conn, error) {
			return nil, fmt.Errorf("cdp attach: timed out")
		}
		recoverPort = func(ctx context.Context, port int, profileDir string, headless bool) error {
			return nil // relaunched fine
		}
		killed := false
		killChromeFn = func(port int, profileDir string) { killed = true }
		_, _, err := AttachWithRecovery(context.Background(), 9341, testProfile, true)
		if err == nil {
			t.Fatal("a failed retry must error")
		}
		if !killed {
			t.Error("the relaunched replacement must be killed when the retry attach fails")
		}
	})
}

// attachSeams bundles the AttachWithRecovery injection points.
type attachSeams struct {
	pageless bool
}

func swapAttachSeams(t *testing.T) *attachSeams {
	t.Helper()
	s := &attachSeams{}
	oldPageless, oldAttach, oldRecover, oldKill, oldDelay := pagelessHolder, attachFn, recoverPort, killChromeFn, pagelessRecheckDelay
	pagelessHolder = func(ctx context.Context, port int) bool { return s.pageless }
	killChromeFn = func(port int, profileDir string) {}
	pagelessRecheckDelay = time.Millisecond // keep the recheck fast in tests
	t.Cleanup(func() {
		pagelessHolder, attachFn, recoverPort, killChromeFn = oldPageless, oldAttach, oldRecover, oldKill
		pagelessRecheckDelay = oldDelay
	})
	return s
}
