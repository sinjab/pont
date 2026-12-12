package whatsapp

// `whois` against the real store, offline by default. Online calls are
// seams on the Client (nil in production -> the real whatsmeow call);
// forbidOnline fails a test that reaches them without --online.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	waVnameCert "go.mau.fi/whatsmeow/proto/waVnameCert"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/sinjab/pont/internal/store"
)

func forbidOnline(t *testing.T, c *Client) {
	t.Helper()
	boom := func(name string) error {
		t.Errorf("whois reached the network layer (%s) without --online", name)
		return errors.New("offline")
	}
	c.isOnWhatsAppFn = func(context.Context, []string) ([]types.IsOnWhatsAppResponse, error) {
		return nil, boom("IsOnWhatsApp")
	}
	c.getUserInfoFn = func(context.Context, []types.JID) (map[types.JID]types.UserInfo, error) {
		return nil, boom("GetUserInfo")
	}
	c.getBusinessProfileFn = func(context.Context, types.JID) (*types.BusinessProfile, error) {
		return nil, boom("GetBusinessProfile")
	}
	c.getProfilePictureFn = func(context.Context, types.JID, bool) (*types.ProfilePictureInfo, error) {
		return nil, boom("GetProfilePictureInfo")
	}
	c.downloadFn = func(context.Context, string) ([]byte, error) { return nil, boom("avatar download") }
}

func whoisOK(t *testing.T, c *Client, query string, opts WhoIsOptions) *WhoIsResult {
	t.Helper()
	res, err := c.WhoIs(ctx(), query, opts)
	if err != nil || res == nil {
		t.Fatalf("WhoIs(%q, %+v): res=%v err=%v", query, opts, res, err)
	}
	return res
}

func TestWhoIsOfflineReportsPairSourceNameAndTraffic(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
	c.handleMessage(liveMessage("W-G1", idGroup, idPeerLIDJID, "in group", func(m *events.Message) {
		m.Info.SenderAlt = idPeerJID
		m.Info.PushName = "Peer Push"
	}))
	c.handleMessage(liveMessage("W-D1", idPeerLIDJID, idPeerLIDJID, "dm", func(m *events.Message) { m.Info.SenderAlt = idPeerJID }))

	res := whoisOK(t, c, idPeerLIDJID.String(), WhoIsOptions{})
	if res.Query != idPeerLIDJID.String() || res.JID != idPeerJID.String() || res.LID != idPeerLIDJID.String() || res.PhoneNumber != idPeerUser || res.PNUnmapped {
		t.Fatalf("identity: %+v", res)
	}
	if res.Pair == nil || *res.Pair != (store.LIDPair{LID: idPeerLIDJID.String(), Phone: idPeerJID.String(), Source: store.LIDSourceMessageAlt}) {
		t.Fatalf("pair = %+v, want the message_alt pair", res.Pair)
	}
	if res.Name != "Fixture Peer" || res.NameSource != NameSourceContact || res.FullName != "Fixture Peer" || res.FirstName != "Peer" || res.PushName != "Peer Push" {
		t.Fatalf("names: name=%q source=%q full=%q first=%q push=%q", res.Name, res.NameSource, res.FullName, res.FirstName, res.PushName)
	}
	if res.MessageCount != 2 || len(res.SharedGroups) != 1 || res.SharedGroups[0] != idGroupJID || res.LastMessageTime == nil || len(res.Conflicts) != 0 {
		t.Fatalf("traffic: count=%d groups=%v last=%v conflicts=%+v", res.MessageCount, res.SharedGroups, res.LastMessageTime, res.Conflicts)
	}
	twin := whoisOK(t, c, idPeerJID.String(), WhoIsOptions{})
	if twin.JID != res.JID || twin.LID != res.LID || twin.PhoneNumber != res.PhoneNumber || twin.Name != res.Name || twin.MessageCount != res.MessageCount {
		t.Fatalf("phone-side report differs: %+v", twin)
	}
}

func TestWhoIsOfflineUnmappedLIDNeverInventsAPhone(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	sessionPushName(t, c, idOtherLIDJID, "Solo Push")
	c.handleMessage(liveMessage("W-S1", idOtherLIDJID, idOtherLIDJID, "anon", nil))

	res := whoisOK(t, c, idOtherLIDJID.String(), WhoIsOptions{})
	if res.JID != idOtherLIDJID.String() || res.LID != idOtherLIDJID.String() || res.PhoneNumber != "" || !res.PNUnmapped || res.Pair != nil ||
		res.Name != "Solo Push" || res.NameSource != NameSourcePush || res.MessageCount != 1 {
		t.Fatalf("unmapped LID: %+v", res)
	}
	blob, _ := json.Marshal(res)
	if strings.Contains(string(blob), "@s.whatsapp.net") {
		t.Fatalf("an unmapped LID produced a phone address: %s", blob)
	}
}

func TestWhoIsOfflineFlagsConflictingPairs(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	if err := c.Store.StoreLIDPair(idPeerLIDUser, idPeerUser, "", store.LIDSourceMessageAlt); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.StoreLIDPair("987600000999", idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatal(err)
	}
	// The session map — what the client routes by — disagrees with pont's
	// row about this LID's phone: it wins, and both pont claims surface.
	sessionLIDMapping(t, c, idPeerLIDJID, idOtherJID)

	res := whoisOK(t, c, idPeerLIDJID.String(), WhoIsOptions{})
	if res.PhoneNumber != idOtherUser {
		t.Fatalf("phone = %q, want the session map's %q", res.PhoneNumber, idOtherUser)
	}
	if res.Pair == nil || res.Pair.Source != PairSourceSessionMap || res.Pair.Phone != idOtherJID.String() {
		t.Fatalf("pair = %+v, want the session map's pair with its source", res.Pair)
	}
	want := map[string]store.LIDPair{
		idPeerLIDJID.String() + "|" + idPeerJID.String(): {LID: idPeerLIDJID.String(), Phone: idPeerJID.String(), Source: store.LIDSourceMessageAlt},
		"987600000999@lid|" + idPeerJID.String():         {LID: "987600000999@lid", Phone: idPeerJID.String(), Source: store.LIDSourceGroupInfo},
	}
	if len(res.Conflicts) != len(want) {
		t.Fatalf("conflicts = %+v, want %v", res.Conflicts, want)
	}
	for _, conflict := range res.Conflicts {
		if w, ok := want[conflict.LID+"|"+conflict.Phone]; !ok || conflict != w {
			t.Errorf("conflict %+v is not one of %v", conflict, want)
		}
	}
}

func TestWhoIsOfflineContestedPhoneReportsAllClaims(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	// Two distinct LIDs claim idPeerUser in lid_mappings, with the session map
	// silent. A third row shares the first LID under its full-JID key with a
	// different source so the conflict sort must tie-break on Source too.
	if err := c.Store.StoreLIDPair(idPeerLIDUser, idPeerUser, "", store.LIDSourceMessageAlt); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.StoreLIDPair(idPeerLIDJID.String(), idPeerUser, "", store.LIDSourceGroupInfo); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.StoreLIDPair(idOtherLID, idPeerUser, "", store.LIDSourceHistorySync); err != nil {
		t.Fatal(err)
	}

	want := []store.LIDPair{
		{LID: idPeerLIDJID.String(), Phone: idPeerJID.String(), Source: store.LIDSourceGroupInfo},
		{LID: idPeerLIDJID.String(), Phone: idPeerJID.String(), Source: store.LIDSourceMessageAlt},
		{LID: idOtherLIDJID.String(), Phone: idPeerJID.String(), Source: store.LIDSourceHistorySync},
	}
	// Run several times so map-iteration randomness would catch a missing
	// Source tie-breaker.
	for i := 0; i < 10; i++ {
		res := whoisOK(t, c, "+"+idPeerUser, WhoIsOptions{})
		if res.Pair != nil || res.LID != "" {
			t.Fatalf("run %d: contested phone must not resolve a pair: pair=%+v lid=%q", i, res.Pair, res.LID)
		}
		if !reflect.DeepEqual(res.Conflicts, want) {
			t.Fatalf("run %d: conflicts = %+v, want %+v", i, res.Conflicts, want)
		}
	}
}

func TestWhoIsOnlineUnregisteredDoesNotRecordPairOrVerifiedName(t *testing.T) {
	c := newSessionClient(t)
	c.isOnWhatsAppFn = func(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
		return []types.IsOnWhatsAppResponse{{
			Query:        phones[0],
			JID:          idPeerLIDJID,
			PhoneNumber:  idPeerJID,
			IsIn:         false,
			VerifiedName: verifiedName("Phantom Business"),
		}}, nil
	}
	c.getUserInfoFn = func(context.Context, []types.JID) (map[types.JID]types.UserInfo, error) {
		t.Error("GetUserInfo must not be called for an unregistered number")
		return nil, nil
	}

	res := whoisOK(t, c, "+"+idPeerUser, WhoIsOptions{Online: true})
	if res.OnWhatsApp == nil || *res.OnWhatsApp {
		t.Fatalf("on_whatsapp = %v, want false", res.OnWhatsApp)
	}
	if res.VerifiedName != "" {
		t.Fatalf("unregistered number set verified_name = %q, want empty", res.VerifiedName)
	}
	if _, found := lidPairPhone(t, c, idPeerLIDUser); found {
		t.Fatalf("unregistered number wrote a LID pair into lid_mappings")
	}
	if alt := whatsAppAlt(t, c, idPeerLIDJID); alt != "" {
		t.Fatalf("unregistered number wrote %q into the session LID map", alt)
	}
}

func TestWhoIsOnlineRefreshesIdentityAfterIsOnWhatsAppLearnsLID(t *testing.T) {
	c := newSessionClient(t)
	var askedJIDs []types.JID
	c.isOnWhatsAppFn = func(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
		return []types.IsOnWhatsAppResponse{{
			Query:       phones[0],
			JID:         idPeerLIDJID,
			PhoneNumber: idPeerJID,
			IsIn:        true,
		}}, nil
	}
	c.getUserInfoFn = func(_ context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error) {
		askedJIDs = jids
		return map[types.JID]types.UserInfo{
			idPeerLIDJID: {Status: "lid-only status", PictureID: "pic-lid"},
		}, nil
	}

	res := whoisOK(t, c, "+"+idPeerUser, WhoIsOptions{Online: true})
	wantJIDs := []types.JID{idPeerJID, idPeerLIDJID}
	if !reflect.DeepEqual(askedJIDs, wantJIDs) {
		t.Fatalf("GetUserInfo asked for %v, want %v (refreshed after IsOnWhatsApp learned the LID)", askedJIDs, wantJIDs)
	}
	if res.Status != "lid-only status" || res.PictureID != "pic-lid" {
		t.Fatalf("status/picture = %q/%q, want lid-only status/pic-lid", res.Status, res.PictureID)
	}
}

func TestWhoIsTrafficNeverCrossesPhoneAndSameDigitLID(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	// An unrelated LID has the exact same digits as idPeerUser (12025550102).
	sameDigitLID := types.NewJID(idPeerUser, types.HiddenUserServer)
	c.handleMessage(liveMessage("W-COL-L1", idGroup, sameDigitLID, "stranger lid in group", nil))
	c.handleMessage(liveMessage("W-COL-L2", sameDigitLID, sameDigitLID, "stranger lid dm", nil))

	phoneRes := whoisOK(t, c, "+"+idPeerUser, WhoIsOptions{})
	if phoneRes.MessageCount != 0 || phoneRes.LastMessageTime != nil || len(phoneRes.SharedGroups) != 0 {
		t.Fatalf("phone whois counted unrelated same-digit LID traffic: count=%d last=%v groups=%v",
			phoneRes.MessageCount, phoneRes.LastMessageTime, phoneRes.SharedGroups)
	}

	lidRes := whoisOK(t, c, sameDigitLID.String(), WhoIsOptions{})
	if lidRes.MessageCount != 2 || lidRes.LastMessageTime == nil || !reflect.DeepEqual(lidRes.SharedGroups, []string{idGroupJID}) {
		t.Fatalf("lid whois lost its own traffic: count=%d last=%v groups=%v",
			lidRes.MessageCount, lidRes.LastMessageTime, lidRes.SharedGroups)
	}
}

func TestWhoIsRejectsGroupsAndNonAddresses(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	for query, want := range map[string]string{
		idGroupJID: "groups", "alice": "phone number", "alice@s.whatsapp.net": "phone number", "": "phone number",
		"123": "phone number", "12025550102abc": "phone number", "12025550102@hosted": "server",
	} {
		if _, err := c.WhoIs(ctx(), query, WhoIsOptions{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("WhoIs(%q) error = %v, want it to mention %q", query, err, want)
		}
	}
}

func TestWhoIsOfflineUnknownNumberIsAnHonestEmptyReport(t *testing.T) {
	c := newSessionClient(t)
	forbidOnline(t, c)
	res := whoisOK(t, c, "+12025550199", WhoIsOptions{})
	if res.JID != "12025550199@s.whatsapp.net" || res.PhoneNumber != "12025550199" || res.LID != "" || res.Name != "" ||
		res.Pair != nil || res.PNUnmapped || res.MessageCount != 0 || len(res.SharedGroups) != 0 {
		t.Fatalf("unknown number report = %+v", res)
	}
}

// ---- online (seams armed; still no network) ----

func verifiedName(name string) *types.VerifiedName {
	return &types.VerifiedName{Details: &waVnameCert.VerifiedNameCertificate_Details{VerifiedName: protoString(name)}}
}

func registered(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	return []types.IsOnWhatsAppResponse{{Query: phones[0], JID: idPeerJID, PhoneNumber: idPeerJID, IsIn: true}}, nil
}

func noProfile(context.Context, []types.JID) (map[types.JID]types.UserInfo, error) {
	return map[types.JID]types.UserInfo{}, nil
}

func TestWhoIsOnlineAddsRegistrationAndProfile(t *testing.T) {
	c := newSessionClient(t)
	sessionContactName(t, c, idPeerJID, "Fixture Peer", "Peer")
	var askedPhones []string
	var askedJIDs []types.JID
	var askedBusiness types.JID
	secondDevice := types.NewADJID(idPeerUser, 0, 12)
	c.isOnWhatsAppFn = func(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
		askedPhones = phones
		return []types.IsOnWhatsAppResponse{{Query: phones[0], JID: idPeerLIDJID, PhoneNumber: idPeerJID, IsIn: true, VerifiedName: verifiedName("Peer Shop")}}, nil
	}
	c.getUserInfoFn = func(_ context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error) {
		askedJIDs = jids
		return map[types.JID]types.UserInfo{idPeerJID: {Status: "open most days", PictureID: "pic-1", Devices: []types.JID{idPeerJID, secondDevice}, LID: idPeerLIDJID, VerifiedName: verifiedName("NOT THIS")}}, nil
	}
	c.getBusinessProfileFn = func(_ context.Context, jid types.JID) (*types.BusinessProfile, error) {
		askedBusiness = jid
		return &types.BusinessProfile{JID: jid}, nil
	}
	c.getProfilePictureFn = func(context.Context, types.JID, bool) (*types.ProfilePictureInfo, error) {
		t.Error("no --save-avatar: the picture must not be queried")
		return nil, nil
	}

	res := whoisOK(t, c, "+"+idPeerUser, WhoIsOptions{Online: true})
	if len(askedPhones) != 1 || askedPhones[0] != "+"+idPeerUser || !reflect.DeepEqual(askedJIDs, []types.JID{idPeerJID, idPeerLIDJID}) {
		t.Fatalf("asked phones=%v jids=%v", askedPhones, askedJIDs)
	}
	if res.OnWhatsApp == nil || !*res.OnWhatsApp || res.VerifiedName != "Peer Shop" {
		t.Fatalf("registration: on=%v verified=%q (never GetUserInfo's)", res.OnWhatsApp, res.VerifiedName)
	}
	if res.Status != "open most days" || res.PictureID != "pic-1" || res.LID != idPeerLIDJID.String() {
		t.Fatalf("profile: %+v", res)
	}
	// devices is a sorted set: the phone address's own entry and the second
	// device, in JID order whatever order the answers came in.
	wantDevices := []string{idPeerJID.String(), secondDevice.String()}
	sort.Strings(wantDevices)
	if !reflect.DeepEqual(res.Devices, wantDevices) {
		t.Fatalf("devices = %v, want the sorted set %v", res.Devices, wantDevices)
	}
	// A verified name means a business account: its profile is fetched.
	if askedBusiness != idPeerJID || res.Business == nil {
		t.Fatalf("verified business: asked=%s business=%+v", askedBusiness, res.Business)
	}
	// The registration answer is identity evidence, recorded with its source.
	if phone, found := lidPairPhone(t, c, idPeerLIDUser); !found || phone != idPeerUser || lidPairSource(t, c, idPeerLIDUser) != store.LIDSourceIsOnWhatsApp {
		t.Fatalf("registration pair: phone=%q found=%v source=%q", phone, found, lidPairSource(t, c, idPeerLIDUser))
	}
	if alt := whatsAppAlt(t, c, idPeerLIDJID); alt != idPeerJID.String() {
		t.Fatalf("session map after whois: alt = %q", alt)
	}

	// A plain contact — no business name, no verified name — never triggers it.
	plain := newSessionClient(t)
	forbidOnline(t, plain)
	sessionContactName(t, plain, idPeerJID, "Fixture Peer", "Peer")
	plain.isOnWhatsAppFn, plain.getUserInfoFn = registered, noProfile
	if res := whoisOK(t, plain, idPeerJID.String(), WhoIsOptions{Online: true}); res.Business != nil || res.VerifiedName != "" {
		t.Fatalf("plain contact: %+v", res)
	}
}

func TestWhoIsOnlineFetchesTheBusinessProfile(t *testing.T) {
	c := newSessionClient(t)
	sessionBusinessName(t, c, idPeerJID, "Peer Shop")
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
	c.isOnWhatsAppFn, c.getUserInfoFn = registered, noProfile
	var asked types.JID
	c.getBusinessProfileFn = func(_ context.Context, jid types.JID) (*types.BusinessProfile, error) {
		asked = jid
		return &types.BusinessProfile{JID: jid, Address: "1 Main St", Email: "hi@example.invalid", Categories: []types.Category{{ID: "1", Name: "Shop"}}, BusinessHoursTimeZone: "UTC"}, nil
	}
	res := whoisOK(t, c, idPeerLIDJID.String(), WhoIsOptions{Online: true})
	if asked != idPeerJID || res.Business == nil || res.Business.Address != "1 Main St" || res.Business.Email != "hi@example.invalid" ||
		len(res.Business.Categories) != 1 || res.Business.Categories[0] != "Shop" || res.Business.TimeZone != "UTC" {
		t.Fatalf("business: asked=%s %+v", asked, res.Business)
	}
}

func TestWhoIsOnlineSavesTheAvatar(t *testing.T) {
	c := newSessionClient(t)
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
	c.isOnWhatsAppFn, c.getUserInfoFn = registered, noProfile
	var askedPicture types.JID
	c.getProfilePictureFn = func(_ context.Context, jid types.JID, preview bool) (*types.ProfilePictureInfo, error) {
		if preview {
			t.Error("the full picture must be requested, not the preview")
		}
		askedPicture = jid
		return &types.ProfilePictureInfo{ID: "pic-1", URL: "https://mmg.example/avatar", Type: "image"}, nil
	}
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	var askedURL string
	c.downloadFn = func(_ context.Context, url string) ([]byte, error) { askedURL = url; return jpeg, nil }

	dir := filepath.Join(t.TempDir(), "avatars")
	res := whoisOK(t, c, idPeerLIDJID.String(), WhoIsOptions{Online: true, SaveAvatarDir: dir})
	wantPath := filepath.Join(dir, idPeerUser+".jpg")
	if askedPicture != idPeerJID || askedURL != "https://mmg.example/avatar" || res.AvatarPath != wantPath {
		t.Fatalf("avatar: picture of %s from %q -> %q", askedPicture, askedURL, res.AvatarPath)
	}
	if got, err := os.ReadFile(wantPath); err != nil || string(got) != string(jpeg) {
		t.Fatalf("avatar file: %v %x", err, got)
	}
	// --save-avatar is an online act: refused before anything is fetched.
	c.getProfilePictureFn = func(context.Context, types.JID, bool) (*types.ProfilePictureInfo, error) {
		t.Error("offline whois must not query the picture")
		return nil, nil
	}
	if _, err := c.WhoIs(ctx(), idPeerLIDJID.String(), WhoIsOptions{SaveAvatarDir: dir}); err == nil || !strings.Contains(err.Error(), "--online") {
		t.Fatalf("offline --save-avatar: err = %v", err)
	}
}

func TestWhoIsOnlineFailuresSurface(t *testing.T) {
	cause := errors.New("server closed the connection")
	for _, arm := range []func(c *Client){
		func(c *Client) {
			c.isOnWhatsAppFn = func(context.Context, []string) ([]types.IsOnWhatsAppResponse, error) { return nil, cause }
		},
		func(c *Client) {
			c.isOnWhatsAppFn, c.getUserInfoFn = registered, func(context.Context, []types.JID) (map[types.JID]types.UserInfo, error) { return nil, cause }
		},
		func(c *Client) {
			c.isOnWhatsAppFn, c.getUserInfoFn = registered, noProfile
			c.getProfilePictureFn = func(context.Context, types.JID, bool) (*types.ProfilePictureInfo, error) { return nil, cause }
		},
	} {
		c := newSessionClient(t)
		arm(c)
		if _, err := c.WhoIs(ctx(), idPeerJID.String(), WhoIsOptions{Online: true, SaveAvatarDir: t.TempDir()}); !errors.Is(err, cause) {
			t.Fatalf("an online failure must surface unwrapped: %v", err)
		}
	}
}
