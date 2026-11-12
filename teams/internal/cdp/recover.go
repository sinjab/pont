// recover.go — self-healing for a stale page-less Chrome holding the
// CDP debug port.
//
// Live receipt (Nov 12 2026 16:33 GST): the previous day's refresh
// Chrome (launched Nov 11 16:32 with --remote-debugging-port=9341
// --user-data-dir=<profile> --headless=new about:blank) sat 24h with
// NO page target while still holding port 9341. Every teamsctl call
// then failed "cdp attach: no page target on port 9341": the refresher
// could neither attach (no target) nor relaunch (EnsureChrome sees the
// port alive and defers to the holder). Recovery meant killing the PID
// by hand. Refreshes leaving page-less Chrome corpses recur ~24h.
//
// The repair, in order:
//
//  1. PagelessHolder detects the corpse signature FAST (endpoint
//     answers /json/version, /json/list has no page target) so the
//     recovery runs before Attach's 20-second retry burn. A freshly
//     launched Chrome does not answer /json/version yet — boot never
//     trips this check.
//  2. The port holders are listed (lsof listeners + ps cmdlines,
//     FAILING CLOSED on an inspection error — never "no holders") and
//     classified by OwnLaunchShape: a cmdline is OURS only when it
//     carries BOTH the exact --remote-debugging-port=<port> and
//     --user-data-dir=<profile> argv ARGUMENTS, with the profile
//     argument's end PROVEN (end-of-cmdline or an allowlisted
//     follow-up span). A whitespace-bearing profile path is refused
//     up front — at launch, before any spawn.
//  3. Own stale instances are terminated and a fresh headless Chrome
//     is relaunched on the same profile; a FOREIGN holder is never
//     killed — the error names its PID and full cmdline.
package cdp

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// PortHolder is one process listening on the debug port.
type PortHolder struct {
	PID     int
	Cmdline string
}

// afterProfileAllowlist is the CLOSED set of argv spans that may
// FOLLOW our "--user-data-dir=<profile>" argument and still prove the
// argument ended there (codex R2: a "-" prefix alone proves nothing —
// a foreign profile "/tmp/team --other" renders as the two spans
// "--user-data-dir=/tmp/team" + "--other"). Every span teamsctl
// itself ever emits after the profile flag is listed; end-of-cmdline
// also proves the end. Anything else is ambiguous → foreign.
var afterProfileAllowlist = map[string]bool{
	"--no-first-run": true,
	"--headless=new": true,
	"about:blank":    true,
}

// OwnLaunchShape reports whether a cmdline is exactly the shape
// teamsctl launches its harvest Chrome MAIN process with for this
// port + profile: BOTH "--remote-debugging-port=<port>" and
// "--user-data-dir=<profile>" must appear as whole argv ARGUMENTS
// (argument equality anchors the port — 9341 can never match 93410).
// Headed and headless variants both match. A Chrome child process
// (--type=renderer & friends, which inherit the browser argv) never
// matches. A differently-spelled profile path (symlinks, trailing
// slashes) does NOT match and classifies foreign — the safe
// direction: we only ever terminate what is provably ours.
//
// ps output carries NO argv boundaries (arguments are joined with
// spaces), so two ambiguities are handled explicitly:
//
//   - a requested profile containing whitespace can never be PROVEN
//     from a cmdline — refuse with a pointed error instead of
//     guessing (the caller must not kill anything);
//   - a "--user-data-dir=X" match only counts when the argument
//     provably ENDS at X: end-of-cmdline, or the next span is in
//     afterProfileAllowlist (the closed set of spans teamsctl itself
//     emits after the profile flag). Otherwise the real argument may
//     continue — "--user-data-dir=/tmp/team" + "other" spans render
//     identically to a foreign profile "/tmp/team other", which
//     token-presence matching would miskill.
//
// validateProfileDir refuses whitespace-bearing profile paths UP
// FRONT — at launch (the root fix: attach can succeed while the
// deferred cleanup kill later refuses on the same unprovability,
// orphaning the Chrome) and at classification. ps output joins argv
// with spaces, so a space-bearing --user-data-dir argument can never
// be proven; every owner/kill decision refuses to guess.
func validateProfileDir(profileDir string) error {
	if i := strings.IndexFunc(filepath.Clean(profileDir), unicode.IsSpace); i >= 0 {
		return fmt.Errorf(
			"profile path %q contains whitespace: a space-bearing --user-data-dir argument cannot be proven from ps output (no argv boundaries) — rename the profile directory; launch, ownership, and kill checks refuse to guess",
			profileDir)
	}
	return nil
}

func OwnLaunchShape(cmdline string, port int, profileDir string) (bool, error) {
	if cmdline == "" || profileDir == "" {
		return false, nil
	}
	if err := validateProfileDir(profileDir); err != nil {
		return false, err
	}
	wantPort := "--remote-debugging-port=" + strconv.Itoa(port)
	wantProfile := "--user-data-dir=" + filepath.Clean(profileDir)
	toks := strings.Fields(cmdline)
	hasPort, hasProfile := false, false
	for i, tok := range toks {
		if strings.HasPrefix(tok, "--type=") {
			// Chrome child (renderer/gpu/utility) echoing the browser
			// argv — not the main process teamsctl launched.
			return false, nil
		}
		switch tok {
		case wantPort:
			// Integer flags cannot continue across whitespace — span
			// equality IS argument equality for the port.
			hasPort = true
		case wantProfile:
			// Paths CAN continue across spans (space-bearing argv):
			// only end-of-cmdline or an allowlisted follow-up span
			// proves the argument ended exactly at the match.
			if i+1 == len(toks) || afterProfileAllowlist[toks[i+1]] {
				hasProfile = true
			}
		}
	}
	return hasPort && hasProfile, nil
}

// PortHoldersClass sorts the holders into ours (safe to terminate) and
// foreign (never touched).
type PortHoldersClass struct {
	Own     []PortHolder
	Foreign []PortHolder
}

// ClassifyPortHolders sorts holders by the launch-shape predicate. An
// unidentifiable cmdline (ps failed) sorts foreign — never kill what
// cannot be proven ours. An unprovable profile (whitespace in the
// path) REFUSES with OwnLaunchShape's error. The
// refuse-on-any-foreign POLICY lives in RecoverPort.
func ClassifyPortHolders(port int, profileDir string, holders []PortHolder) (PortHoldersClass, error) {
	var class PortHoldersClass
	for _, h := range holders {
		own, err := OwnLaunchShape(h.Cmdline, port, profileDir)
		if err != nil {
			return class, err
		}
		if own {
			class.Own = append(class.Own, h)
		} else {
			class.Foreign = append(class.Foreign, h)
		}
	}
	return class, nil
}

// Process-touching seams (swapped in unit tests).
var (
	listPortHolders  = defaultListPortHolders
	terminateHolder  = defaultTerminateHolder
	launchChromeLane = LaunchChrome
	readCmdline      = procCmdline
)

// holderReleaseWait bounds how long a terminated own instance gets to
// release the port before the recovery gives up.
var holderReleaseWait = 5 * time.Second

// defaultListPortHolders returns the PIDs LISTENING on the port with
// their full cmdlines (lsof + ps). FAILS CLOSED: an lsof that cannot
// run, or answers garbage, is an inspection ERROR — the caller
// refuses to act on a port it could not inspect (never "no holders").
func defaultListPortHolders(port int) ([]PortHolder, error) {
	out, err := exec.Command("lsof",
		"-ti", fmt.Sprintf("tcp:%d", port), "-sTCP:LISTEN").Output()
	holders, perr := parseHolderOutput(out, err)
	if perr != nil {
		return nil, perr
	}
	for i := range holders {
		holders[i].Cmdline = readCmdline(holders[i].PID)
	}
	return holders, nil
}

// parseHolderOutput classifies lsof stdout + run error into holders.
// lsof exits 1 with EMPTY output when nothing listens — that is a
// clean miss, not an error. A spawn failure (lsof missing), a
// non-zero exit WITH output, or non-numeric/non-positive pid lines
// are inspection errors: fail closed, never silently "no holders"
// (the r1 code skipped garbage lines and could relaunch onto a port
// an unread process was holding).
func parseHolderOutput(stdout []byte, runErr error) ([]PortHolder, error) {
	text := strings.TrimSpace(string(stdout))
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) && text == "" {
			return nil, nil // lsof's clean "no matches" exit
		}
		return nil, fmt.Errorf("lsof: %v", runErr)
	}
	if text == "" {
		return nil, nil
	}
	var holders []PortHolder
	for _, line := range strings.Split(text, "\n") {
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("lsof: unparsable holder line %q", line)
		}
		holders = append(holders, PortHolder{PID: pid})
	}
	return holders, nil
}

// procCmdline reads a process's full argv via ps ("" when unreadable).
func procCmdline(pid int) string {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func defaultTerminateHolder(pid int) error {
	return exec.Command("kill", strconv.Itoa(pid)).Run()
}

// RecoverPort repairs the debug port after an attach failure:
//
//   - FOREIGN holder  -> pointed error (PID + cmdline); never killed.
//   - OWN stale holder(s) -> terminated, then a fresh Chrome relaunches
//     on the same port + profile.
//   - no holder       -> plain relaunch (the holder died mid-flight).
//
// A successful return always means a fresh Chrome was launched — the
// caller retries the attach.
func RecoverPort(ctx context.Context, port int, profileDir string, headless bool) error {
	holders, ierr := listPortHolders(port)
	if ierr != nil {
		return fmt.Errorf(
			"port %d recovery: could not inspect port holders: %v — refusing to relaunch on an uninspectable port",
			port, ierr)
	}
	class, err := ClassifyPortHolders(port, profileDir, holders)
	if err != nil {
		return fmt.Errorf("port %d recovery: %w", port, err)
	}
	if len(class.Foreign) > 0 {
		var parts []string
		for _, f := range class.Foreign {
			parts = append(parts, fmt.Sprintf("pid %d (%s)", f.PID, f.Cmdline))
		}
		return fmt.Errorf(
			"port %d is held by a foreign process — refusing to kill: %s; free the port or pass --cdp-port",
			port, strings.Join(parts, "; "))
	}
	if len(class.Own) == 0 {
		return launchChromeLane(port, profileDir, headless)
	}
	var pids []string
	for _, own := range class.Own {
		if err := terminateHolder(own.PID); err != nil {
			return fmt.Errorf("terminate stale own chrome pid %d: %w", own.PID, err)
		}
		pids = append(pids, strconv.Itoa(own.PID))
	}
	deadline := time.Now().Add(holderReleaseWait)
	for time.Now().Before(deadline) {
		// An inspection error here is "cannot confirm release" — keep
		// waiting; the timeout below errors rather than guessing.
		if cur, ierr := listPortHolders(port); ierr == nil && len(cur) == 0 {
			return launchChromeLane(port, profileDir, headless)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("stale own chrome (pid %s) did not release port %d",
		strings.Join(pids, ","), port)
}

// PageTargetAlive reports whether the debug endpoint currently serves
// a page target (one /json/list probe — no retry loop).
func PageTargetAlive(ctx context.Context, port int) bool {
	targets, err := listTargets(ctx, port)
	if err != nil {
		return false
	}
	for _, t := range targets {
		if t.Type == "page" && t.WebsocketURL != "" {
			return true
		}
	}
	return false
}

// PagelessHolder is the stale-corpse signature: the debug endpoint
// ANSWERS but no page target exists. A booting Chrome does not answer
// yet and a healthy one has a target — neither trips this.
func PagelessHolder(ctx context.Context, port int) bool {
	return debugPortAlive(ctx, port) && !PageTargetAlive(ctx, port)
}

// AttachWithRecovery attaches to the debug port, repairing a stale
// page-less holder first when the signature is present (fast path — no
// 20-second attach burn), and again after any attach failure. Returns
// the connection and whether recovery RELAUNCHED Chrome (the caller
// owns that process for its kill-after bookkeeping). A relaunched
// replacement whose retry attach still fails is killed — recovery must
// never leave a new corpse.
var (
	attachFn       = Attach
	recoverPort    = RecoverPort
	killChromeFn   = KillChrome
	pagelessHolder = PagelessHolder
)

// pagelessRecheckDelay is the beat AttachWithRecovery waits before
// re-probing a page-less signature: a freshly launched Chrome can
// answer /json/version before its first page target registers, and
// recovering on that transient window would kill our own booting
// instance (time cost, not correctness — recovery would relaunch).
var pagelessRecheckDelay = 500 * time.Millisecond

func AttachWithRecovery(ctx context.Context, port int, profileDir string, headless bool) (*Conn, bool, error) {
	if pagelessHolder(ctx, port) {
		// Transient-window guard (review P3): a still-booting Chrome
		// can answer /json/version before its first page target
		// exists. One re-probe after a beat — only a signature that
		// PERSISTS is a stale corpse worth killing.
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(pagelessRecheckDelay):
		}
		if pagelessHolder(ctx, port) {
			return recoverAndAttach(ctx, port, profileDir, headless, nil)
		}
	}
	conn, err := attachFn(ctx, port)
	if err == nil {
		return conn, false, nil
	}
	return recoverAndAttach(ctx, port, profileDir, headless, err)
}

func recoverAndAttach(ctx context.Context, port int, profileDir string, headless bool, firstErr error) (*Conn, bool, error) {
	if err := recoverPort(ctx, port, profileDir, headless); err != nil {
		if firstErr != nil {
			return nil, false, fmt.Errorf("%w — %v", firstErr, err)
		}
		return nil, false, err
	}
	conn, err := attachFn(ctx, port)
	if err != nil {
		// The relaunch is ours; a failed retry must not leak it.
		killChromeFn(port, profileDir)
		if firstErr != nil {
			return nil, false, fmt.Errorf("%w — retry after relaunch: %v", firstErr, err)
		}
		return nil, false, err
	}
	return conn, true, nil
}
