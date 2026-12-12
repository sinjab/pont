package whatsapp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/sinjab/pont/internal/store"
)

// PairSourceSessionMap names a pair supplied by whatsmeow's own LID map —
// the map the client routes by, and the one pont defers to on disagreement.
const PairSourceSessionMap = "whatsmeow_lid_map"

const maxAvatarBytes = 20 << 20

// WhoIsOptions controls what `whois` does beyond the offline report.
type WhoIsOptions struct {
	// Online asks WhatsApp (connects, but starts no sync and runs no
	// chat-name backfill): registration, profile, business profile, and
	// the picture when SaveAvatarDir is set. Pont records the LID<->phone
	// pairs learned from registered answers in lid_mappings; whatsmeow
	// itself also updates session.db during the lookup calls (LID mappings
	// unconditionally, verified business names via updateBusinessName, and
	// privacy-token handling/pruning).
	Online bool
	// SaveAvatarDir, with Online, stores the profile picture as
	// DIR/<phone or LID user>.jpg. A number that is not on WhatsApp, or
	// has no picture, is an error — never a silent no-op.
	SaveAvatarDir string
}

// WhoIsBusiness is the business profile of a WhatsApp business account.
type WhoIsBusiness struct {
	Address    string   `json:"address,omitempty"`
	Email      string   `json:"email,omitempty"`
	Categories []string `json:"categories,omitempty"`
	TimeZone   string   `json:"time_zone,omitempty"`
}

// WhoIsResult is the `whois` report: everything pont knows about one
// account from its stores, plus what --online asked WhatsApp.
type WhoIsResult struct {
	Query string `json:"query"`
	// JID is the phone JID when known, else the LID JID.
	JID         string          `json:"jid"`
	LID         string          `json:"lid,omitempty"`
	PhoneNumber string          `json:"phone_number,omitempty"` // a real phone number, never derived from a LID
	PNUnmapped  bool            `json:"pn_unmapped,omitempty"`  // a LID with no known phone number
	Pair        *store.LIDPair  `json:"pair,omitempty"`
	Conflicts   []store.LIDPair `json:"conflicts,omitempty"`

	Name          string `json:"name,omitempty"`
	NameSource    string `json:"name_source,omitempty"`
	FullName      string `json:"full_name,omitempty"`
	FirstName     string `json:"first_name,omitempty"`
	PushName      string `json:"push_name,omitempty"`
	BusinessName  string `json:"business_name,omitempty"`
	RedactedPhone string `json:"redacted_phone,omitempty"`

	MessageCount    int        `json:"message_count"`
	LastMessageTime *time.Time `json:"last_message_time,omitempty"`
	SharedGroups    []string   `json:"shared_groups,omitempty"`

	// --online only. Devices is the linked devices as a sorted set of JIDs.
	OnWhatsApp   *bool          `json:"on_whatsapp,omitempty"`
	VerifiedName string         `json:"verified_name,omitempty"`
	Status       string         `json:"status,omitempty"`
	PictureID    string         `json:"picture_id,omitempty"`
	Devices      []string       `json:"devices,omitempty"`
	Business     *WhoIsBusiness `json:"business,omitempty"`
	AvatarPath   string         `json:"avatar_path,omitempty"`
}

// ParseWhoIsQuery turns a phone number or JID into the JID the report
// starts from. Groups and non-addresses are usage errors.
func ParseWhoIsQuery(query string) (types.JID, error) {
	badPhone := fmt.Errorf("invalid phone number %q: use international digits, e.g. +12025550102, or a JID", query)
	q := strings.TrimSpace(query)
	if strings.Contains(q, "@") {
		jid, err := types.ParseJID(q)
		if err != nil {
			return types.EmptyJID, fmt.Errorf("invalid JID %q: %w", query, err)
		}
		switch jid.Server {
		case types.DefaultUserServer, types.LegacyUserServer:
			if !allDigits(jid.User) {
				return types.EmptyJID, badPhone
			}
			return types.JID{User: jid.User, Server: types.DefaultUserServer}, nil
		case types.HiddenUserServer:
			return types.JID{User: jid.User, Server: types.HiddenUserServer}, nil
		case types.GroupServer:
			return types.EmptyJID, fmt.Errorf("whois looks up people, not groups: %q is a group JID", query)
		default:
			return types.EmptyJID, fmt.Errorf("unsupported JID server %q: use a phone number, @s.whatsapp.net or @lid", jid.Server)
		}
	}
	digits := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' || r == '(' || r == ')' || r == '+' {
			return -1
		}
		return r
	}, q)
	if len(digits) < 5 || len(digits) > 15 || !allDigits(digits) {
		return types.EmptyJID, badPhone
	}
	return types.JID{User: digits, Server: types.DefaultUserServer}, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func userOf(jid string) string {
	if i := strings.Index(jid, "@"); i > 0 {
		return jid[:i]
	}
	return jid
}

// WhoIs reports everything pont knows about the account behind a phone
// number or JID. Offline by default: the session's contact book and LID
// map, pont's pairs, and the message store — no connection, no writes.
func (c *Client) WhoIs(ctx context.Context, query string, opts WhoIsOptions) (*WhoIsResult, error) {
	jid, err := ParseWhoIsQuery(query)
	if err != nil {
		return nil, err
	}
	if opts.SaveAvatarDir != "" && !opts.Online {
		return nil, fmt.Errorf("--save-avatar needs --online: the picture is fetched from WhatsApp")
	}
	res := &WhoIsResult{Query: strings.TrimSpace(query)}
	c.whoIsFill(res, jid)
	if opts.Online {
		if err := c.whoIsOnline(ctx, c.lookupIdentity(jid, types.EmptyJID), res, opts); err != nil {
			return nil, err
		}
		c.whoIsFill(res, jid) // online answers are identity evidence: refill from what is now known
	}
	return res, nil
}

// whoIsFill (re)derives the offline fields of the report for jid.
func (c *Client) whoIsFill(res *WhoIsResult, jid types.JID) {
	id := c.lookupIdentity(jid, types.EmptyJID)
	res.JID, res.LID, res.PhoneNumber, res.PNUnmapped = id.primary().String(), "", "", false
	if !id.lid.IsEmpty() {
		res.LID = id.lid.String()
	}
	if !id.pn.IsEmpty() {
		res.PhoneNumber = id.pn.User
	} else {
		res.PNUnmapped = !id.lid.IsEmpty()
	}
	res.Pair, res.Conflicts = c.whoIsPair(id)
	fields := c.ContactFieldsOf(id.pn, id.lid)
	res.FullName, res.FirstName, res.PushName, res.BusinessName, res.RedactedPhone = fields.FullName, fields.FirstName, fields.PushName, fields.BusinessName, fields.RedactedPhone
	res.Name, res.NameSource = "", ""
	if name, source := c.resolveName(id.primary(), ""); name != "" {
		res.Name, res.NameSource = name, source
	}
	res.MessageCount, res.LastMessageTime, res.SharedGroups = 0, nil, nil
	if c.Store != nil {
		var ids []string
		for _, j := range id.jids() {
			ids = append(ids, j.String())
		}
		traffic, err := c.Store.IdentityTraffic(ids)
		if err != nil {
			c.warn("whois: traffic lookup failed", "err", err)
			return
		}
		res.MessageCount, res.LastMessageTime, res.SharedGroups = traffic.MessageCount, traffic.LastMessageTime, traffic.SharedGroups
	}
}

// whoIsPair picks the pair the report rests on — pont's sourced row when it
// agrees with the session map, else the session map's — and lists every
// other claim touching the LID or a phone claimed for it. When the pair is
// unresolved (e.g. a contested phone with two LID claims and a silent
// session map), every claim on the phone is still surfaced in conflicts.
func (c *Client) whoIsPair(id identity) (*store.LIDPair, []store.LIDPair) {
	if c.Store == nil || (id.lid.IsEmpty() && id.pn.IsEmpty()) {
		return nil, nil
	}
	var (
		row    store.LIDPair
		hasRow bool
		base   *store.LIDPair
	)
	if !id.lid.IsEmpty() {
		row, hasRow = c.Store.LookupLIDPair(id.lid.User)
		switch {
		case hasRow && row.Phone != "" && (id.pn.IsEmpty() || row.Phone == id.pn.String()):
			row.LID = id.lid.String()
			base = &row
		case !id.pn.IsEmpty():
			base = &store.LIDPair{LID: id.lid.String(), Phone: id.pn.String(), Source: PairSourceSessionMap}
		}
	}
	claims := map[string]store.LIDPair{}
	add := func(p store.LIDPair) {
		if p.Phone != "" {
			claims[p.LID+"|"+p.Phone+"|"+p.Source] = p
		}
	}
	if hasRow {
		add(row)
	}
	var phones []string
	if !id.pn.IsEmpty() {
		phones = append(phones, id.pn.User)
	}
	if base != nil {
		phones = append(phones, userOf(base.Phone))
	}
	if hasRow {
		phones = append(phones, userOf(row.Phone))
	}
	seen := map[string]bool{}
	for _, phone := range phones {
		if phone == "" || seen[phone] {
			continue
		}
		seen[phone] = true
		for _, p := range c.Store.LIDPairsForPhone(phone) {
			add(p)
		}
	}
	var conflicts []store.LIDPair
	for _, p := range claims {
		if base == nil || p != *base {
			conflicts = append(conflicts, p)
		}
	}
	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].LID != conflicts[j].LID {
			return conflicts[i].LID < conflicts[j].LID
		}
		if conflicts[i].Phone != conflicts[j].Phone {
			return conflicts[i].Phone < conflicts[j].Phone
		}
		return conflicts[i].Source < conflicts[j].Source
	})
	return base, conflicts
}

// whoIsOnline asks WhatsApp: registration (with the verified business
// name), the profile, the business profile of business accounts, and with
// SaveAvatarDir the picture. Every answer that states a pair is recorded
// like any other evidence; whatsmeow writes the same pairs to its own map.
// The output never depends on the order of a Go map: the profile answers
// are read in the order the addresses were asked (phone, then LID), and
// the device list is a sorted set.
func (c *Client) whoIsOnline(ctx context.Context, id identity, res *WhoIsResult, opts WhoIsOptions) error {
	if !id.pn.IsEmpty() {
		answers, err := c.isOnWhatsApp(ctx, []string{"+" + id.pn.User})
		if err != nil {
			return fmt.Errorf("registration check failed: %w", err)
		}
		if len(answers) > 0 {
			a := answers[0]
			res.OnWhatsApp = &a.IsIn
			if a.IsIn {
				if a.VerifiedName != nil && a.VerifiedName.Details != nil {
					res.VerifiedName = a.VerifiedName.Details.GetVerifiedName()
				}
				c.recordLIDPair(a.JID, a.PhoneNumber, store.LIDSourceIsOnWhatsApp)
				var learned types.JID
				if a.JID.Server == types.HiddenUserServer && IsPhoneServer(a.PhoneNumber.Server) && a.PhoneNumber.User == id.pn.User {
					learned = a.JID
				}
				refreshed := c.lookupIdentity(id.pn, learned)
				if refreshed.lid.IsEmpty() && !id.lid.IsEmpty() {
					refreshed.lid = id.lid
				}
				id = refreshed
			}
		}
	}
	// IsOnWhatsApp said the number is not registered: there is no account
	// to profile, no business profile and no picture. The lookups are
	// skipped rather than asked of a number that has nothing to answer.
	if res.OnWhatsApp != nil && !*res.OnWhatsApp {
		if opts.SaveAvatarDir != "" {
			return fmt.Errorf("%s is not on WhatsApp: there is no profile picture to save", res.JID)
		}
		return nil
	}
	asked := id.jids() // the phone address first, then the LID
	infos, err := c.getUserInfo(ctx, asked)
	if err != nil {
		return fmt.Errorf("profile lookup failed: %w", err)
	}
	devices := map[string]bool{}
	read := func(jid types.JID, info types.UserInfo) {
		res.Status = firstNonEmpty(res.Status, info.Status)
		res.PictureID = firstNonEmpty(res.PictureID, info.PictureID)
		for _, device := range info.Devices {
			devices[device.String()] = true
		}
		if !info.LID.IsEmpty() {
			c.recordLIDPair(info.LID, jid, store.LIDSourceUserInfo)
		}
	}
	// The addresses that were asked for, in order; then any answer keyed by
	// an address pont did not ask for, in JID order — never map order.
	for _, jid := range asked {
		if info, ok := infos[jid]; ok {
			read(jid, info)
			delete(infos, jid)
		}
	}
	extra := make([]types.JID, 0, len(infos))
	for jid := range infos {
		extra = append(extra, jid)
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i].String() < extra[j].String() })
	for _, jid := range extra {
		read(jid, infos[jid])
	}
	res.Devices = res.Devices[:0]
	for device := range devices {
		res.Devices = append(res.Devices, device)
	}
	sort.Strings(res.Devices)
	if res.BusinessName != "" || res.VerifiedName != "" {
		profile, err := c.getBusinessProfile(ctx, id.primary())
		if err != nil {
			return fmt.Errorf("business profile lookup failed: %w", err)
		}
		if profile != nil {
			biz := &WhoIsBusiness{Address: profile.Address, Email: profile.Email, TimeZone: profile.BusinessHoursTimeZone}
			for _, cat := range profile.Categories {
				biz.Categories = append(biz.Categories, cat.Name)
			}
			res.Business = biz
		}
	}
	if opts.SaveAvatarDir != "" {
		picture, err := c.getProfilePicture(ctx, id.primary(), false)
		if err != nil {
			return fmt.Errorf("profile picture lookup failed: %w", err)
		}
		if picture == nil || picture.URL == "" {
			return fmt.Errorf("no profile picture is set")
		}
		data, err := c.download(ctx, picture.URL)
		if err != nil {
			return fmt.Errorf("profile picture download failed: %w", err)
		}
		if err := os.MkdirAll(opts.SaveAvatarDir, 0o700); err != nil {
			return fmt.Errorf("create avatar dir: %w", err)
		}
		path := filepath.Join(opts.SaveAvatarDir, id.primary().User+".jpg")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("write avatar: %w", err)
		}
		res.AvatarPath = path
	}
	return nil
}

// ---- online seams: nil in production -> the real whatsmeow call ----

func (c *Client) isOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	if c.isOnWhatsAppFn != nil {
		return c.isOnWhatsAppFn(ctx, phones)
	}
	return c.WA.IsOnWhatsApp(ctx, phones)
}

func (c *Client) getUserInfo(ctx context.Context, jids []types.JID) (map[types.JID]types.UserInfo, error) {
	if c.getUserInfoFn != nil {
		return c.getUserInfoFn(ctx, jids)
	}
	return c.WA.GetUserInfo(ctx, jids)
}

func (c *Client) getBusinessProfile(ctx context.Context, jid types.JID) (*types.BusinessProfile, error) {
	if c.getBusinessProfileFn != nil {
		return c.getBusinessProfileFn(ctx, jid)
	}
	return c.WA.GetBusinessProfile(ctx, jid)
}

func (c *Client) getProfilePicture(ctx context.Context, jid types.JID, preview bool) (*types.ProfilePictureInfo, error) {
	if c.getProfilePictureFn != nil {
		return c.getProfilePictureFn(ctx, jid, preview)
	}
	return c.WA.GetProfilePictureInfo(ctx, jid, &whatsmeow.GetProfilePictureParams{Preview: preview})
}

// download fetches the picture over its signed URL (whatsmeow: "can be
// downloaded with a simple HTTP request"), bounded.
func (c *Client) download(ctx context.Context, url string) ([]byte, error) {
	if c.downloadFn != nil {
		return c.downloadFn(ctx, url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Origin", "https://web.whatsapp.com")
	req.Header.Set("Referer", "https://web.whatsapp.com/")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("avatar download status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAvatarBytes))
}
