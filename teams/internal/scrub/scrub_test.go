// scrub_test.go — the permanent PII/secret scanner for teams/.
//
// RED-FIRST: this test was added and run BEFORE any scrubbing, failed
// on the real values the reviews flagged, and stays in the tree as a
// regression gate — future fixtures/values cannot leak back in.
//
// It walks every text file under teams/ (this package excluded — the
// detection patterns themselves live here) and fails on:
//
//	(a) the known real values: tenant/orgid/thread fragments, any
//	    *@plana.tech address, the flagged personal names (any case),
//	    the flagged internal hostnames;
//	(b) any base64 run >= 40 chars whose DECODED text matches (a) or
//	    contains Arabic together with latin URL shapes (embedded
//	    payloads like <Swift b64="…"> cards);
//	(c) any GUID that is not an obviously-synthetic one (every
//	    hyphen-separated group must be a single repeated character —
//	    the 11111111-…, aaaaaaaa-…, bbbbbbbb-…, …99999999-… families).
package scrub

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// scannedExtensions: text file types in this module.
var scannedExtensions = map[string]bool{
	".go": true, ".json": true, ".md": true, ".mod": true, ".sum": true,
	".txt": true, ".html": true,
}

// realValues are the (a) patterns — real identifiers/PII that must
// never appear in this tree. Kept as regexes; case-insensitive where
// noted.
var realValues = []*regexp.Regexp{
	regexp.MustCompile(`21d167ba`),
	regexp.MustCompile(`4efa6c0d`),
	regexp.MustCompile(`b5bb788f`),
	regexp.MustCompile(`bccde9b13f`),
	regexp.MustCompile(`63d43783`),
	regexp.MustCompile(`(?i)[a-z0-9._%+-]+@plana\.tech`),
	regexp.MustCompile(`(?i)wannous`),
	regexp.MustCompile(`(?i)flihan`),
	regexp.MustCompile(`(?i)senjab`),
	regexp.MustCompile(`(?i)khaldoun`),
	regexp.MustCompile(`(?i)\beyas\b`),
	regexp.MustCompile(`(?i)\bzaid\b`),
	regexp.MustCompile(`(?i)\bosama\b`),
	regexp.MustCompile(`(?i)dev\.azure\.com/planaagency`),
	regexp.MustCompile(`(?i)nulyne\.io`),
}

var (
	guidRe   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	base64Re = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)
	urlRe    = regexp.MustCompile(`https?://[A-Za-z0-9.-]+`)
)

func isHexDigit(c byte) bool {
	return (c >= '1' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func containsRealValue(s string) (string, bool) {
	for _, re := range realValues {
		if re.MatchString(s) {
			return re.String(), true
		}
	}
	return "", false
}

func hasArabic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Arabic, r) {
			return true
		}
	}
	return false
}

// syntheticGUID: every group is one repeated hex character (the
// aaaaaaaa-1111-2222-… / 11111111-2222-… families).
func syntheticGUID(guid string) bool {
	for _, group := range strings.Split(guid, "-") {
		if group == "" {
			return false
		}
		first := group[0]
		if first != '0' && !isHexDigit(first) {
			return false
		}
		for i := 1; i < len(group); i++ {
			if group[i] != first {
				return false
			}
		}
	}
	return true
}

func TestNoRealPIIOrSecrets(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var offending []string
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			// Skip this package (the patterns live here) and dev state.
			switch info.Name() {
			case "scrub", "dev-state":
				return filepath.SkipDir
			}
			return nil
		}
		if !scannedExtensions[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(raw)
		rel, _ := filepath.Rel(root, path)

		// (a) literal real values.
		if pat, hit := containsRealValue(text); hit {
			offending = append(offending, fmt.Sprintf("%s: matches real-value pattern %s", rel, pat))
		}

		// (b) base64 payloads decoding to flagged content or
		// Arabic+latin-URL shapes.
		for _, run := range base64Re.FindAllString(text, -1) {
			decoded, ok := decodeB64(run)
			if !ok {
				continue
			}
			if pat, hit := containsRealValue(decoded); hit {
				offending = append(offending,
					fmt.Sprintf("%s: base64 payload (len %d) decodes to real value %s", rel, len(run), pat))
			}
			if hasArabic(decoded) && urlRe.MatchString(decoded) {
				offending = append(offending,
					fmt.Sprintf("%s: base64 payload (len %d) decodes to Arabic + latin-URL content", rel, len(run)))
			}
		}

		// (c) non-synthetic GUIDs.
		for _, guid := range guidRe.FindAllString(text, -1) {
			if !syntheticGUID(guid) {
				offending = append(offending,
					fmt.Sprintf("%s: non-synthetic GUID %s (use single-char-repeat groups)", rel, guid))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offending) > 0 {
		t.Errorf("PII/secret scan found %d violation(s):\n  %s",
			len(offending), strings.Join(offending, "\n  "))
	}
}

func decodeB64(s string) (string, bool) {
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(decoded), true
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return string(decoded), true
	}
	if decoded, err := base64.URLEncoding.DecodeString(s); err == nil {
		return string(decoded), true
	}
	if decoded, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return string(decoded), true
	}
	return "", false
}
