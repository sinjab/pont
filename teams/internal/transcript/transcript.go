// Package transcript converts MS Stream transcript JSON to WebVTT and
// grouped text (pure functions — port of the fork's converters).
package transcript

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Entry is one transcript row.
type Entry struct {
	ID                 interface{} `json:"id"`
	StartOffset        string      `json:"startOffset"`
	EndOffset          string      `json:"endOffset"`
	SpeakerDisplayName string      `json:"speakerDisplayName"`
	Text               string      `json:"text"`
}

// Parse decodes the Stream transcript document.
func Parse(jsonText []byte) ([]Entry, error) {
	var data struct {
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(jsonText, &data); err != nil {
		return nil, err
	}
	return data.Entries, nil
}

// TimeToSeconds converts "HH:MM:SS(.fff)" to seconds (ms-rounded).
func TimeToSeconds(t string) float64 {
	parts := strings.Split(t, ":")
	if len(parts) != 3 {
		return 0
	}
	h, _ := strconv.ParseFloat(parts[0], 64)
	m, _ := strconv.ParseFloat(parts[1], 64)
	s, _ := strconv.ParseFloat(parts[2], 64)
	return float64(int64((h*3600+m*60+s)*1000+0.5)) / 1000
}

// SecondsToVtt renders the WebVTT cue timestamp "HH:MM:SS.fff".
func SecondsToVtt(seconds float64) string {
	h := int(seconds) / 3600
	m := (int(seconds) % 3600) / 60
	s := seconds - float64(h)*3600 - float64(m)*60
	return fmt.Sprintf("%02d:%02d:%06.3f", h, m, s)
}

// ToVtt converts to WebVTT with <v Speaker> voice tags.
func ToVtt(jsonText []byte) (string, error) {
	entries, err := Parse(jsonText)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i, e := range entries {
		start := SecondsToVtt(TimeToSeconds(orDefault(e.StartOffset, "00:00:00")))
		end := SecondsToVtt(TimeToSeconds(orDefault(e.EndOffset, "00:00:00")))
		speaker := e.SpeakerDisplayName
		if speaker == "" {
			speaker = "Unknown"
		}
		id := e.ID
		if id == nil {
			id = i + 1
		}
		fmt.Fprintf(&b, "%v\n", id)
		fmt.Fprintf(&b, "%s --> %s\n", start, end)
		fmt.Fprintf(&b, "<v %s>%s\n\n", speaker, e.Text)
	}
	return b.String(), nil
}

// ToGrouped merges consecutive same-speaker lines into paragraphs.
func ToGrouped(jsonText []byte) (string, error) {
	entries, err := Parse(jsonText)
	if err != nil {
		return "", err
	}
	var grouped []string
	var currentSpeaker string
	var buffer string
	flush := func() {
		if buffer != "" && currentSpeaker != "" {
			grouped = append(grouped, currentSpeaker+": "+strings.TrimSpace(buffer))
		}
	}
	for _, e := range entries {
		speaker := e.SpeakerDisplayName
		if speaker == "" {
			speaker = "Unknown"
		}
		if speaker != currentSpeaker {
			flush()
			currentSpeaker = speaker
			buffer = e.Text
		} else {
			buffer += " " + e.Text
		}
	}
	flush()
	return strings.Join(grouped, "\n\n"), nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Filename builds a safe default output name for a transcript.
func Filename(name, format string) string {
	base := name
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	var sb strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			sb.WriteRune(r)
		default:
			sb.WriteRune('_')
		}
	}
	base = strings.Trim(sb.String(), "_")
	if base == "" {
		base = "recording"
	}
	suffix := "_transcript"
	if format == "grouped" {
		suffix = "_transcript_grouped"
	}
	ext := ".txt"
	switch format {
	case "json":
		ext = ".json"
	case "vtt":
		ext = ".vtt"
	}
	return base + suffix + ext
}
