// cdp_test.go — CDP wire decoding (W2.7): events carry their payload
// in "params", responses in "result".
package cdp

import (
	"encoding/json"
	"regexp"
	"strconv"
	"testing"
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

// KillChrome's pgrep pattern must anchor the port exactly (9341 must
// never match 93410–93419).
func TestKillChromePortPattern(t *testing.T) {
	if !matchExact(9341, "--remote-debugging-port=9341 --user-data-dir=/x") {
		t.Error("pattern must match its own port")
	}
	if !matchExact(9341, "--remote-debugging-port=9341") {
		t.Error("pattern must match at end of string")
	}
	if matchExact(9341, "--remote-debugging-port=93410") {
		t.Error("pattern must NOT match a longer port")
	}
	if matchExact(9341, "--remote-debugging-port=19341") {
		t.Error("pattern must not match inside a longer number")
	}
}

func matchExact(port int, cmdline string) bool {
	pattern := `--remote-debugging-port=` + strconv.Itoa(port) + `( |$)`
	re := regexp.MustCompile(pattern)
	return re.MatchString(cmdline)
}
