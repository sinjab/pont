package whatsapp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"go.mau.fi/whatsmeow/types"

	"github.com/sinjab/pont/internal/store"
)

// An account on WhatsApp has up to two addresses: the phone-number JID
// (<user>@s.whatsapp.net) and the privacy JID (<user>@lid). Which thread a
// message lives under varies per account, so a sender known by one address
// must be answerable by the other. The two are ONLY ever linked by evidence
// — the protocol's SenderAlt/RecipientAlt, a history-sync mapping, a group
// participant list, a registration check — never by their digits: the same
// digit string can be one person's phone number and another person's LID
// (1,324 fabricated chats rows came from casting LID digits onto
// @s.whatsapp.net).

// Name sources, in the order the display chain prefers them.
const (
	NameSourceContact  = "contact"  // address-book FullName on either address of the pair
	NameSourcePush     = "push"     // the name the account set for itself
	NameSourceBusiness = "business" // verified business name
	NameSourceGroup    = "group"    // live group metadata
	NameSourceStored   = "stored"   // a name pont kept from earlier group metadata
)

// identity is a resolved address pair; either address may be unknown.
type identity struct {
	pn  types.JID
	lid types.JID
}

// jids lists the known addresses without device suffixes, phone first.
func (id identity) jids() []types.JID {
	var jids []types.JID
	if !id.pn.IsEmpty() {
		jids = append(jids, id.pn)
	}
	if !id.lid.IsEmpty() {
		jids = append(jids, id.lid)
	}
	return jids
}

// primary is the phone JID when known, else the LID.
func (id identity) primary() types.JID {
	if !id.pn.IsEmpty() {
		return id.pn
	}
	return id.lid
}

// store has a session store with a contact book and a LID map. Both are
// keyed by the device JID and do not exist before pairing.
func (c *Client) hasSessionStore() bool {
	return c != nil && c.WA != nil && c.WA.Store != nil && c.WA.Store.Contacts != nil && c.WA.Store.LIDs != nil
}

// altJID returns the other address of jid according to the whatsmeow LID
// map, or the empty JID when it is not known.
func (c *Client) altJID(jid types.JID) types.JID {
	if !c.hasSessionStore() || jid.IsEmpty() {
		return types.EmptyJID
	}
	alt, err := c.WA.Store.GetAltJID(context.Background(), jid)
	if err != nil {
		c.warn("LID map lookup failed", "jid", jid.String(), "err", err)
		return types.EmptyJID
	}
	return alt.ToNonAD()
}

// contact returns the contact-store record held for one address.
func (c *Client) contact(jid types.JID) (types.ContactInfo, bool) {
	if !c.hasSessionStore() || jid.IsEmpty() {
		return types.ContactInfo{}, false
	}
	info, err := c.WA.Store.Contacts.GetContact(context.Background(), jid)
	if err != nil {
		c.warn("contact lookup failed", "jid", jid.String(), "err", err)
		return types.ContactInfo{}, false
	}
	return info, true
}

// LookupIdentity resolves both addresses of the account jid belongs to from
// local state only: the whatsmeow LID map, then pont's lid_mappings. An
// address with no stored counterpart stays unknown — nothing is inferred.
// Either returned JID may be empty: a phone number whose LID is contested
// (several LIDs claim it and the session map is silent) resolves to no
// LID at all.
func (c *Client) LookupIdentity(jid types.JID) (pn, lid types.JID) {
	id := c.lookupIdentity(jid, types.EmptyJID)
	return id.pn, id.lid
}

// lookupIdentity is LookupIdentity with an extra piece of evidence: alt, the
// other address as stated by the event being processed (SenderAlt /
// RecipientAlt), is trusted like a stored pair even before it is persisted.
func (c *Client) lookupIdentity(jid, alt types.JID) identity {
	var id identity
	switch jid.Server {
	case types.DefaultUserServer, types.LegacyUserServer:
		id.pn = types.JID{User: jid.User, Server: types.DefaultUserServer}
	case types.HiddenUserServer:
		id.lid = types.JID{User: jid.User, Server: types.HiddenUserServer}
	default:
		return id
	}
	stored := c.altJID(jid)
	if stored.IsEmpty() {
		stored = alt
	}
	mergeAlt(&id, stored)
	if c.Store == nil {
		return id
	}
	if !id.lid.IsEmpty() && id.pn.IsEmpty() {
		if pair, ok := c.Store.LookupLIDPair(id.lid.User); ok && pair.Phone != "" {
			if pn, err := types.ParseJID(pair.Phone); err == nil {
				id.pn = pn.ToNonAD()
			}
		}
	}
	if !id.pn.IsEmpty() && id.lid.IsEmpty() {
		// pont's table answers only when the session map is silent, and only
		// an UNCONTESTED claim counts: when several distinct LIDs claim the
		// phone, none of them is picked (whois lists them as conflicts).
		// Normalize keys before counting because lid_mappings can hold both
		// bare ("<digits>") and full ("<digits>@lid") rows for one LID.
		var sole types.JID
		contested := false
		for _, pair := range c.Store.LIDPairsForPhone(id.pn.User) {
			lid, err := types.ParseJID(pair.LID)
			if err != nil {
				continue
			}
			lid = lid.ToNonAD()
			if lid.Server != types.HiddenUserServer || lid.User == "" {
				continue
			}
			if sole.IsEmpty() {
				sole = lid
			} else if sole != lid {
				contested = true
				break
			}
		}
		if !contested && !sole.IsEmpty() {
			id.lid = sole
		}
	}
	return id
}

// mergeAlt folds an alternate address into the pair, by its server only.
func mergeAlt(id *identity, alt types.JID) {
	if alt.IsEmpty() {
		return
	}
	alt = alt.ToNonAD()
	switch alt.Server {
	case types.DefaultUserServer, types.LegacyUserServer:
		id.pn = types.JID{User: alt.User, Server: types.DefaultUserServer}
	case types.HiddenUserServer:
		id.lid = alt
	}
}

// ContactFields is the contact-store view of one identity, merged across
// both of its addresses (the phone address first).
type ContactFields struct {
	FullName      string
	FirstName     string
	PushName      string
	BusinessName  string
	RedactedPhone string
}

// Name resolves the display name through the contact tiers of the chain:
// address-book FullName, then the account's own push name, then its
// verified business name. Empty when none is a real name.
func (f ContactFields) Name() (name, source string) {
	for _, tier := range []struct {
		value, source string
	}{
		{f.FullName, NameSourceContact},
		{f.PushName, NameSourcePush},
		{f.BusinessName, NameSourceBusiness},
	} {
		if isName(tier.value) {
			return tier.value, tier.source
		}
	}
	return "", ""
}

// Merge folds one contact-store record into f without overwriting fields
// already populated by a higher-precedence address. isName is applied to
// each name field BEFORE choosing, so a digits-only value on one address
// never hides a real name on another.
func (f *ContactFields) Merge(info types.ContactInfo) {
	f.FullName = firstNonEmpty(f.FullName, namedOrEmpty(info.FullName))
	f.FirstName = firstNonEmpty(f.FirstName, namedOrEmpty(info.FirstName))
	f.PushName = firstNonEmpty(f.PushName, namedOrEmpty(info.PushName))
	f.BusinessName = firstNonEmpty(f.BusinessName, namedOrEmpty(info.BusinessName))
	f.RedactedPhone = firstNonEmpty(f.RedactedPhone, info.RedactedPhone)
}

// ContactFieldsOf merges the contact-store records held for an identity's
// addresses, the phone address first. Either address may be empty. isName
// is applied to each address BEFORE the two are chosen between: a
// digits-only FullName on the phone address (an entry saved under its own
// number) must not hide the real name stored on the LID — and the same
// for the first, push and business names.
func (c *Client) ContactFieldsOf(pn, lid types.JID) ContactFields {
	var fields ContactFields
	for _, jid := range (identity{pn: pn, lid: lid}).jids() {
		info, _ := c.contact(jid)
		fields.Merge(info)
	}
	return fields
}

// IsPhoneServer reports whether a JID server addresses a phone-number
// account (the current server, or its legacy name).
func IsPhoneServer(server string) bool {
	return server == types.DefaultUserServer || server == types.LegacyUserServer
}

func addressServerRank(server string) int {
	switch server {
	case types.DefaultUserServer:
		return 0
	case types.LegacyUserServer:
		return 1
	default:
		return 2
	}
}

// SortAddressRows orders contact-store rows for a deterministic merge:
// phone rows first (@s.whatsapp.net before legacy @c.us), then other
// addresses, breaking ties lexicographically by JID. The store iterates in
// random order; nothing downstream may depend on it.
func SortAddressRows(jids []types.JID) {
	sort.Slice(jids, func(i, j int) bool {
		if ri, rj := addressServerRank(jids[i].Server), addressServerRank(jids[j].Server); ri != rj {
			return ri < rj
		}
		return jids[i].String() < jids[j].String()
	})
}

// AllContacts returns the session's contact rows — a local read of the
// session store, no connection. The store does not exist before pairing.
func (c *Client) AllContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error) {
	if !c.hasSessionStore() {
		return nil, fmt.Errorf("not authenticated. Run 'pont auth login' first")
	}
	return c.WA.Store.Contacts.GetAllContacts(ctx)
}

// isName reports whether s can be presented as a name: non-blank, not the
// protocol's "-" placeholder, and not just a phone number or a LID in disguise.
func isName(s string) bool {
	trimmed := strings.TrimSpace(s)
	return trimmed != "" && trimmed != "-" && !isDigitsOnly(trimmed)
}

// isDigitsOnly reports whether s is merely an address — "12025550102",
// "+1 202 555 0100", "(202) 555-0100" — which must never be shown as a name.
func isDigitsOnly(s string) bool {
	digits := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '+' || r == '-' || r == '(' || r == ')' || r == '.' || unicode.IsSpace(r):
		default:
			return false
		}
	}
	return digits > 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveName runs the display-name chain for an address and returns the
// name and where it came from — "" when nothing real is known, in which
// case the caller shows the JID. Tiers: address-book FullName on EITHER
// address of the pair, then the push name (the event's, then the stored
// one), then the business name, then a name pont kept from group metadata.
// Groups resolve through live group metadata instead (groupName).
func (c *Client) resolveName(jid types.JID, eventPushName string) (string, string) {
	return c.resolveNameWithAlt(jid, types.EmptyJID, eventPushName)
}

// resolveNameWithAlt is resolveName taking the event's own statement of the
// sender's other address (SenderAlt / RecipientAlt) as pair evidence, so a
// sender can be named on the very first message — before any store holds
// the pair. It is trusted exactly like a stored pair: it comes from the
// protocol with the message, and nothing here derives it from digits.
func (c *Client) resolveNameWithAlt(jid, alt types.JID, eventPushName string) (string, string) {
	if jid.IsEmpty() {
		return "", ""
	}
	if jid.Server == types.GroupServer {
		return c.groupName(jid)
	}
	id := c.lookupIdentity(jid, alt)
	fields := c.ContactFieldsOf(id.pn, id.lid)
	if isName(fields.FullName) {
		return fields.FullName, NameSourceContact
	}
	if isName(eventPushName) {
		return eventPushName, NameSourcePush
	}
	if isName(fields.PushName) {
		return fields.PushName, NameSourcePush
	}
	if isName(fields.BusinessName) {
		return fields.BusinessName, NameSourceBusiness
	}
	if c.Store != nil {
		// The stored-name tier is keyed by LID, so it is read through a
		// LID address only: the sender's when it is one, else the LID of
		// its VERIFIED pair. Never through a phone number's digits — they
		// can equal somebody else's LID.
		if lid := id.lid; !lid.IsEmpty() {
			if _, name, found := c.Store.GetLIDMapping(lid.User); found && isName(name) {
				return name, NameSourceStored
			}
		}
	}
	return "", ""
}

// recordIdentityHints keeps the identity evidence a live message carries:
// the sender's other address, the recipient's (for own sends, the peer's),
// and the sender's push name. The two addresses are independent evidence
// and both are recorded — a message can carry both at once (whatsmeow
// fills SenderAlt with the sender's own LID on any phone-JID sender, own
// sends included), and dropping one lost a pair the other did not state.
func (c *Client) recordIdentityHints(info types.MessageInfo) {
	if !info.SenderAlt.IsEmpty() && !info.Sender.IsEmpty() {
		c.recordLIDPair(info.SenderAlt, info.Sender, store.LIDSourceMessageAlt)
	}
	if !info.RecipientAlt.IsEmpty() && !info.Chat.IsEmpty() {
		c.recordLIDPair(info.RecipientAlt, info.Chat, store.LIDSourceMessageAlt)
	}
	c.storePushName(info.Sender, info.PushName)
}

// recordLIDPair persists a LID <-> phone pair with its source. The two
// addresses may be passed in either order; both must be real JIDs on the
// right servers or the pair is dropped — an address is never derived from
// digits. The pair lands in pont's lid_mappings, and in the whatsmeow LID
// map only when that does not know the LID yet (whatsmeow keeps the final
// say once it has a pair).
func (c *Client) recordLIDPair(a, b types.JID, source string) {
	a, b = a.ToNonAD(), b.ToNonAD()
	if b.Server == types.LegacyUserServer {
		b = types.JID{User: b.User, Server: types.DefaultUserServer}
	}
	if a.Server == types.LegacyUserServer {
		a = types.JID{User: a.User, Server: types.DefaultUserServer}
	}
	lid, pn := a, b
	if a.Server == types.DefaultUserServer && b.Server == types.HiddenUserServer {
		lid, pn = b, a
	}
	if lid.Server != types.HiddenUserServer || pn.Server != types.DefaultUserServer || lid.User == "" || pn.User == "" {
		return
	}
	if c.Store != nil {
		if err := c.Store.StoreLIDPair(lid.User, pn.User, "", source); err != nil {
			c.warn("failed to store LID pair", "lid", lid.String(), "phone", pn.String(), "source", source, "err", err)
		}
	}
	if c.hasSessionStore() && c.altJID(lid).IsEmpty() {
		if err := c.WA.Store.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
			c.warn("failed to store LID pair in the session map", "lid", lid.String(), "phone", pn.String(), "err", err)
		}
	}
}

// recordLIDPairJIDs is recordLIDPair for protocol strings (history sync);
// an unparsable end drops the pair.
func (c *Client) recordLIDPairJIDs(lidJID, pnJID, source string) {
	lid, err := types.ParseJID(lidJID)
	if err != nil {
		return
	}
	pn, err := types.ParseJID(pnJID)
	if err != nil {
		return
	}
	c.recordLIDPair(lid, pn, source)
}

// storePushName keeps a push name on the contact store — on the given
// address and on its known counterpart, so either JID can answer "who is
// this" offline. "-" is the protocol's "no push name".
func (c *Client) storePushName(jid types.JID, pushName string) {
	if !c.hasSessionStore() || jid.IsEmpty() || pushName == "" || pushName == "-" {
		return
	}
	jid = jid.ToNonAD()
	if _, _, err := c.WA.Store.Contacts.PutPushName(context.Background(), jid, pushName); err != nil {
		c.warn("failed to store push name", "jid", jid.String(), "err", err)
		return
	}
	if alt := c.altJID(jid); !alt.IsEmpty() {
		if _, _, err := c.WA.Store.Contacts.PutPushName(context.Background(), alt, pushName); err != nil {
			c.warn("failed to store push name on the alternate address", "jid", alt.String(), "err", err)
		}
	}
}

// storePushNameJIDs is storePushName for a protocol string.
func (c *Client) storePushNameJIDs(jidString, pushName string) {
	jid, err := types.ParseJID(jidString)
	if err != nil {
		return
	}
	c.storePushName(jid, pushName)
}

// groupName is the group tier of the chain: live group metadata, which
// costs a round trip (getChatName consults stored and synced names first).
// getGroupInfoFn is the test seam; nil in production.
func (c *Client) groupName(jid types.JID) (string, string) {
	var (
		info *types.GroupInfo
		err  error
	)
	switch {
	case c.getGroupInfoFn != nil:
		info, err = c.getGroupInfoFn(context.Background(), jid)
	case c.WA != nil:
		info, err = c.WA.GetGroupInfo(context.Background(), jid)
	default:
		return "", ""
	}
	if err == nil && info != nil && isName(info.Name) {
		return info.Name, NameSourceGroup
	}
	return "", ""
}

// warn logs through the client's logger when there is one.
func (c *Client) warn(msg string, args ...any) {
	if c != nil && c.Logger != nil {
		c.Logger.Warn(msg, args...)
	}
}

// nullableName maps an unknown name ("") to SQL NULL — the honest "we do
// not know", which COALESCE(NULLIF(sender_name, ”), l.name) can see
// through. pont used to write ”, which shadowed a stored LID name.
func nullableName(name string) any {
	if name == "" {
		return nil
	}
	return name
}
