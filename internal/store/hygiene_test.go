package store

// Hygiene guard: the public repo must carry no real personal data. A real
// phone number once sat in a doc comment here (vcard.go) and in a test
// fixture (vcard_test.go), a real contact's full name and agency in the
// same fixture, and first names and a newsletter's handle in provenance
// comments. This scan fails if any of them comes back anywhere in the pont
// core sources (the names also in the repo's root docs).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// leakedPhoneForms are the digit run, the spaced display form and the
// country-code prefix of the number that was leaked. Digit runs are bounded
// so a longer, unrelated fixture number never trips the scan.
var leakedPhoneForms = []string{
	`(?:^|[^\x{30}-\x{39}])\x{39}\x{36}\x{33}\x{39}\x{38}\x{32}\x{36}\x{35}\x{30}\x{35}\x{37}\x{39}(?:[^\x{30}-\x{39}]|$)`,
	`(?:^|[^\x{30}-\x{39}])\x{39}\x{36}\x{33} \x{39}\x{38}\x{32} \x{36}\x{35}\x{30} \x{35}\x{37}\x{39}(?:[^\x{30}-\x{39}]|$)`,
	`\+\x{39}\x{36}\x{33}[^\x{30}-\x{39}]`,
}

// leakedNameForms are the personal names that once sat in these sources:
// the name a forwarded contact card carried and the agency it was saved
// with, first names in provenance comments, and the handle of a
// newsletter a client sends notes from. Each is written as code-point
// escapes (\x{...}, which regexp decodes) ON PURPOSE — this file is
// public too, and a scanner must not republish what it scans for: a
// search for one of these names must not hit this repo. To audit a
// pattern, decode it (`python3 -c 'print("\u0645")'` style). The Latin
// forms are word-bounded, so a longer word that merely contains one is
// not a hit; the Arabic forms are multi-word runs and match exactly.
var leakedNameForms = []string{
	// the contact's name as the vCard carried it: initial, kunya, given name
	`\x{0645} \x{0623}\x{0628}\x{0648} \x{0645}\x{062d}\x{0645}\x{0648}\x{062f}`,
	// ...and the agency title it was saved with
	`\x{0647}\x{064a}\x{0626}\x{0629} \x{0627}\x{0644}\x{062a}\x{0642}\x{0627}\x{0646}\x{0629} \x{0648}\x{0623}\x{0645}\x{0646} \x{0627}\x{0644}\x{0645}\x{0639}\x{0644}\x{0648}\x{0645}\x{0627}\x{062a}`,
	// first names in provenance comments
	`\b\x{46}\x{65}\x{72}\x{61}\x{73}\b`,
	`\b\x{48}\x{61}\x{79}\x{74}\x{68}\x{61}\x{6d}\b`,
	`\b\x{42}\x{61}\x{73}\x{65}\x{6d}\b`,
	// a newsletter's handle
	`(?i)\b\x{61}\x{6c}\x{73}\x{73}\x{65}\x{68}\x{61}\x{66}\x{69}\b`,
}

// coreSourceRoots are the pont core package trees (the sibling modules keep
// their own hygiene scanners).
var coreSourceRoots = []string{"..", filepath.Join("..", "..", "cmd")}

// rootDocs are the repo's own documents, relative to this package.
var rootDocs = []string{"../../README.md", "../../SKILL.md", "../../CHANGELOG.md", "../../AGENTS.md", "../../CLAUDE.md"}

// scanCoreSources calls visit(path, line) for every line of every Go file
// under coreSourceRoots (this file excepted: it carries the patterns it
// scans for).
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
				return nil // the scanner carries the patterns it scans for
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

func TestNoLeakedPhoneNumberInCoreSources(t *testing.T) {
	patterns := make([]*regexp.Regexp, 0, len(leakedPhoneForms))
	for _, form := range leakedPhoneForms {
		patterns = append(patterns, regexp.MustCompile(form))
	}
	scanCoreSources(t, func(path, line string) {
		for _, re := range patterns {
			if re.MatchString(line) {
				t.Errorf("real phone number in %s: %s", path, strings.TrimSpace(line))
			}
		}
	})
}

// TestNoLeakedNamesInCoreSourcesOrDocs would have caught the names this
// guard was extended for: the contact's name and agency in the vCard
// fixture, and the first names and handle in comments — in code and in
// the repo's docs alike.
func TestNoLeakedNamesInCoreSourcesOrDocs(t *testing.T) {
	patterns := make([]*regexp.Regexp, 0, len(leakedNameForms))
	for _, form := range leakedNameForms {
		patterns = append(patterns, regexp.MustCompile(form))
	}
	hit := func(where, line string) {
		for i, re := range patterns {
			if re.MatchString(line) {
				// The offending line is printed, never the pattern: the
				// names must not appear in this file's own source.
				t.Errorf("leaked personal name (pattern %d) in %s: %s", i, where, strings.TrimSpace(line))
			}
		}
	}
	scanCoreSources(t, func(path, line string) { hit(path, line) })
	for _, doc := range rootDocs {
		data, err := os.ReadFile(doc)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("read %s: %v", doc, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			hit(doc, line)
		}
	}
}
