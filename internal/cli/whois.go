package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/store"
	"github.com/sinjab/pont/internal/whatsapp"
)

var (
	whoisOnline     bool
	whoisSaveAvatar string
)

var whoisCmd = &cobra.Command{
	Use:   "whois <phone|jid>",
	Short: "Identify a phone number or JID from your local WhatsApp data",
	Long: `Offline by default: no network, no sync — pont answers from what its
stores already hold.

The report names the account behind an address: the contact-store fields on
BOTH addresses of a LID<->phone pair, the pair and where it was learned,
competing claims (conflicts), the last traffic time, the message count and the
groups you share with it (groups in your store it has written in). A LID with
no known phone number is reported with "pn_unmapped": true — a phone number
is never invented.

  pont whois +12025550102
  pont whois 987600000101@lid

--online also asks WhatsApp (this connects):
  IsOnWhatsApp        registered? plus the verified business name
  GetUserInfo         status text, picture id, linked devices, LID
  GetBusinessProfile  address, email, categories (business accounts only)
  --save-avatar DIR   with --online: the profile picture as DIR/<number>.jpg

Online calls write to the ID map in the session store: IsOnWhatsApp and
GetUserInfo both learn LID<->phone pairs, so an online report can teach
later offline ones.`,
	Args: validateWhoIs,
	RunE: runWhoIs,
}

func init() {
	rootCmd.AddCommand(whoisCmd)
	whoisCmd.Flags().BoolVar(&whoisOnline, "online", false, "Also ask WhatsApp (connects): registration, profile, business profile")
	whoisCmd.Flags().StringVar(&whoisSaveAvatar, "save-avatar", "", "With --online: store the profile picture as DIR/<number>.jpg")
}

// validateWhoIs rejects a malformed query before any store or connection.
func validateWhoIs(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("whois accepts 1 arg (phone or JID), got %d", len(args))
	}
	online, _ := cmd.Flags().GetBool("online")
	if save, _ := cmd.Flags().GetString("save-avatar"); save != "" && !online {
		return fmt.Errorf("--save-avatar needs --online: the picture is fetched from WhatsApp")
	}
	_, err := whatsapp.ParseWhoIsQuery(args[0])
	return err
}

// whoisLooker is the client surface the whois command needs, so the wiring
// is testable without a session or a socket (the statusSender pattern).
type whoisLooker interface {
	WhoIs(ctx context.Context, query string, opts whatsapp.WhoIsOptions) (*whatsapp.WhoIsResult, error)
}

// withWhoIsLookup hands the command its client: a live connection only for
// --online, otherwise the local session store.
var withWhoIsLookup = func(online bool, fn func(whoisLooker) error) error {
	if online {
		return WithConnection(func(_ *store.DB, client *whatsapp.Client) error { return fn(client) })
	}
	return WithLocalSession(func(_ *store.DB, client *whatsapp.Client) error { return fn(client) })
}

func runWhoIs(cmd *cobra.Command, args []string) error {
	return withWhoIsLookup(whoisOnline, func(client whoisLooker) error {
		res, err := client.WhoIs(context.Background(), args[0], whatsapp.WhoIsOptions{Online: whoisOnline, SaveAvatarDir: whoisSaveAvatar})
		if err != nil {
			return err
		}
		// The send contract: a nil error alone proves nothing.
		if res == nil || res.JID == "" {
			return fmt.Errorf("whois returned no usable report")
		}
		return Output(res)
	})
}
