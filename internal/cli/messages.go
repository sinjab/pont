package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/store"
)

var (
	messagesAll       bool
	messagesGroups    bool
	messagesNoGroups  bool
	messagesLimit     int
	messagesBefore    string
	messagesAfter     string
	messagesTimeframe string
	messagesType      string
)

var messagesCmd = &cobra.Command{
	Use:   "messages [<jid> | --all]",
	Short: "List messages from a chat or across all chats",
	Long: `List messages from a specific chat by JID, or across all chats with --all
(newest first, pure local read — no network connection or auto-sync).

Use 'pont chats' to find a chat JID, or pass --all for a cross-chat feed.
Filter cross-chat results with --groups (group chats only) or --no-groups
(direct chats only); the two flags are mutually exclusive.

--no-groups means direct chats only: threads addressed as <phone>@s.whatsapp.net
or <lid>@lid. It leaves out everything else — groups, your own status thread
(status@broadcast), broadcast lists and newsletters/channels.

Timeframe presets: last_hour, today, yesterday, last_3_days, this_week, last_week, this_month

Default --format json emits a single pretty-printed JSON array — parse the
whole stdout as ONE document. --after/--before take RFC3339 timestamps
(e.g. 2026-12-03T01:01:57+04:00); an unparseable value is a usage error
(exit 2), never a silently-unfiltered query.`,
	Args: validateMessagesArgs,
	RunE: runMessages,
}

func init() {
	rootCmd.AddCommand(messagesCmd)
	messagesCmd.Flags().BoolVar(&messagesAll, "all", false, "List messages across all chats (newest first)")
	messagesCmd.Flags().BoolVar(&messagesGroups, "groups", false, "Show messages from group chats only")
	messagesCmd.Flags().BoolVar(&messagesNoGroups, "no-groups", false, "Show messages from direct chats only (@s.whatsapp.net and @lid threads; no groups, status@broadcast, broadcast lists or newsletters)")
	messagesCmd.Flags().IntVar(&messagesLimit, "limit", 50, "Maximum number of messages")
	messagesCmd.Flags().StringVar(&messagesBefore, "before", "", "Messages before timestamp (RFC3339, e.g. 2026-12-03T01:01:57+04:00)")
	messagesCmd.Flags().StringVar(&messagesAfter, "after", "", "Messages after timestamp (RFC3339, e.g. 2026-12-03T01:01:57+04:00)")
	messagesCmd.Flags().StringVar(&messagesTimeframe, "timeframe", "", "Timeframe preset (today, yesterday, this_week, etc.)")
	messagesCmd.Flags().StringVar(&messagesType, "type", "", "Filter by type (text, image, video, audio, document)")
}

func validateMessagesArgs(cmd *cobra.Command, args []string) error {
	all, _ := cmd.Flags().GetBool("all")
	groups, _ := cmd.Flags().GetBool("groups")
	noGroups, _ := cmd.Flags().GetBool("no-groups")

	if groups && noGroups {
		return fmt.Errorf("--groups and --no-groups are mutually exclusive")
	}
	if all {
		if len(args) > 0 {
			return fmt.Errorf("cannot combine --all with a chat <jid>; use 'pont messages <jid>' or 'pont messages --all'")
		}
		return nil
	}
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return fmt.Errorf("requires a chat <jid> or --all (use 'pont messages <jid>' or 'pont messages --all')")
	}
	if len(args) > 1 {
		return fmt.Errorf("accepts 1 chat <jid>, received %d (use 'pont messages <jid>' or 'pont messages --all')", len(args))
	}
	return nil
}

func runMessages(cmd *cobra.Command, args []string) error {
	var jid string
	if !messagesAll {
		jid = args[0]
	}

	// Parse timeframe if provided
	after, before := messagesAfter, messagesBefore
	if messagesTimeframe != "" {
		var err error
		after, before, err = ParseTimeframe(messagesTimeframe)
		if err != nil {
			return &usageError{err}
		}
	}

	return WithDB(func(db *store.DB) error {
		messages, err := db.ListMessages(store.ListMessagesOptions{
			ChatJID:    jid,
			After:      after,
			Before:     before,
			Type:       messagesType,
			OnlyGroups: messagesGroups,
			NoGroups:   messagesNoGroups,
			Limit:      messagesLimit,
		})
		if err != nil {
			// An unparseable --after/--before is a USAGE error (exit 2, like
			// invalid --tz/--since), not a runtime failure. The store owns the
			// validation so every store-API caller fails loud; here we only
			// classify.
			var invalid *store.InvalidTimeFilterError
			if errors.As(err, &invalid) || errors.Is(err, store.ErrMutuallyExclusiveGroupFilters) {
				return &usageError{err}
			}
			return fmt.Errorf("failed to list messages: %w", err)
		}
		return Output(messages)
	})
}
