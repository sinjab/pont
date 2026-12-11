package store

// Hygiene guard: the public repo must carry no real personal data. A real
// phone number once sat in a doc comment here (vcard.go) and in a test
// fixture (vcard_test.go); this scan fails if it — or its spaced display
// form — comes back anywhere in the pont core sources.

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
	`(?:^|[^0-9])963982650579(?:[^0-9]|$)`,
	`(?:^|[^0-9])963 982 650 579(?:[^0-9]|$)`,
	`\+963[^0-9]`,
}

// coreSourceRoots are the pont core package trees (the sibling modules keep
// their own hygiene scanners).
var coreSourceRoots = []string{"..", filepath.Join("..", "..", "cmd")}

func TestNoLeakedPhoneNumberInCoreSources(t *testing.T) {
	patterns := make([]*regexp.Regexp, 0, len(leakedPhoneForms))
	for _, form := range leakedPhoneForms {
		patterns = append(patterns, regexp.MustCompile(form))
	}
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
				for _, re := range patterns {
					if re.MatchString(line) {
						t.Errorf("real phone number in %s: %s", path, strings.TrimSpace(line))
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}
