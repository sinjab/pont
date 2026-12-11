package store

import (
	"reflect"
	"testing"
)

// TestParseVCardPhones covers the read-time phone extraction from
// stored contact-card vcards. The item-prefixed waid shape is the
// real-world WhatsApp form (a forwarded contact card from the field,
// Nov 11 2026); plain TEL entries, dedup, noise lines and malformed lines
// round out the contract. Every identity in the fixture is synthetic.
func TestParseVCardPhones(t *testing.T) {
	// 1. Real-world WhatsApp card shape: item-prefixed TEL with waid param,
	// base64 PHOTO noise, an Arabic display name and label lines — only the
	// number surfaces (the number itself is reserved for fiction, NANP
	// 555-0100; the name is an invented "synthetic subscriber, synthetic
	// data department", kept in Arabic for the non-ASCII shape).
	real := "BEGIN:VCARD\r\nVERSION:3.0\r\nN:;;;;\r\nFN:عميل تجريبي دائرة البيانات التجريبية\r\n" +
		"item1.TEL;waid=12025550100:+1 202 555 0100\r\nitem1.X-ABLabel:الجوّال\r\n" +
		"PHOTO;BASE64:/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAA==\r\nEND:VCARD"
	if got := ParseVCardPhones(real); !reflect.DeepEqual(got, []string{"+1 202 555 0100"}) {
		t.Fatalf("real-world card: got %v", got)
	}

	// 2. Plain entries, multiple, duplicate collapses in order.
	plain := "BEGIN:VCARD\nTEL;type=CELL:+1234567890\nTEL;type=HOME:+9876543210\nTEL;type=CELL:+1234567890\nEND:VCARD"
	if got := ParseVCardPhones(plain); !reflect.DeepEqual(got, []string{"+1234567890", "+9876543210"}) {
		t.Fatalf("plain multi card: got %v", got)
	}

	// 3. Case-insensitive property token (tel / ITEM2.Tel).
	mixed := "tel;type=WORK:+111\nITEM2.Tel;waid=222:+222"
	if got := ParseVCardPhones(mixed); !reflect.DeepEqual(got, []string{"+111", "+222"}) {
		t.Fatalf("case-insensitive tokens: got %v", got)
	}

	// 4. No TEL at all (numbers-less card) yields nil.
	none := "BEGIN:VCARD\nVERSION:3.0\nFN:Someone\nEND:VCARD"
	if got := ParseVCardPhones(none); got != nil {
		t.Fatalf("no-TEL card yielded %v", got)
	}

	// 5. Empty and malformed (TEL without a value colon) yield nil.
	if got := ParseVCardPhones(""); got != nil {
		t.Fatalf("empty yielded %v", got)
	}
	if got := ParseVCardPhones("TEL;type=CELL"); got != nil {
		t.Fatalf("malformed yielded %v", got)
	}
}
