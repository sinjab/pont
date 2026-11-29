package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/store"
)

var (
	pinChat   string
	pinRemove bool
)

var pinCmd = &cobra.Command{
	Use:   "pin <msg-id>",
	Short: "Pin a message in a chat",
	Long: `Pin a message for everyone in a chat.

Requires --chat to specify the chat JID. Use --remove to unpin.

Any participant can pin; the pin duration is server-defaulted (the
protocol carries no duration field). Pinning works for your own
messages and other participants' messages alike.

Examples:
  whatsapp pin ABC123 --chat 120363433039200664@g.us
  whatsapp pin ABC123 --chat 1234567890@s.whatsapp.net --remove`,
	Args: cobra.ExactArgs(1),
	RunE: runPin,
}

func init() {
	rootCmd.AddCommand(pinCmd)
	pinCmd.Flags().StringVar(&pinChat, "chat", "", "Chat JID (required)")
	pinCmd.Flags().BoolVar(&pinRemove, "remove", false, "Unpin instead of pinning")
	_ = pinCmd.MarkFlagRequired("chat")
}

func runPin(cmd *cobra.Command, args []string) error {
	messageID := args[0]

	return withMessageSender(func(client messageSender) error {
		result, err := client.PinMessage(pinChat, messageID, pinRemove)
		if err := validateSendResult(result, err); err != nil {
			return fmt.Errorf("pin failed: %w", err)
		}

		return OutputResult(store.SendResult{
			MessageID: result.MessageID,
			ChatJID:   result.ChatJID,
			Timestamp: result.Timestamp,
		}, fmt.Sprintf("Pinned message %s", messageID))
	})
}
