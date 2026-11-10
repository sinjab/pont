// transcript_test.go — VTT + grouped converters.
package transcript

import (
	"strings"
	"testing"
)

func TestTimeToSeconds(t *testing.T) {
	cases := map[string]float64{
		"00:00:00":     0,
		"00:01:30":     90,
		"01:02:03.500": 3723.5,
	}
	for in, want := range cases {
		if got := TimeToSeconds(in); got != want {
			t.Errorf("TimeToSeconds(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestSecondsToVtt(t *testing.T) {
	if got := SecondsToVtt(3723.5); got != "01:02:03.500" {
		t.Errorf("SecondsToVtt = %q", got)
	}
	if got := SecondsToVtt(0); got != "00:00:00.000" {
		t.Errorf("zero = %q", got)
	}
}

func sampleTranscript() []byte {
	return []byte(`{"entries":[
		{"id":1,"startOffset":"00:00:01","endOffset":"00:00:03","speakerDisplayName":"Alice","text":"hello"},
		{"id":2,"startOffset":"00:00:03","endOffset":"00:00:05","speakerDisplayName":"Alice","text":"world"},
		{"id":3,"startOffset":"00:00:05","endOffset":"00:00:08","speakerDisplayName":"Bob","text":"hi"}
	]}`)
}

func TestToVtt(t *testing.T) {
	out, err := ToVtt(sampleTranscript())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "WEBVTT\n\n") {
		t.Errorf("header: %q", out[:20])
	}
	for _, want := range []string{
		"1\n00:00:01.000 --> 00:00:03.000\n<v Alice>hello\n\n",
		"2\n00:00:03.000 --> 00:00:05.000\n<v Alice>world\n\n",
		"3\n00:00:05.000 --> 00:00:08.000\n<v Bob>hi\n\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing cue %q in %q", want, out)
		}
	}
}

func TestToGrouped(t *testing.T) {
	out, err := ToGrouped(sampleTranscript())
	if err != nil {
		t.Fatal(err)
	}
	want := "Alice: hello world\n\nBob: hi"
	if out != want {
		t.Errorf("grouped = %q, want %q", out, want)
	}
}

func TestUnknownSpeaker(t *testing.T) {
	doc := []byte(`{"entries":[{"id":1,"startOffset":"00:00:01","endOffset":"00:00:02","text":"anon"}]}`)
	vtt, err := ToVtt(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(vtt, "<v Unknown>anon") {
		t.Errorf("unknown speaker: %q", vtt)
	}
	grouped, _ := ToGrouped(doc)
	if grouped != "Unknown: anon" {
		t.Errorf("grouped unknown: %q", grouped)
	}
}

func TestFilename(t *testing.T) {
	cases := map[[2]string]string{
		{"Weekly sync.mp4", "vtt"}:     "Weekly_sync_transcript.vtt",
		{"Weekly sync.mp4", "grouped"}: "Weekly_sync_transcript_grouped.txt",
		{"Weekly sync.mp4", "json"}:    "Weekly_sync_transcript.json",
		{"", "vtt"}:                    "recording_transcript.vtt",
		// Fork-parity edge: the JS ext-strip regex eats "./etc/passwd"
		// from "../etc/passwd" leaving "." — same result here.
		{"../etc/passwd", "vtt"}: "._transcript.vtt",
	}
	for in, want := range cases {
		if got := Filename(in[0], in[1]); got != want {
			t.Errorf("Filename(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}
