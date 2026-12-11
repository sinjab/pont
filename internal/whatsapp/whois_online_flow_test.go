package whatsapp

// `whois --online` flow: what a not-registered answer skips, and output
// that does not depend on the order of a Go map. Online calls are seams
// (nil in production -> the real whatsmeow call); no network here.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

// TestWhoIsOnlineUnregisteredNumberSkipsTheProfile: IsOnWhatsApp answers
// IsIn=false for a number that is not registered. There is no account to
// profile — GetUserInfo (and the business profile) must not be asked, and
// --save-avatar cannot be honoured, which is said out loud.
func TestWhoIsOnlineUnregisteredNumberSkipsTheProfile(t *testing.T) {
	c := newSessionClient(t)
	c.isOnWhatsAppFn = func(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
		return []types.IsOnWhatsAppResponse{{Query: phones[0], IsIn: false}}, nil
	}
	c.getUserInfoFn = func(context.Context, []types.JID) (map[types.JID]types.UserInfo, error) {
		t.Error("GetUserInfo was asked about a number IsOnWhatsApp says is not registered")
		return map[types.JID]types.UserInfo{}, nil
	}
	c.getBusinessProfileFn = func(context.Context, types.JID) (*types.BusinessProfile, error) {
		t.Error("the business profile was asked about a number that is not registered")
		return nil, nil
	}

	res := whoisOK(t, c, idPeerJID.String(), WhoIsOptions{Online: true})
	if res.OnWhatsApp == nil || *res.OnWhatsApp {
		t.Fatalf("on_whatsapp = %v, want false", res.OnWhatsApp)
	}
	if res.Status != "" || res.PictureID != "" || len(res.Devices) != 0 || res.Business != nil || res.VerifiedName != "" {
		t.Fatalf("an unregistered number produced profile fields: %+v", res)
	}

	c.getProfilePictureFn = func(context.Context, types.JID, bool) (*types.ProfilePictureInfo, error) {
		t.Error("the picture was requested for a number that is not registered")
		return nil, nil
	}
	_, err := c.WhoIs(ctx(), idPeerJID.String(), WhoIsOptions{Online: true, SaveAvatarDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "not on WhatsApp") {
		t.Fatalf("--save-avatar on an unregistered number: err = %v, want it to say the number is not on WhatsApp", err)
	}
}

// TestWhoIsOnlineOutputIsDeterministic: the profile answers for the phone
// and the LID address come back in a Go map. Status and picture id were
// taken from whichever entry the range visited first, and the device list
// was appended in that order — with duplicates. The phone address is the
// primary one, the devices are a sorted set.
func TestWhoIsOnlineOutputIsDeterministic(t *testing.T) {
	c := newSessionClient(t)
	sessionLIDMapping(t, c, idPeerLIDJID, idPeerJID)
	c.isOnWhatsAppFn = registered
	devBase := types.NewADJID(idPeerUser, 0, 0)
	devOther := types.NewADJID(idPeerUser, 0, 12)
	devLID := types.NewADJID(idPeerLIDUser, 0, 0)
	c.getUserInfoFn = func(_ context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error) {
		if len(jids) != 2 || jids[0] != idPeerJID || jids[1] != idPeerLIDJID {
			t.Errorf("GetUserInfo asked for %v, want the phone address first, then the LID", jids)
		}
		return map[types.JID]types.UserInfo{
			idPeerJID:    {Status: "phone status", PictureID: "pic-pn", Devices: []types.JID{devOther, devBase, devOther}, LID: idPeerLIDJID},
			idPeerLIDJID: {Status: "lid status", Devices: []types.JID{devLID, devBase}},
		}, nil
	}

	want := []string{devBase.String(), devOther.String(), devLID.String()}
	sort.Strings(want)
	for i := 0; i < 10; i++ {
		res := whoisOK(t, c, idPeerJID.String(), WhoIsOptions{Online: true})
		if len(res.Devices) != len(want) || !sort.StringsAreSorted(res.Devices) {
			t.Fatalf("run %d: devices = %v, want a sorted, deduplicated list", i, res.Devices)
		}
		for j := range want {
			if res.Devices[j] != want[j] {
				t.Fatalf("run %d: devices = %v, want %v", i, res.Devices, want)
			}
		}
		if res.Status != "phone status" || res.PictureID != "pic-pn" {
			t.Fatalf("run %d: status/picture = %q/%q, want the phone address's %q/%q", i, res.Status, res.PictureID, "phone status", "pic-pn")
		}
	}
}
