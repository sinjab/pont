// Package cdp implements the raw Chrome DevTools Protocol lane used for
// the token harvest, FluidEmbedCard fetches, and SharePoint token
// interception — no Playwright, no Node: a real Google Chrome launched
// via `open -na "Google Chrome" --args --remote-debugging-port=<port>
// --user-data-dir=<profile> --no-first-run [--headless=new] about:blank`,
// driven over the DevTools HTTP + WebSocket endpoints.
package cdp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// DevTools describes one browser target (from /json/list).
type DevTools struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	WebsocketURL string `json:"webSocketDebuggerUrl"`
	URL          string `json:"url"`
}

// Conn is a CDP session attached to a page target.
type Conn struct {
	ws   *websocket.Conn
	next int64
	mu   sync.Mutex
	// pending receives the next response for a request id.
	pending map[int64]chan *rpcResp
	evMu    sync.Mutex
	events  chan *Event
	closed  chan struct{}
	closeMu sync.Once
}

type rpcReq struct {
	ID     int64       `json:"id"`
	Method string      `json:"method"`
	Params interface{} `json:"params,omitempty"`
}

// rpcResp answers a call (Result set) OR carries an unsolicited event
// (Method + Params set — CDP events put their payload in "params",
// NOT "result").
type rpcResp struct {
	ID     int64           `json:"id"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Event is an unsolicited CDP notification (payload from "params").
type Event struct {
	Method string
	Params json.RawMessage
}

// readLimit bounds a single CDP frame (network events can be large;
// the library default is 32 KiB and KILLS the connection on exceed).
const readLimit = 64 << 20 // 64 MiB

// debugPortAlive reports whether a Chrome debug endpoint answers on
// the port (an already-running browser we can ATTACH to — never kill
// one we did not launch).
func debugPortAlive(ctx context.Context, port int) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

// Spawn seams (swapped in unit tests — tests never exercise the live
// spawn lanes). spawnDirect starts the browser binary; spawnOpen
// rides LaunchServices (`open -na`). chromeBin is the direct-lane
// binary path; tests point it at any on-disk file so the lane choice
// under test is the code's, not the host's.
var (
	spawnDirect = func(cmd *exec.Cmd) error { return startReaped(cmd) }
	spawnOpen   = func(args []string) error { return exec.Command("open", args...).Run() }
	chromeBin   = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
)

// launchedPid retains the PID of the most recent Chrome this process
// launched on the direct binary lane (0 = none yet / the open lane,
// which never learns a pid). It closes the launched-but-not-yet-
// listening window lsof cannot see: KillChrome can still reach that
// orphan after re-verifying its cmdline (killRetainedLauncher).
var launchedPid atomic.Int64

// LaunchChrome starts a NEW real Google Chrome with remote debugging.
// headless adds --headless=new (the silent harvest/download lane);
// interactive login omits it so the operator can sign in. The profile
// path is validated BEFORE any spawn: a whitespace-bearing profile
// can never be proven ours later (ps carries no argv boundaries), so
// the deferred cleanup kill would refuse and orphan the Chrome —
// refuse at launch with the rename fix instead. The direct binary
// lane starts the browser MAIN process, reaps it in the background
// when it exits (a started-but-never-Waited child stays a zombie),
// and retains its PID for the cleanup kill; the `open -na` fallback
// lane exits as soon as LaunchServices accepts and Run() reaps the
// launcher child the same way.
func LaunchChrome(port int, profileDir string, headless bool) error {
	if err := validateProfileDir(profileDir); err != nil {
		return err
	}
	// Direct binary launch, NOT `open -na "Google Chrome" --args …`:
	// on macOS, `open --args` flags only apply on a COLD app launch —
	// when the user's main Chrome is already running, `open -na`
	// forwards to it and the debug-port/user-data-dir args are silently
	// IGNORED (proven live Nov 10 2026: attach refused while the main
	// Chrome ran). The binary path with its own user-data-dir always
	// starts a separate instance.
	bin := chromeBin
	if _, err := os.Stat(bin); err != nil {
		// Fall back to the open lane only if the binary moved.
		args := []string{
			"-na", "Google Chrome", "--args",
			fmt.Sprintf("--remote-debugging-port=%d", port),
			"--user-data-dir=" + profileDir,
			"--no-first-run",
		}
		if headless {
			args = append(args, "--headless=new")
		}
		args = append(args, "about:blank")
		return spawnOpen(args)
	}
	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir=" + profileDir,
		"--no-first-run",
	}
	if headless {
		args = append(args, "--headless=new")
	}
	args = append(args, "about:blank")
	cmd := exec.Command(bin, args...)
	if err := spawnDirect(cmd); err != nil {
		return err
	}
	if cmd.Process != nil {
		launchedPid.Store(int64(cmd.Process.Pid))
	}
	return nil
}

// startReaped starts cmd and reaps it in the background when it exits
// — a started process that is never Wait()ed stays a zombie forever
// (and KillChrome's kill retires the Chrome main through here too).
func startReaped(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// EnsureChrome attaches to a browser already listening on the port, or
// launches one. Returns whether THIS call launched it — the only case
// in which the caller may later KillChrome (a headed login window
// somebody else opened must never be killed by a background refresh).
func EnsureChrome(ctx context.Context, port int, profileDir string, headless bool) (launched bool, err error) {
	if debugPortAlive(ctx, port) {
		return false, nil
	}
	if err := LaunchChrome(port, profileDir, headless); err != nil {
		return false, fmt.Errorf("launch chrome: %w", err)
	}
	return true, nil
}

// KillChrome terminates ONLY the Chrome instances this tool provably
// launched for this port + profile. Port holders are enumerated
// (lsof LISTEN holders — Chrome renderer children never listen, so
// only browser MAIN processes surface) and each is killed only when
// its full cmdline matches the exact teamsctl launch shape
// (OwnLaunchShape: same debug port AND same profile directory). A
// foreign process on the port — or an unprovable profile path —
// kills NOTHING. Only call this when EnsureChrome reported
// launched=true.
func KillChrome(port int, profileDir string) {
	holders, ierr := listPortHolders(port)
	if ierr != nil {
		// Uninspectable port: refuse to kill rather than guess (the
		// attach/recovery lane surfaces the same condition loudly).
		return
	}
	class, err := ClassifyPortHolders(port, profileDir, holders)
	if err != nil {
		// Unprovable (e.g. whitespace in the profile path): refuse to
		// kill rather than guess.
		return
	}
	killed := map[int]bool{}
	for _, own := range class.Own {
		_ = terminateHolder(own.PID)
		killed[own.PID] = true
	}
	killRetainedLauncher(port, profileDir, killed)
}

// killRetainedLauncher terminates the Chrome THIS process launched
// directly when the port-holder scan did not already cover it — the
// launched-but-not-yet-listening orphan (claude R2 P3) that lsof
// cannot see yet. The kill-safety fence governs: the pid's CURRENT
// cmdline is re-verified against the exact launch shape first — a
// recycled pid or any foreign process is never killed on the retained
// value alone.
func killRetainedLauncher(port int, profileDir string, killed map[int]bool) {
	pid := int(launchedPid.Load())
	if pid <= 0 || killed[pid] {
		return
	}
	own, err := OwnLaunchShape(readCmdline(pid), port, profileDir)
	if err != nil || !own {
		return
	}
	_ = terminateHolder(pid)
}

// listTargets fetches /json/list from the debug port (bounded client).
func listTargets(ctx context.Context, port int) ([]DevTools, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/json/list", port), nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var targets []DevTools
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil, err
	}
	return targets, nil
}

// Attach waits for the debug endpoint to answer, picks a page target,
// and opens the WebSocket session.
func Attach(ctx context.Context, port int) (*Conn, error) {
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		targets, err := listTargets(ctx, port)
		if err == nil {
			for _, t := range targets {
				if t.Type == "page" && t.WebsocketURL != "" {
					return dial(ctx, t.WebsocketURL)
				}
			}
			lastErr = fmt.Errorf("no page target on port %d", port)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("cdp attach: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func dial(ctx context.Context, url string) (*Conn, error) {
	ws, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(readLimit)
	c := &Conn{
		ws:      ws,
		pending: map[int64]chan *rpcResp{},
		events:  make(chan *Event, 128),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *Conn) readLoop() {
	// The reader is the event channel's sole producer — closing here
	// releases consumers ranging over Events().
	defer close(c.events)
	defer c.closeMu.Do(func() { close(c.closed) })
	for {
		msgType, data, err := c.ws.Read(context.Background())
		if err != nil {
			return
		}
		if msgType != websocket.MessageText {
			continue
		}
		var r rpcResp
		if err := json.Unmarshal(data, &r); err != nil {
			continue
		}
		if r.Method != "" {
			// Unsolicited event: payload lives in "params".
			c.evMu.Lock()
			select {
			case c.events <- &Event{Method: r.Method, Params: r.Params}:
			default: // event queue full — drop; callers poll state instead
			}
			c.evMu.Unlock()
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[r.ID]
		if ok {
			delete(c.pending, r.ID)
		}
		c.mu.Unlock()
		if ok {
			ch <- &r
		}
	}
}

// Close terminates the WebSocket session.
func (c *Conn) Close() error {
	err := c.ws.Close(websocket.StatusNormalClosure, "")
	c.closeMu.Do(func() { close(c.closed) })
	return err
}

// Events exposes the unsolicited-event stream (e.g. Network domain).
// The channel closes when the connection dies.
func (c *Conn) Events() <-chan *Event { return c.events }

// Call sends a CDP command and awaits its response, bounded by BOTH
// the caller context and a per-call timeout; a dead connection (Chrome
// killed/crashed) returns promptly instead of hanging forever.
func (c *Conn) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan *rpcResp, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	// The pending entry is removed on EVERY exit path.
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	payload, err := json.Marshal(rpcReq{ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := c.ws.Write(wctx, websocket.MessageText, payload); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-wctx.Done():
		return nil, fmt.Errorf("cdp %s: timed out", method)
	case <-c.closed:
		return nil, fmt.Errorf("cdp %s: connection closed", method)
	case r := <-ch:
		if r.Error != nil {
			return nil, fmt.Errorf("cdp %s: %s", method, r.Error.Message)
		}
		return r.Result, nil
	}
}

// Navigate loads a URL in the attached page and waits for the
// navigation to be issued.
func (c *Conn) Navigate(ctx context.Context, url string) error {
	_, err := c.Call(ctx, "Page.navigate", map[string]string{"url": url})
	return err
}

// EvaluateResult is the Runtime.evaluate reply envelope.
type EvaluateResult struct {
	Result struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text string `json:"text"`
	} `json:"exceptionDetails"`
}

// Evaluate runs JavaScript in the page (awaitPromise for async code) and
// returns the JSON value the expression resolved to. Value is nil for
// undefined results.
func (c *Conn) Evaluate(ctx context.Context, expression string) (json.RawMessage, error) {
	out, err := c.Call(ctx, "Runtime.evaluate", map[string]interface{}{
		"expression":    expression,
		"awaitPromise":  true,
		"returnByValue": true,
	})
	if err != nil {
		return nil, err
	}
	var ev EvaluateResult
	if err := json.Unmarshal(out, &ev); err != nil {
		return nil, err
	}
	if ev.ExceptionDetails != nil {
		return nil, fmt.Errorf("cdp evaluate: %s", ev.ExceptionDetails.Text)
	}
	return ev.Result.Value, nil
}

// EvaluateString runs the expression and returns its string value.
func (c *Conn) EvaluateString(ctx context.Context, expression string) (string, error) {
	v, err := c.Evaluate(ctx, expression)
	if err != nil {
		return "", err
	}
	if v == nil {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", err
	}
	return s, nil
}

// Download fetches a URL inside the page with credentials included and
// returns the bytes (base64 bridge via fetch/arrayBuffer).
func (c *Conn) Download(ctx context.Context, url string) ([]byte, error) {
	expr := fmt.Sprintf(`(async () => {
		const r = await fetch(%q, {credentials: 'include'});
		if (!r.ok) { throw new Error('HTTP ' + r.status); }
		const buf = await r.arrayBuffer();
		let bin = '';
		const bytes = new Uint8Array(buf);
		const chunk = 0x8000;
		for (let i = 0; i < bytes.length; i += chunk) {
			bin += String.fromCharCode.apply(null, bytes.subarray(i, i + chunk));
		}
		return btoa(bin);
	})()`, url)
	b64, err := c.EvaluateString(ctx, expr)
	if err != nil {
		return nil, err
	}
	return base64Decode(b64)
}

func base64Decode(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return base64.StdEncoding.DecodeString(s)
}
