package store

import "strings"

// ParseVCardPhones extracts the dialable phone numbers from a raw
// vCard payload (contact-card message). Real-world WhatsApp cards
// label entries as `item1.TEL;waid=12025550100:+1 202 555 0100`; plain
// `TEL;type=CELL:+1234` also occurs. Values ride after the LAST
// colon (a waid= param carries digits but never a colon), spacing is
// preserved verbatim, duplicates collapse in first-seen order. The
// base64 PHOTO line and every non-TEL property are ignored.
//
// Motivation (Nov 11 2026): a forwarded director's card showed only
// "👤 name" in every CLI projection while its number sat unread in
// the vcard column — the phones field makes a shared number visible
// at read time, legacy rows included (no migration: read-time parse).
func ParseVCardPhones(vcard string) []string {
	var phones []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(vcard, "\n") {
		line = strings.TrimRight(line, "\r")
		head := line
		if i := strings.IndexAny(head, ":;"); i >= 0 {
			head = head[:i]
		}
		// Property token may carry a group prefix (item1.TEL);
		// match the trailing segment case-insensitively.
		if dot := strings.LastIndex(head, "."); dot >= 0 {
			head = head[dot+1:]
		}
		if !strings.EqualFold(head, "TEL") {
			continue
		}
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue // malformed entry without a value colon
		}
		value := line[i+1:]
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		phones = append(phones, value)
	}
	return phones
}
