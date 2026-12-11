package whatsapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// A status (story) is an ordinary sender-key message addressed to the status
// broadcast JID. whatsmeow resolves the audience and the sender key itself;
// the caller only supplies the waE2E.Message. Evidence, whatsmeow
// v0.0.0-20261007111105-c386243a72ba:
//
//   - types/jid.go:42   StatusBroadcastJID = NewJID("status", BroadcastServer)
//   - user.go:163-165   "Use SendMessage to types.StatusBroadcastJID to send
//     such messages" (the ephemeral status updates, as opposed to the
//     profile "about" text)
//   - send.go:303,323   the broadcast audience: broadcast.go:21 (status) ->
//     getStatusBroadcastRecipients (broadcast.go:47); the account's own
//     devices are always included (broadcast.go:41-43)
//   - send.go:411-412   sent through sendGroup (send.go:762): sender-key
//     distribution + skmsg, exactly like a group message
//
// The v3 "FB" lane is not an option: SendFBMessage has no BroadcastServer
// case (sendfb.go:149-161 -> ErrUnknownServer), so the consumer-application
// StatusTextMesage cannot be posted from here.

// uploadStatusMedia is the upload boundary of a media status: the same
// whatsmeow call the `send --file` lane makes (SendMedia -> c.WA.Upload,
// messaging.go), which derives the media key and encrypts the bytes before
// they leave the machine. A package-level seam (the cli package's
// withMessageSender pattern): inert in production, replaced by tests so the
// real call site runs offline.
var uploadStatusMedia = func(c *Client, ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return c.WA.Upload(ctx, data, mediaType)
}

// StatusMediaKind reports what `send --file`'s classifier makes of path,
// narrowed to the status lane: "image", "video", or "" for anything a status
// cannot carry (audio, documents, unknown extensions). The CLI uses it to
// reject a file as a usage error before any connection.
func StatusMediaKind(path string) string {
	mediaType, _ := classify(path)
	switch mediaType {
	case whatsmeow.MediaImage:
		return "image"
	case whatsmeow.MediaVideo:
		return "video"
	}
	return ""
}

// SendStatusText posts a text status (story). A plain status carries the
// text alone; textArgb / backgroundArgb style it when given (0xAARRGGBB, the
// textArgb / backgroundArgb fields on ExtendedTextMessage,
// WAWebProtobufsE2E.proto:1158-1159).
func (c *Client) SendStatusText(text string, textArgb, backgroundArgb *uint32) (*SendMessageResult, error) {
	if !c.connected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	msg, err := statusTextMessage(text, textArgb, backgroundArgb)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid status text"}, err
	}

	resp, err := c.send(context.Background(), types.StatusBroadcastJID, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	c.persistOwnSend(resp.ID, types.StatusBroadcastJID.String(), text, "", "", "", resp.Timestamp, false, nil)

	return statusSent(resp), nil
}

// SendStatusMedia posts an image or video status (story) with an optional
// caption. The bytes travel the `send --file` lane: classify -> upload
// (encrypted by whatsmeow) -> an ImageMessage / VideoMessage carrying the
// upload handle.
func (c *Client) SendStatusMedia(path, caption string) (*SendMessageResult, error) {
	if !c.connected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	mediaType, mime := classify(path)
	kind := StatusMediaKind(path)
	if kind == "" {
		err := fmt.Errorf("a status carries image or video files only, %q is a %s", filepath.Base(path), canonicalMediaType(mediaType))
		return &SendMessageResult{Success: false, Message: "unsupported status media"}, err
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "read error"}, err
	}

	up, err := uploadStatusMedia(c, context.Background(), b, mediaType)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "upload failed"}, err
	}

	msg, err := statusMediaMessage(mediaType, mime, caption, &up)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "unsupported status media"}, err
	}

	resp, err := c.send(context.Background(), types.StatusBroadcastJID, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	// The own row keeps the caption as content (store invariant) and the
	// full media reference — the forward lane's rule (ForwardMessage):
	// without key, hashes, direct path and length the row is neither
	// downloadable nor re-forwardable.
	c.persistOwnSend(resp.ID, types.StatusBroadcastJID.String(), caption, kind, up.URL, "", resp.Timestamp, false, &ownSendMedia{
		filename:      filepath.Base(path),
		directPath:    up.DirectPath,
		mediaKey:      up.MediaKey,
		fileSHA256:    up.FileSHA256,
		fileEncSHA256: up.FileEncSHA256,
		fileLength:    up.FileLength,
	})

	return statusSent(resp), nil
}

// statusTextMessage builds a text status: an ExtendedTextMessage (the shape
// the text-status composer sends), optionally carrying the ARGB colours the
// schema exposes on it. No other payload.
func statusTextMessage(text string, textArgb, backgroundArgb *uint32) (*waE2E.Message, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("status text is empty")
	}
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:           protoString(text),
			TextArgb:       textArgb,
			BackgroundArgb: backgroundArgb,
		},
	}, nil
}

// statusMediaMessage builds an image/video status bubble from an upload
// handle — the fields SendMedia sets (messaging.go), minus the reply context
// a status cannot carry.
func statusMediaMessage(mediaType whatsmeow.MediaType, mime, caption string, up *whatsmeow.UploadResponse) (*waE2E.Message, error) {
	switch mediaType {
	case whatsmeow.MediaImage:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Caption:       protoString(caption),
			Mimetype:      protoString(mime),
			URL:           &up.URL,
			DirectPath:    &up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    &up.FileLength,
		}}, nil
	case whatsmeow.MediaVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption:       protoString(caption),
			Mimetype:      protoString(mime),
			URL:           &up.URL,
			DirectPath:    &up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    &up.FileLength,
		}}, nil
	}
	return nil, fmt.Errorf("a status carries image or video files only, not %s", canonicalMediaType(mediaType))
}

// statusSent turns the server receipt into the send-result shape the CLI
// prints; the chat is always the status broadcast.
func statusSent(resp whatsmeow.SendResponse) *SendMessageResult {
	return &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("posted status to %s", types.StatusBroadcastJID.String()),
		MessageID: resp.ID,
		ChatJID:   types.StatusBroadcastJID.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}
}
