package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"go.mau.fi/whatsmeow/types"

	"github.com/sinjab/pont/internal/store"
	"github.com/sinjab/pont/internal/whatsapp"
)

var (
	contactsQuery string
	contactsSync  bool
)

var contactsCmd = &cobra.Command{
	Use:   "contacts",
	Short: "List contacts",
	Long: `List the contacts your session store knows — a local read, no connection.

Each account appears once. When a privacy LID and a phone number are known
to be the same account, the entry carries both: jid is the phone JID and lid
the privacy address. The name is the best one found on EITHER address — the
address book, then the account's own push name, then its business name. A
value that is only digits (an entry saved under its own number) is never a
name and never hides a real one stored on the other address.

phone_number is only ever a real phone number. A LID with no known phone
number is reported in lid alone, never as a phone. When several LIDs claim
one phone number and nothing settles which is right, the phone's entry
carries no lid and each claim is listed on its own, as a LID.

Use --sync to connect first and refresh the store (auto-sync when stale).`,
	RunE: runContacts,
}

func init() {
	rootCmd.AddCommand(contactsCmd)
	contactsCmd.Flags().StringVar(&contactsQuery, "query", "", "Filter by name, address or label")
	contactsCmd.Flags().BoolVar(&contactsSync, "sync", false, "Connect first to refresh the contact store")
}

func runContacts(cmd *cobra.Command, args []string) error {
	read := func(_ *store.DB, client *whatsapp.Client) error {
		contacts, err := listContacts(context.Background(), client, contactsQuery)
		if err != nil {
			return fmt.Errorf("failed to get contacts: %w", err)
		}
		return Output(contacts)
	}
	if contactsSync {
		return WithConnection(read)
	}
	return WithLocalSession(read)
}

// listContacts merges the session's contact rows into one entry per
// account — a phone row and the LID row of the same person become one —
// and names each through the chain. The store iterates in random order,
// so nothing here may depend on it. Rows are visited phone-first
// (@s.whatsapp.net, then legacy @c.us, then @lid) and in JID order; the
// fields are merged directly from the ContactInfo values AllContacts
// already fetched (no per-account re-query, and legacy @c.us rows keep
// their names); and an account's LID is decided by its PHONE address alone
// (LookupIdentity: the session map's answer, else a claim no other LID
// contests). A LID the phone does not acknowledge is not merged: it is
// listed on its own, without the phone number it merely claims.
func listContacts(ctx context.Context, client *whatsapp.Client, query string) ([]store.Contact, error) {
	contacts, err := client.AllContacts(ctx)
	if err != nil {
		return nil, err
	}

	// An entry in the making: the phone address when it is known (JID and
	// phone_number), the LID when the PHONE address says it is its own,
	// and the merged contact fields from every row belonging to it.
	type account struct {
		pn, lid types.JID
		fields  whatsapp.ContactFields
	}

	rawJIDs := make([]types.JID, 0, len(contacts))
	for jid := range contacts {
		rawJIDs = append(rawJIDs, jid)
	}
	whatsapp.SortAddressRows(rawJIDs)

	byPhone := make(map[string]*account, len(rawJIDs))
	byLID := make(map[string]*account)
	phoneAccount := func(pn types.JID) *account {
		acct := byPhone[pn.User]
		if acct == nil {
			acct = &account{pn: pn}
			byPhone[pn.User] = acct
		}
		return acct
	}
	lidAccount := func(lid types.JID) *account {
		acct := byLID[lid.User]
		if acct == nil {
			acct = &account{lid: lid}
			byLID[lid.User] = acct
		}
		return acct
	}
	// acknowledged is the LID a phone address itself resolves to, so each
	// phone is asked once.
	acknowledged := make(map[string]types.JID)
	for _, rawJID := range rawJIDs {
		info := contacts[rawJID]
		jid := rawJID.ToNonAD()
		pn, lid := client.LookupIdentity(jid)
		switch {
		case whatsapp.IsPhoneServer(jid.Server):
			if pn.IsEmpty() {
				continue
			}
			acct := phoneAccount(pn)
			acct.lid = lid // the only place an account's LID is set from a phone row
			acct.fields.Merge(info)
		case lid.IsEmpty():
			continue // not an account address (a group, a channel, ...)
		case pn.IsEmpty():
			lidAccount(lid).fields.Merge(info) // a LID with no known phone
		default:
			owner, asked := acknowledged[pn.User]
			if !asked {
				_, owner = client.LookupIdentity(pn)
				acknowledged[pn.User] = owner
			}
			if owner == lid {
				acct := phoneAccount(pn)
				acct.lid = lid
				acct.fields.Merge(info)
			} else {
				lidAccount(lid).fields.Merge(info) // contested or contradicted: not merged
			}
		}
	}

	result := make([]store.Contact, 0, len(byPhone)+len(byLID))
	emit := func(acct *account) {
		fields := acct.fields
		c := store.Contact{
			FirstName:     fields.FirstName,
			PushName:      fields.PushName,
			BusinessName:  fields.BusinessName,
			RedactedPhone: fields.RedactedPhone,
		}
		if !acct.pn.IsEmpty() {
			c.JID, c.Phone = acct.pn.String(), acct.pn.User
		} else {
			c.JID = acct.lid.String()
		}
		if !acct.lid.IsEmpty() {
			c.LID = acct.lid.String()
		}
		if name, _ := fields.Name(); name != "" {
			c.Name = &name
		}
		if matchesContactQuery(c, query) {
			result = append(result, c)
		}
	}
	for _, acct := range byPhone {
		emit(acct)
	}
	for _, acct := range byLID {
		emit(acct)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].JID < result[j].JID })
	return result, nil
}

// matchesContactQuery reports whether the entry's name, either address, the
// phone number or one of its labels contains the (case-insensitive) query.
func matchesContactQuery(c store.Contact, query string) bool {
	if query == "" {
		return true
	}
	needle := strings.ToLower(query)
	haystack := []string{c.JID, c.LID, c.Phone, c.FirstName, c.PushName, c.BusinessName}
	if c.Name != nil {
		haystack = append(haystack, *c.Name)
	}
	for _, field := range haystack {
		if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return false
}
