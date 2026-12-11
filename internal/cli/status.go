package cli

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sinjab/pont/internal/store"
	"github.com/sinjab/pont/internal/whatsapp"
)

var (
	statusFile       string
	statusCaption    string
	statusBackground string
)

// statusColorNames maps a --background name to sRGB. Names and values are
// the CSS color keywords — pont's own aliases, not the WhatsApp picker's
// palette.
var statusColorNames = map[string]uint32{
	"black":   0x000000,
	"blue":    0x0000ff,
	"cyan":    0x00ffff,
	"gray":    0x808080,
	"green":   0x008000,
	"grey":    0x808080,
	"magenta": 0xff00ff,
	"orange":  0xffa500,
	"pink":    0xffc0cb,
	"purple":  0x800080,
	"red":     0xff0000,
	"teal":    0x008080,
	"white":   0xffffff,
	"yellow":  0xffff00,
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Post a status (story)",
	Long: `Post a status (story).

Who sees it follows the account's status privacy setting (contacts, an
except-list or a share-with list); whatsmeow resolves that audience from the
session's contact store. Upstream labels status sending experimental: it may
not work for large contact lists.

Receipt (default --format json), in the send shape:
  {"message_id":"…","chat_jid":"status@broadcast","timestamp":"…"}`,
}

var statusPostCmd = &cobra.Command{
	Use:   "post [--file <path> | <text>]",
	Short: "Post an image or video status, or a plain text status",
	Long: `Post an image or video status with --file (optional --caption), or a
plain text status from the positional text.

Examples:
  pont status post --file photo.jpg
  pont status post --file clip.mp4 --caption "On the road"
  pont status post "Hello from the terminal"`,
	Args: validateStatusPost,
	RunE: runStatusPost,
}

var statusTextCmd = &cobra.Command{
	Use:   "text <text>",
	Short: "Post a text status, optionally on a background colour",
	Long: `Post a text status. --background takes #RRGGBB or a colour name; the
text colour is then picked for contrast. Without it the status is plain text.

Examples:
  pont status text "Big news"
  pont status text "Big news" --background "#1faa59"
  pont status text "Big news" --background blue`,
	Args: validateStatusText,
	RunE: runStatusText,
}

func init() {
	rootCmd.AddCommand(statusCmd)
	statusCmd.AddCommand(statusPostCmd, statusTextCmd)
	statusPostCmd.Flags().StringVar(&statusFile, "file", "", "Image (jpg, png, gif, webp) or video (mp4, avi, mov) file to post as the status")
	statusPostCmd.Flags().StringVar(&statusCaption, "caption", "", "Caption for the image/video status")
	statusTextCmd.Flags().StringVar(&statusBackground, "background", "", "Background colour: #RRGGBB or a name ("+strings.Join(statusColorNameList(), ", ")+")")
}

// statusSender is the client surface the status commands need, so the
// receipt path is testable without a network connection or a real session
// (messageSender's status counterpart — kept separate so the send commands'
// interface and fake stay untouched).
type statusSender interface {
	SendStatusText(text string, textArgb, backgroundArgb *uint32) (*whatsapp.SendMessageResult, error)
	SendStatusMedia(path, caption string) (*whatsapp.SendMessageResult, error)
}

var withStatusSender = func(fn func(statusSender) error) error {
	return WithConnection(func(_ *store.DB, client *whatsapp.Client) error {
		return fn(client)
	})
}

// validateStatusPost rejects a malformed `status post` before any connection:
// --file (image/video) with an optional --caption, or positional text —
// never both, never neither.
func validateStatusPost(cmd *cobra.Command, args []string) error {
	file, _ := cmd.Flags().GetString("file")
	caption, _ := cmd.Flags().GetString("caption")
	text := strings.TrimSpace(strings.Join(args, " "))
	switch {
	case file != "" && text != "":
		return fmt.Errorf("--file takes its caption with --caption, not as positional text")
	case file != "":
		if whatsapp.StatusMediaKind(file) == "" {
			return fmt.Errorf("--file must be an image (jpg, png, gif, webp) or a video (mp4, avi, mov) for a status, got %q", file)
		}
	case caption != "":
		return fmt.Errorf("--caption needs --file")
	case text == "":
		return fmt.Errorf("requires --file <path> (image or video) or the status text")
	}
	return nil
}

func validateStatusText(cmd *cobra.Command, args []string) error {
	if strings.TrimSpace(strings.Join(args, " ")) == "" {
		return fmt.Errorf("requires the status text")
	}
	// A bad colour is a usage error (exit 2), rejected before any connection.
	background, _ := cmd.Flags().GetString("background")
	_, err := parseStatusBackground(background)
	return err
}

func runStatusPost(cmd *cobra.Command, args []string) error {
	text := strings.Join(args, " ")
	return withStatusSender(func(client statusSender) error {
		if statusFile != "" {
			return outputStatus(client.SendStatusMedia(statusFile, statusCaption))
		}
		return outputStatus(client.SendStatusText(text, nil, nil))
	})
}

func runStatusText(cmd *cobra.Command, args []string) error {
	text := strings.Join(args, " ")
	background, err := parseStatusBackground(statusBackground)
	if err != nil {
		// Unreachable past Args; kept so the colour can never be skipped.
		return err
	}
	var textColour *uint32
	if background != nil {
		textColour = statusUint32(statusTextColour(*background))
	}
	return withStatusSender(func(client statusSender) error {
		return outputStatus(client.SendStatusText(text, textColour, background))
	})
}

// outputStatus prints a receipt only for a status the server accepted — the
// messageSender rule: a nil error alone does not prove the post landed.
func outputStatus(result *whatsapp.SendMessageResult, err error) error {
	if err := validateSendResult(result, err); err != nil {
		return fmt.Errorf("status post failed: %w", err)
	}
	return OutputResult(store.SendResult{
		MessageID: result.MessageID,
		ChatJID:   result.ChatJID,
		Timestamp: result.Timestamp,
	}, fmt.Sprintf("Posted status %s", result.MessageID))
}

// parseStatusBackground resolves a --background value to an opaque ARGB
// colour (0xFFrrggbb) — the packing the schema's backgroundArgb field name
// states (WAWebProtobufsE2E.proto:1159, fixed32), matched by the assertColor
// of Baileys 7.2.0 ('FF' + hex). Empty means "no background": nil, no error.
func parseStatusBackground(s string) (*uint32, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	name := strings.ToLower(s)
	rgb, ok := statusColorNames[name]
	if !ok {
		// Exactly six hex digits (#RRGGBB without the '#').
		hex := strings.TrimPrefix(name, "#")
		parsed, err := strconv.ParseUint(hex, 16, 32)
		if err != nil || len(hex) != 6 {
			return nil, fmt.Errorf("invalid background %q: use #RRGGBB or one of: %s", s, strings.Join(statusColorNameList(), ", "))
		}
		rgb = uint32(parsed)
	}
	argb := uint32(0xff000000) | rgb
	return &argb, nil
}

func statusColorNameList() []string {
	return slices.Sorted(maps.Keys(statusColorNames))
}

// statusTextColour picks black or white — whichever contrasts more with the
// background (WCAG relative luminance) — so the text stays readable.
func statusTextColour(background uint32) uint32 {
	l := relativeLuminance(background)
	// Contrast with white is 1.05 / (l + 0.05); with black, (l + 0.05) / 0.05.
	if 1.05/(l+0.05) >= (l+0.05)/0.05 {
		return 0xffffffff
	}
	return 0xff000000
}

func relativeLuminance(argb uint32) float64 {
	lin := func(c uint32) float64 {
		s := float64(c) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(argb>>16&0xff) + 0.7152*lin(argb>>8&0xff) + 0.0722*lin(argb&0xff)
}

func statusUint32(v uint32) *uint32 { return &v }
