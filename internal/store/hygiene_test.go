package store

// Hygiene guard: the public repo must carry no real personal data. A real
// phone number once sat in a doc comment here (vcard.go) and in a test
// fixture (vcard_test.go), a real contact's full name and agency in the
// same fixture, and first names and a newsletter's handle in provenance
// comments. This scan fails if any of them comes back anywhere in the pont
// core sources or the repo's root docs.
//
// Values are stored as one-way SHA-256 digests of their normalized forms
// (digits-only for phones; whitespace-normalized and case-folded for names)
// so this public file carries no decodable form of any leaked identifier.

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// leakedPhoneHashes maps SHA-256 hex digests of normalized (digits-only)
// leaked phone numbers to a non-identifying label.
var leakedPhoneHashes = map[string]string{
	"d5a2767007f896478759c5311bf6cbe1acc4a3bea683f89b4d9f744531be5152": "leaked vCard phone",
}

// leakedPhonePrefixGuards holds prefix-only guards that cannot be expressed
// as a full-value SHA-256 hash: the +963 country-code prefix rule guards
// against any formatted number carrying that prefix, not just one exact
// number.
var leakedPhonePrefixGuards = []*regexp.Regexp{
	regexp.MustCompile(`\+963[^0-9]`),
}

// leakedNameHashes maps word count -> (SHA-256 hex digest of the
// whitespace-normalized, case-folded leaked name -> non-identifying label).
// Single-word Latin names match case-insensitively on word boundaries;
// multi-word names match across normalized whitespace.
var leakedNameHashes = map[int]map[string]string{
	1: {
		"238cf8eb75c2811d7d374a4b2662ec323846625b337ef8f096cb4d0eb6eb4ade": "first name 1",
		"d30ce5733c1ee807a3398ab27483e79ba65aaf7f4666cc3fe0c40ab3e9d3cf50": "first name 2",
		"ec548afe24e38a0380eac2f99b9ebae3e51812f304b1204afce5b2d89643f27e": "first name 3",
		"e11a7ffeb2038bdef19eb0f08b6ed8da3788064e29530f1e0f48f9fe3fb0a211": "newsletter handle",
	},
	3: {
		"4bc1576b1c7fccca1c6a42748196ee5923ac8fc4ee6b6ec4da07db0100e21554": "vCard contact name",
	},
	4: {
		"1e5ae1b6ba7e47622708008ea958c252c5b91a92074013e3f10719a26d7a58c9": "vCard agency title",
	},
}

var (
	// phoneSpanRe finds candidate phone-formatted spans (digits separated by
	// spaces, dashes, dots, or parentheses) without slicing inside a longer
	// contiguous run of digits.
	phoneSpanRe = regexp.MustCompile(`\d(?:[\d \-\.\(\)]*\d)?`)
	digitRunRe  = regexp.MustCompile(`\d+`)
	// nameTokenRe extracts Unicode letter/mark/digit word tokens (word-bounded).
	nameTokenRe = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)
)

// coreSourceRoots are the pont core package trees (the sibling modules keep
// their own hygiene scanners).
var coreSourceRoots = []string{"..", filepath.Join("..", "..", "cmd")}

// rootDocs are the repo's own documents, relative to this package.
var rootDocs = []string{"../../README.md", "../../SKILL.md", "../../CHANGELOG.md", "../../AGENTS.md", "../../CLAUDE.md"}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// lineContainsLeakedPhone checks prefix guards and every bounded digit-run
// concatenation within phone-like spans against the digits-only SHA-256 set.
func lineContainsLeakedPhone(line string, hashes map[string]string, prefixGuards []*regexp.Regexp) (string, bool) {
	for _, re := range prefixGuards {
		if re.MatchString(line) {
			return "country-code prefix guard", true
		}
	}
	for _, span := range phoneSpanRe.FindAllString(line, -1) {
		runs := digitRunRe.FindAllString(span, -1)
		for i := range runs {
			var b strings.Builder
			for j := i; j < len(runs) && j-i < 6; j++ {
				b.WriteString(runs[j])
				if b.Len() > 16 {
					break
				}
				if label, ok := hashes[sha256Hex(b.String())]; ok {
					return label, true
				}
			}
		}
	}
	return "", false
}

// lineContainsLeakedName tokenizes line into word-bounded, case-folded tokens
// and compares sliding n-grams (joined by a single space) against the
// SHA-256 hash table.
func lineContainsLeakedName(line string, hashesByWords map[int]map[string]string) (string, bool) {
	rawTokens := nameTokenRe.FindAllString(line, -1)
	if len(rawTokens) == 0 {
		return "", false
	}
	tokens := make([]string, len(rawTokens))
	for i, tok := range rawTokens {
		tokens[i] = strings.ToLower(tok)
	}
	sizes := make([]int, 0, len(hashesByWords))
	for n := range hashesByWords {
		sizes = append(sizes, n)
	}
	sort.Ints(sizes)
	for _, n := range sizes {
		if n <= 0 || len(tokens) < n {
			continue
		}
		set := hashesByWords[n]
		for i := 0; i <= len(tokens)-n; i++ {
			candidate := strings.Join(tokens[i:i+n], " ")
			if label, ok := set[sha256Hex(candidate)]; ok {
				return label, true
			}
		}
	}
	return "", false
}

// scanCoreSources calls visit(path, line) for every line of every Go file
// under coreSourceRoots (this file excepted: it carries the prefix guard).
func scanCoreSources(t *testing.T, visit func(path, line string)) {
	t.Helper()
	seen := map[string]bool{}
	for _, root := range coreSourceRoots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || seen[path] {
				return nil
			}
			if d.Name() == "hygiene_test.go" {
				return nil // carries the prefix guard regex
			}
			seen[path] = true
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(data), "\n") {
				visit(path, line)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

func scanRootDocs(t *testing.T, visit func(path, line string)) {
	t.Helper()
	for _, doc := range rootDocs {
		data, err := os.ReadFile(doc)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("read %s: %v", doc, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			visit(doc, line)
		}
	}
}

func TestNoLeakedPhoneNumberInCoreSourcesOrDocs(t *testing.T) {
	check := func(where, line string) {
		if label, ok := lineContainsLeakedPhone(line, leakedPhoneHashes, leakedPhonePrefixGuards); ok {
			t.Errorf("real phone number (%s) in %s: %s", label, where, strings.TrimSpace(line))
		}
	}
	scanCoreSources(t, check)
	scanRootDocs(t, check)
}

// TestNoLeakedNamesInCoreSourcesOrDocs catches any return of previously
// leaked personal names or handles in pont core sources or root docs.
func TestNoLeakedNamesInCoreSourcesOrDocs(t *testing.T) {
	check := func(where, line string) {
		if label, ok := lineContainsLeakedName(line, leakedNameHashes); ok {
			t.Errorf("leaked personal name (%s) in %s: %s", label, where, strings.TrimSpace(line))
		}
	}
	scanCoreSources(t, check)
	scanRootDocs(t, check)
}

// TestHygieneScannerCarriesNoReversibleEscapes guards that the public scanner
// carries one-way SHA-256 digests rather than reversible hex-escape literals.
func TestHygieneScannerCarriesNoReversibleEscapes(t *testing.T) {
	data, err := os.ReadFile("hygiene_test.go")
	if err != nil {
		t.Fatalf("read hygiene_test.go: %v", err)
	}
	if strings.Contains(string(data), `\x`+`{`) {
		t.Errorf("hygiene_test.go still carries reversible hex-escape literals instead of SHA-256 hashes")
	}
}

// TestHygieneScannerDetectsNormalizedPhoneAndNameVariants exercises the
// normalization and hash matching logic on purely synthetic test values.
func TestHygieneScannerDetectsNormalizedPhoneAndNameVariants(t *testing.T) {
	testPhones := map[string]string{
		sha256Hex("12025550199"): "synthetic phone",
	}
	for _, hit := range []string{
		"TEL:+12025550199",
		"call +1 202 555 0199 please",
		"number 1-202-555-0199",
		"item 2 1 202 555 0199 end",
		"prefix +963 000 000 000",
	} {
		if _, ok := lineContainsLeakedPhone(hit, testPhones, leakedPhonePrefixGuards); !ok {
			t.Errorf("expected phone match on %q", hit)
		}
	}
	for _, miss := range []string{
		"unrelated 912025550199000",
		"another +1 202 555 0100",
	} {
		if label, ok := lineContainsLeakedPhone(miss, testPhones, leakedPhonePrefixGuards); ok {
			t.Errorf("unexpected phone match (%s) on %q", label, miss)
		}
	}

	testNames := map[int]map[string]string{
		1: {sha256Hex(normalizeName("Zyphora")): "synthetic latin"},
		3: {sha256Hex(normalizeName("Alpha Beta Gamma")): "synthetic multiword"},
	}
	for _, hit := range []string{
		"// Zyphora sent a message",
		"// zyphora in lowercase",
		"// ZYPHORA in uppercase",
		"// zYpHoRa mixed case",
		"FN:Alpha   Beta\tGamma",
		"note (alpha beta gamma)",
	} {
		if _, ok := lineContainsLeakedName(hit, testNames); !ok {
			t.Errorf("expected name match on %q", hit)
		}
	}
	for _, miss := range []string{
		"// notzyphora is a different word",
		"// Alpha Beta Delta",
	} {
		if label, ok := lineContainsLeakedName(miss, testNames); ok {
			t.Errorf("unexpected name match (%s) on %q", label, miss)
		}
	}
}
