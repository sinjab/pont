package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/store"
)

var (
	messagesLimit     int
	messagesBefore    string
	messagesAfter     string
	messagesTimeframe string
	messagesType      string
)

var messagesCmd = &cobra.Command{
	Use:   "messages <jid>",
	Short: "List messages from a chat",
	Long: `List messages from a specific chat by JID.

Use 'pont chats' to find the JID first.

Timeframe presets: last_hour, today, yesterday, last_3_days, this_week, last_week, this_month

Default --format json emits a single pretty-printed JSON array — parse the
whole stdout as ONE document. --after/--before take RFC3339 timestamps
(e.g. 2026-12-03T01:01:57+04:00); an unparseable value is a usage error
(exit 2), never a silently-unfiltered query.`,
	Args: cobra.ExactArgs(1),
	RunE: runMessages,
}

func init() {
	rootCmd.AddCommand(messagesCmd)
	messagesCmd.Flags().IntVar(&messagesLimit, "limit", 50, "Maximum number of messages")
	messagesCmd.Flags().StringVar(&messagesBefore, "before", "", "Messages before timestamp (RFC3339, e.g. 2026-12-03T01:01:57+04:00)")
	messagesCmd.Flags().StringVar(&messagesAfter, "after", "", "Messages after timestamp (RFC3339, e.g. 2026-12-03T01:01:57+04:00)")
	messagesCmd.Flags().StringVar(&messagesTimeframe, "timeframe", "", "Timeframe preset (today, yesterday, this_week, etc.)")
	messagesCmd.Flags().StringVar(&messagesType, "type", "", "Filter by type (text, image, video, audio, document)")
}

func runMessages(cmd *cobra.Command, args []string) error {
	jid := args[0]

	// Parse timeframe if provided
	after, before := messagesAfter, messagesBefore
	if messagesTimeframe != "" {
		var err error
		after, before, err = ParseTimeframe(messagesTimeframe)
		if err != nil {
			return err
		}
	}

	return WithDB(func(db *store.DB) error {
		messages, err := db.ListMessages(store.ListMessagesOptions{
			ChatJID: jid,
			After:   after,
			Before:  before,
			Type:    messagesType,
			Limit:   messagesLimit,
		})
		if err != nil {
			// An unparseable --after/--before is a USAGE error (exit 2, like
			// invalid --tz/--since), not a runtime failure. The store owns the
			// validation so every store-API caller fails loud; here we only
			// classify.
			var invalid *store.InvalidTimeFilterError
			if errors.As(err, &invalid) {
				return &usageError{err}
			}
			return fmt.Errorf("failed to list messages: %w", err)
		}
		return Output(messages)
	})
}
