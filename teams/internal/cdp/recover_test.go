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
// exact profile flag must appear as whole argv tokens.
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
		{"longer port must not match", chromeCmdline(93410, testProfile, true), 9341, testProfile, false},
		{"different port", chromeCmdline(9342, testProfile, true), 9341, testProfile, false},
		{"different profile", chromeCmdline(9341, "/Users/op/other-profile", true), 9341, testProfile, false},
		{"foreign server on the port", "/usr/local/bin/node server.js --port 9341", 9341, testProfile, false},
		{"port flag only (no profile)", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome --remote-debugging-port=9341 --headless=new", 9341, testProfile, false},
		{"profile flag only (no port)", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome --user-data-dir=" + testProfile, 9341, testProfile, false},
		{"empty cmdline", "", 9341, testProfile, false},
	}
	for _, tc := range cases {
		if got := OwnLaunchShape(tc.cmdline, tc.port, tc.profile); got != tc.want {
			t.Errorf("%s: OwnLaunchShape = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// (classification) Own vs foreign sorting is pure holder-by-holder.
func TestClassifyPortHolders(t *testing.T) {
	own := PortHolder{PID: 4242, Cmdline: chromeCmdline(9341, testProfile, true)}
	foreign := PortHolder{PID: 9999, Cmdline: "/usr/local/bin/node dev-server.js"}

	// (a) our stale instance classifies Own.
	c := ClassifyPortHolders(9341, testProfile, []PortHolder{own})
	if len(c.Own) != 1 || len(c.Foreign) != 0 || c.Own[0].PID != 4242 {
		t.Errorf("own holder: %+v", c)
	}
	// (b) a foreign process classifies Foreign (never killed).
	c = ClassifyPortHolders(9341, testProfile, []PortHolder{foreign})
	if len(c.Foreign) != 1 || len(c.Own) != 0 || c.Foreign[0].PID != 9999 {
		t.Errorf("foreign holder: %+v", c)
	}
	// Mixed: sorted, both preserved — the policy in RecoverPort refuses.
	c = ClassifyPortHolders(9341, testProfile, []PortHolder{own, foreign})
	if len(c.Own) != 1 || len(c.Foreign) != 1 {
		t.Errorf("mixed holders: %+v", c)
	}
	// Unidentifiable cmdline (ps failed) is FOREIGN — never kill what
	// cannot be proven ours.
	c = ClassifyPortHolders(9341, testProfile, []PortHolder{{PID: 777, Cmdline: ""}})
	if len(c.Foreign) != 1 {
		t.Errorf("empty cmdline must classify foreign: %+v", c)
	}
	// (c) no holders at all.
	c = ClassifyPortHolders(9341, testProfile, nil)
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
		killChromeFn = func(port int) { killed = true }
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
	oldPageless, oldAttach, oldRecover, oldKill := pagelessHolder, attachFn, recoverPort, killChromeFn
	pagelessHolder = func(ctx context.Context, port int) bool { return s.pageless }
	killChromeFn = func(port int) {}
	t.Cleanup(func() {
		pagelessHolder, attachFn, recoverPort, killChromeFn = oldPageless, oldAttach, oldRecover, oldKill
	})
	return s
}
