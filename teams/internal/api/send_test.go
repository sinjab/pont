// send_test.go — the int64 clientmessageid law + payload building.
package api

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestRandomClientMessageIDFitsInt64: the id must fit SIGNED int64 —
// the fork's original generator overflowed for ~92% of values and the
// server answered 400 StoreInvalidInput.
func TestRandomClientMessageIDFitsInt64(t *testing.T) {
	min := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	max := new(big.Int).Sub(new(big.Int).Exp(big.NewInt(2), big.NewInt(63), nil), big.NewInt(1))
	numeric := regexp.MustCompile(`^[0-9]+$`)
	seen := map[string]bool{}
	for i := 0; i < 10000; i++ {
		v := RandomClientMessageID()
		if !numeric.MatchString(v) {
			t.Fatalf("non-numeric id %q", v)
		}
		if n, err := strconv.ParseInt(v, 10, 64); err != nil {
			t.Fatalf("id %q does not parse as int64: %v", v, err)
		} else if n > math.MaxInt64 || n < 0 {
			t.Fatalf("id %q overflows int64", v)
		}
		b := new(big.Int)
		b.SetString(v, 10)
		if b.Cmp(min) < 0 {
			t.Fatalf("id %q below 10^18", v)
		}
		if b.Cmp(max) > 0 {
			t.Fatalf("id %q above 2^63-1", v)
		}
		seen[v] = true
	}
	if len(seen) < 9900 {
		t.Errorf("too many duplicate ids (%d unique of 10000) — generator not random", len(seen))
	}
}

func TestBuildMessageBodyPlainWrapsSingleP(t *testing.T) {
	b := BuildMessageBody("line1\nline2", false, nil, nil)
	if b.Content != "<p>line1\nline2</p>" {
		t.Errorf("plain content: %q", b.Content)
	}
	if b.Messagetype != "RichText/Html" || b.Contenttype != "text" {
		t.Errorf("type fields: %+v", b)
	}
	if b.AMSReferences != nil || b.Properties != nil {
		t.Errorf("plain body must carry no amsreferences/properties: %+v", b)
	}
	// The exact plain-body key set (byte parity with the fork).
	raw, _ := json.Marshal(b)
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortStrings(keys)
	want := []string{"clientmessageid", "content", "contenttype", "messagetype"}
	if len(keys) != len(want) {
		t.Fatalf("plain body keys = %v, want %v", keys, want)
	}
	for i := range keys {
		if keys[i] != want[i] {
			t.Fatalf("plain body keys = %v, want %v", keys, want)
		}
	}
}

func TestBuildMessageBodyHTMLVerbatim(t *testing.T) {
	html := "<div><pre>a &lt;b&gt; &amp;\n  c</pre></div>"
	b := BuildMessageBody(html, true, nil, nil)
	if b.Content != html {
		t.Errorf("html must be posted VERBATIM (no wrap/escape): %q", b.Content)
	}
}

func TestBuildMessageBodyFreshIDEachCall(t *testing.T) {
	a := BuildMessageBody("x", false, nil, nil)
	b := BuildMessageBody("x", false, nil, nil)
	if a.Clientmessageid == b.Clientmessageid {
		t.Errorf("clientmessageid must be fresh per call")
	}
	if idRe := regexp.MustCompile(`^[0-9]{19}$`); !idRe.MatchString(a.Clientmessageid) {
		t.Errorf("clientmessageid shape: %q (want 19 digits in [10^18, 2^63-1))", a.Clientmessageid)
	}
}

func TestBuildMessageBodyAmsReferencesAndProperties(t *testing.T) {
	b := BuildMessageBody("x", true, AMSRefList("oid-1"), map[string]string{"cards": "[]"})
	if b.AMSReferences == nil || len(*b.AMSReferences) != 1 || (*b.AMSReferences)[0] != "oid-1" {
		t.Errorf("amsreferences: %v", b.AMSReferences)
	}
	if b.Properties["cards"] != "[]" {
		t.Errorf("properties.cards: %v", b.Properties)
	}
	// nil stays ABSENT on the wire...
	plain := BuildMessageBody("x", true, nil, nil)
	rawPlain, _ := json.Marshal(plain)
	if strings.Contains(string(rawPlain), "amsreferences") {
		t.Error("nil amsreferences must stay absent from the wire body")
	}
	// ...but a present-but-EMPTY array is PRESERVED (file-card bodies).
	empty := BuildMessageBody("x", true, AMSRefList(), nil)
	rawEmpty, _ := json.Marshal(empty)
	if !strings.Contains(string(rawEmpty), `"amsreferences":[]`) {
		t.Errorf("empty amsreferences must serialize as []: %s", rawEmpty)
	}
}

// PLAIN-PATH ESCAPING: literal markup in a plain send must render as
// text, not inject tags (a deliberate, documented divergence from the
// fork which posts plain text unescaped).
func TestBuildMessageBodyPlainEscapesHTML(t *testing.T) {
	b := BuildMessageBody(`a<b & c> "d"`, false, nil, nil)
	want := "<p>a&lt;b &amp; c&gt; &quot;d&quot;</p>"
	if b.Content != want {
		t.Errorf("plain content = %q, want %q", b.Content, want)
	}
	// HTML mode stays VERBATIM.
	h := "<div><pre>a &lt;b&gt; &amp;</pre></div>"
	if got := BuildMessageBody(h, true, nil, nil).Content; got != h {
		t.Errorf("html must stay verbatim: %q", got)
	}
	// The shared content builder is the single wrap+escape authority
	// (send AND edit dry-run/wire parity).
	if BuildMessageContent("x", false) != "<p>x</p>" {
		t.Error("BuildMessageContent plain wrap")
	}
	if BuildMessageContent("<i>x</i>", false) != "<p>&lt;i&gt;x&lt;/i&gt;</p>" {
		t.Error("BuildMessageContent plain escape")
	}
	if BuildMessageContent("<i>x</i>", true) != "<i>x</i>" {
		t.Error("BuildMessageContent html verbatim")
	}
}

func TestEscapeHTML(t *testing.T) {
	got := EscapeHTML(`He said "a < b" & c > d`)
	want := "He said &quot;a &lt; b&quot; &amp; c &gt; d"
	if got != want {
		t.Errorf("EscapeHTML = %q, want %q", got, want)
	}
	// & must be escaped FIRST so pre-existing entities stay intact.
	if EscapeHTML("a&b") != "a&amp;b" {
		t.Error("ampersand escaping broken")
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
