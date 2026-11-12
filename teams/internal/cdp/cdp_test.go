// cdp_test.go — CDP wire decoding (W2.7): events carry their payload
// in "params", responses in "result".
package cdp

import (
	"encoding/json"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A CDP NOTIFICATION puts its payload under "params" — the r1 code
// read "result" for events, so SharePoint interception always saw nil.
func TestRPCRespEventPayloadInParams(t *testing.T) {
	notification := []byte(`{"method":"Network.requestWillBeSent","params":{"request":{"url":"https://x/_api/","headers":{"Authorization":"Bearer LONGTOKEN"}}}}`)
	var r rpcResp
	if err := json.Unmarshal(notification, &r); err != nil {
		t.Fatal(err)
	}
	if r.Method == "" {
		t.Fatal("method missing")
	}
	if len(r.Params) == 0 {
		t.Fatal("EVENT PAYLOAD MUST DECODE FROM params (was always-nil in r1)")
	}
	var ev struct {
		Request struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(r.Params, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Request.Headers["Authorization"] != "Bearer LONGTOKEN" {
		t.Errorf("auth header lost: %+v", ev.Request.Headers)
	}

	// A RESPONSE carries its payload under "result" with the id.
	response := []byte(`{"id":7,"result":{"value":"ok"}}`)
	var r2 rpcResp
	if err := json.Unmarshal(response, &r2); err != nil {
		t.Fatal(err)
	}
	if r2.ID != 7 || string(r2.Result) != `{"value":"ok"}` {
		t.Errorf("response decode: id=%d result=%s", r2.ID, r2.Result)
	}

	// Event construction uses Params.
	ev2 := &Event{Method: r.Method, Params: r.Params}
	if ev2.Method != "Network.requestWillIsSent" && ev2.Method != "Network.requestWillBeSent" {
		t.Errorf("event method: %s", ev2.Method)
	}
}

// (reap, review finding agy) The direct-launch lane must never leave a
// zombie: a started child that is never Wait()ed stays in the process
// table (stat Z) after it exits. startReaped retires it in the
// background — RED-FIRST against a bare cmd.Start(), where the pid
// stays zombied until the parent exits.
func TestStartReapedReapsChild(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skipf("zombie-state check is darwin-specific: %s", runtime.GOOS)
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := startReaped(cmd); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	// Phase 1: wait for the child to EXIT (briefly R/S, then Z or —
	// if the reap is instant — already gone).
	for time.Now().Before(deadline) {
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=").Output()
		if err != nil {
			return // pid already left the table — reaped
		}
		if strings.Contains(string(out), "Z") {
			break // exited; now the reaper must retire it
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Phase 2: the zombie must be reaped promptly, not linger.
	for time.Now().Before(deadline) {
		if _, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=").Output(); err != nil {
			return // gone from the table — reaped
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("child pid %d stayed a zombie (never reaped) — startReaped must Wait() its child", pid)
}
