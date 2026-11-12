// since_test.go — the --since epoch-ms filter's pure laws.
//
// RED-FIRST receipt (live, Nov 9 + Nov 12 2026 ×2): the first pull on
// an old Teams DM ingested 39–40 HISTORICAL message ids as NEW into
// the caller's comms ledger, forcing manual per-id disposition. The
// filter must be boundary-INCLUSIVE and provably-old-only.
package format

import (
	"testing"

	"github.com/sinjab/pont/teams/internal/api"
)

func TestArrivalMillis(t *testing.T) {
	// The API's originalarrivaltime shape (7-digit fractional seconds).
	ms, ok := ArrivalMillis("2026-11-10T07:19:02.5430000Z")
	if !ok {
		t.Fatal("RFC3339 with long fraction must parse")
	}
	want := int64(1794295142543) // 2026-11-10T07:19:02.543Z in epoch ms
	if ms != want {
		t.Errorf("ArrivalMillis = %d, want %d", ms, want)
	}
	// Offset form resolves to the same instant.
	ms2, ok := ArrivalMillis("2026-11-10T11:19:02.5430000+04:00")
	if !ok || ms2 != want {
		t.Errorf("offset input: %d %v, want %d", ms2, ok, want)
	}
	if _, ok := ArrivalMillis(""); ok {
		t.Error("empty timestamp must not parse")
	}
	if _, ok := ArrivalMillis("garbage"); ok {
		t.Error("garbage must not parse")
	}
}

func TestSinceMillis(t *testing.T) {
	const boundaryMs = int64(1794295142543) // == 2026-11-10T07:19:02.543Z
	mk := func(ts string) *api.Message {
		return &api.Message{ID: "1", Messagetype: "RichText/Html", Originalarrivaltime: ts}
	}

	// BOUNDARY EQUALITY IS INCLUDED: a message exactly at the epoch passes.
	if !SinceMillis(mk("2026-11-10T07:19:02.5430000Z"), boundaryMs) {
		t.Error("a message exactly at --since must be KEPT (>=, inclusive)")
	}
	// After the epoch passes.
	if !SinceMillis(mk("2026-11-10T07:52:21.6150000Z"), boundaryMs) {
		t.Error("a message after --since must be kept")
	}
	// 1ms before the epoch drops.
	if SinceMillis(mk("2026-11-10T07:19:02.5420000Z"), boundaryMs) {
		t.Error("a message 1ms before --since must be dropped")
	}
	// Old history drops (the flood case).
	if SinceMillis(mk("2026-11-09T21:49:17.2000000Z"), boundaryMs) {
		t.Error("day-old history must be dropped")
	}
	// Absent/unparseable times are KEPT — the filter drops provably-old
	// history; it must not hide unreadable real arrivals.
	if !SinceMillis(mk(""), boundaryMs) {
		t.Error("absent originalarrivaltime must be kept (fail-open)")
	}
	if !SinceMillis(mk("not-a-time"), boundaryMs) {
		t.Error("unparseable originalarrivaltime must be kept (fail-open)")
	}
	if !SinceMillis(nil, boundaryMs) {
		t.Error("nil message must be kept (fail-open)")
	}
}
