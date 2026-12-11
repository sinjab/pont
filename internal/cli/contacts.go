package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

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
address book, then the account's own push name, then its business name.

phone_number is only ever a real phone number. A LID with no known phone
number is reported in lid alone, never as a phone.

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
// account — a phone row and the LID row of the same person become one — and
// names each through the chain. Sorted by JID: the store iterates at random.
func listContacts(ctx context.Context, client *whatsapp.Client, query string) ([]store.Contact, error) {
	contacts, err := client.AllContacts(ctx)
	if err != nil {
		return nil, err
	}

	type account struct {
		contact  store.Contact
		fullName string
	}
	byAccount := make(map[string]*account)
	for jid, info := range contacts {
		pn, lid := client.LookupIdentity(jid)
		var key string
		var entry *account
		switch {
		case !pn.IsEmpty():
			key = "phone:" + pn.User
		case !lid.IsEmpty():
			key = "lid:" + lid.User
		default:
			continue
		}
		entry = byAccount[key]
		if entry == nil {
			entry = &account{}
			byAccount[key] = entry
		}
		if !pn.IsEmpty() {
			entry.contact.JID, entry.contact.Phone = pn.String(), pn.User
		} else {
			entry.contact.JID = lid.String()
		}
		if !lid.IsEmpty() {
			entry.contact.LID = lid.String()
		}
		entry.fullName = firstNonEmpty(entry.fullName, info.FullName)
		entry.contact.FirstName = firstNonEmpty(entry.contact.FirstName, info.FirstName)
		entry.contact.PushName = firstNonEmpty(entry.contact.PushName, info.PushName)
		entry.contact.BusinessName = firstNonEmpty(entry.contact.BusinessName, info.BusinessName)
		entry.contact.RedactedPhone = firstNonEmpty(entry.contact.RedactedPhone, info.RedactedPhone)
	}

	result := make([]store.Contact, 0, len(byAccount))
	for _, entry := range byAccount {
		c := entry.contact
		if name, _ := (whatsapp.ContactFields{
			FullName:     entry.fullName,
			PushName:     c.PushName,
			BusinessName: c.BusinessName,
		}).Name(); name != "" {
			c.Name = &name
		}
		if matchesContactQuery(c, query) {
			result = append(result, c)
		}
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
