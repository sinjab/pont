package whatsapp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"

	"go.mau.fi/whatsmeow"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"github.com/sinjab/pont/internal/store"
)

// SendMessageResult represents the result of sending a WhatsApp message.
type SendMessageResult struct {
	Success   bool
	Message   string
	MessageID string
	// CaptionMessageID is set when a caption was delivered as a
	// separate text message (audio lane: AudioMessage has no caption
	// field in the protocol, so pont sends the caption right after
	// the audio bubble instead of silently dropping it).
	CaptionMessageID string
	ChatJID          string
	Timestamp        string
}

// DownloadMediaResult represents the result of downloading media from WhatsApp.
type DownloadMediaResult struct {
	Success   bool
	MediaType string
	Filename  string
	Path      string
}

// SendText sends a text message to a JID or phone number string (without +) or group JID.
// If replyToMessageID is provided, sends as a quoted reply.
func (c *Client) SendText(recipient, text, replyToMessageID string) (*SendMessageResult, error) {
	if !c.WA.IsConnected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	jid, err := parseRecipient(recipient)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid recipient"}, err
	}

	msg := &waE2E.Message{}

	if replyToMessageID != "" {
		quotedMsg, err := c.buildQuotedMessage(replyToMessageID, jid.String())
		if err != nil {
			return &SendMessageResult{Success: false, Message: "failed to build quote"}, err
		}

		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{
			Text:        protoString(text),
			ContextInfo: quotedMsg,
		}
	} else {
		msg.Conversation = protoString(text)
	}

	resp, err := c.sendMessageIdempotent(context.Background(), jid, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	c.persistOwnSend(resp.ID, jid.String(), text, "", "", replyToMessageID, resp.Timestamp, false, nil)

	return &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("sent to %s", recipient),
		MessageID: resp.ID,
		ChatJID:   jid.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}, nil
}

// SendMedia sends an image/video/document/audio with optional caption.
// If replyToMessageID is provided, sends as a quoted reply.
func (c *Client) SendMedia(recipient, path, caption, replyToMessageID string) (*SendMessageResult, error) {
	if !c.WA.IsConnected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	jid, err := parseRecipient(recipient)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid recipient"}, err
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "read error"}, err
	}

	mediaType, mime := classify(path)
	up, err := c.WA.Upload(context.Background(), b, mediaType)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "upload failed"}, err
	}

	m := &waE2E.Message{}
	base := filepath.Base(path)

	// Audio messages (voice-note bubbles) carry no caption field in the
	// WhatsApp protocol; a --caption on the audio lane is delivered as a
	// separate text message right after the audio instead of being
	// silently dropped (fix Oct 14 2026; previously the caption vanished).
	followUpCaption := ""
	if mediaType == whatsmeow.MediaAudio && caption != "" {
		followUpCaption = caption
	}

	var quotedCtx *waE2E.ContextInfo
	if replyToMessageID != "" {
		quotedCtx, err = c.buildQuotedMessage(replyToMessageID, jid.String())
		if err != nil {
			return &SendMessageResult{Success: false, Message: "failed to build quote"}, err
		}
	}

	switch mediaType {
	case whatsmeow.MediaImage:
		m.ImageMessage = &waE2E.ImageMessage{
			Caption:       protoString(caption),
			Mimetype:      protoString(mime),
			URL:           &up.URL,
			DirectPath:    &up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    &up.FileLength,
			ContextInfo:   quotedCtx,
		}
	case whatsmeow.MediaVideo:
		m.VideoMessage = &waE2E.VideoMessage{
			Caption:       protoString(caption),
			Mimetype:      protoString(mime),
			URL:           &up.URL,
			DirectPath:    &up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    &up.FileLength,
			ContextInfo:   quotedCtx,
		}
	case whatsmeow.MediaDocument:
		m.DocumentMessage = &waE2E.DocumentMessage{
			Title:         protoString(base),
			FileName:      protoString(base),
			Caption:       protoString(caption),
			Mimetype:      protoString(mime),
			URL:           &up.URL,
			DirectPath:    &up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    &up.FileLength,
			ContextInfo:   quotedCtx,
		}
	case whatsmeow.MediaAudio:
		if !isOgg(path) {
			cpath, err := ConvertToOpusOgg(path)
			if err != nil {
				return &SendMessageResult{Success: false, Message: "conversion failed"}, err
			}
			defer func() { _ = os.Remove(cpath) }()

			b2, err := os.ReadFile(cpath)
			if err != nil {
				return &SendMessageResult{Success: false, Message: "read converted"}, err
			}

			up2, err := c.WA.Upload(context.Background(), b2, whatsmeow.MediaAudio)
			if err != nil {
				return &SendMessageResult{Success: false, Message: "upload converted"}, err
			}

			dur, waveform, _ := AnalyzeOggOpus(b2)
			m.AudioMessage = &waE2E.AudioMessage{
				Mimetype:      protoString("audio/ogg; codecs=opus"),
				URL:           &up2.URL,
				DirectPath:    &up2.DirectPath,
				MediaKey:      up2.MediaKey,
				FileEncSHA256: up2.FileEncSHA256,
				FileSHA256:    up2.FileSHA256,
				FileLength:    &up2.FileLength,
				Seconds:       protoUint32(dur),
				PTT:           protoBool(true),
				Waveform:      waveform,
				ContextInfo:   quotedCtx,
			}
		} else {
			dur, waveform, _ := AnalyzeOggOpus(b)
			m.AudioMessage = &waE2E.AudioMessage{
				Mimetype:      protoString(mime),
				URL:           &up.URL,
				DirectPath:    &up.DirectPath,
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    &up.FileLength,
				Seconds:       protoUint32(dur),
				PTT:           protoBool(true),
				Waveform:      waveform,
				ContextInfo:   quotedCtx,
			}
		}
	}

	resp, err := c.sendMessageIdempotent(context.Background(), jid, m)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	result := &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("sent media to %s", recipient),
		MessageID: resp.ID,
		ChatJID:   jid.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}

	// Self-persist the media row. Audio captions ride their own follow-up
	// text message, so the audio row itself carries no content.
	mediaContent := caption
	if followUpCaption != "" {
		mediaContent = ""
	}
	c.persistOwnSend(resp.ID, jid.String(), mediaContent, canonicalMediaType(mediaType), up.URL, replyToMessageID, resp.Timestamp, false, nil)

	if followUpCaption != "" {
		txt := &waE2E.Message{Conversation: protoString(followUpCaption)}
		cresp, cerr := c.sendMessageIdempotent(context.Background(), jid, txt)
		if cerr == nil {
			c.persistOwnSend(cresp.ID, jid.String(), followUpCaption, "", "", "", cresp.Timestamp, false, nil)
		}
		return completeMediaCaption(result, recipient, cresp, cerr)
	}

	return result, nil
}

func completeMediaCaption(result *SendMessageResult, recipient string, resp whatsmeow.SendResponse, err error) (*SendMessageResult, error) {
	if err == nil {
		_, err = validateSendResponse(resp)
	}
	if err != nil {
		result.Success = false
		result.Message = fmt.Sprintf(
			"sent media %s to %s, but caption follow-up failed (audio bubbles carry no caption field)",
			result.MessageID, recipient)
		return result, fmt.Errorf("%s: %w", result.Message, err)
	}
	result.CaptionMessageID = resp.ID
	result.Message = fmt.Sprintf(
		"sent media to %s (caption delivered as separate text message %s — audio bubbles carry no caption field)",
		recipient, resp.ID)
	return result, nil
}

// ForwardMessage forwards a message to a recipient.
// forwardSource is the row a forward re-sends. Every nullable column is
// coalesced: rows this process persists (persistOwnSend) leave
// content/file_length/media metadata NULL for text sends, and scanning SQL
// NULL into a uint64/string fails — which ForwardMessage used to misreport
// as "message not found" (consult 25072D24 §2.1, Dec 2 2026: forwarding
// any self-persisted row crashed).
type forwardSource struct {
	content, mediaType, filename, url, directPath string
	mediaKey, fileSHA256, fileEncSHA256           []byte
	fileLength                                    uint64
	mediaKeyTimestamp                             int64
}

// loadForwardSource reads the source row for a forward. Extracted from
// ForwardMessage so the exact SELECT a chained forward runs is testable
// without a live client.
func loadForwardSource(db *store.DB, messageID, fromChatJID string) (*forwardSource, error) {
	var src forwardSource
	row := db.Messages.QueryRow(`
		SELECT COALESCE(content, ''), COALESCE(media_type, ''), COALESCE(filename, ''), COALESCE(url, ''),
		       COALESCE(direct_path, ''), COALESCE(media_key_timestamp, 0),
		       media_key, file_sha256, file_enc_sha256, COALESCE(file_length, 0)
		FROM messages WHERE id = ? AND chat_jid = ?
	`, messageID, fromChatJID)
	if err := row.Scan(&src.content, &src.mediaType, &src.filename, &src.url, &src.directPath, &src.mediaKeyTimestamp,
		&src.mediaKey, &src.fileSHA256, &src.fileEncSHA256, &src.fileLength); err != nil {
		return nil, err
	}
	return &src, nil
}

func (c *Client) ForwardMessage(recipient, messageID, fromChatJID string) (*SendMessageResult, error) {
	if !c.connected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	toJID, err := parseRecipient(recipient)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid recipient"}, err
	}

	// Query original message content + media metadata.
	src, err := loadForwardSource(c.Store, messageID, fromChatJID)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "message not found"}, err
	}
	content, mediaType, filename, url, directPath := src.content, src.mediaType, src.filename, src.url, src.directPath
	mediaKey, fileSHA256, fileEncSHA256, fileLength, mediaKeyTimestamp := src.mediaKey, src.fileSHA256, src.fileEncSHA256, src.fileLength, src.mediaKeyTimestamp

	// Media forward (v2.4.3): reference-forward the ORIGINAL media — the
	// stored url, TRUE direct-path (migration v5), media key and hashes
	// are re-sent as-is, the way official clients forward (no
	// re-download, no re-upload; instant even for large media). The
	// bubble carries the WhatsApp "Forwarded" label via ContextInfo.
	// Media captions live in `content`.
	//
	// NEVER synthesize a direct-path from the URL (v2.4.2 law, proven
	// Oct 25 2026): stripping the URL's ?oh= auth token produces an
	// invalid reference that directPath-first clients (Android) cannot
	// download — permanent "Couldn't download / ask that it be resent".
	// Rows captured before v5 have no stored direct-path and forward
	// URL-ONLY (DirectPath empty; clients fetch via the signed URL).
	var msg *waE2E.Message
	var summary string
	if mediaType != "" {
		if mediaType == "sticker" {
			return &SendMessageResult{Success: false, Message: "sticker forwarding not supported"}, fmt.Errorf("sticker forwarding not supported")
		}
		if url == "" || len(mediaKey) == 0 || len(fileSHA256) == 0 || len(fileEncSHA256) == 0 || fileLength == 0 {
			return &SendMessageResult{Success: false, Message: "incomplete media info"}, fmt.Errorf("incomplete media info for %s (message predates media metadata capture — re-sync, or download and re-send manually)", messageID)
		}

		_, mime := classify(filename)
		var fwdDirectPath *string // nil = URL-only forward (pre-v5 rows)
		if directPath != "" {
			fwdDirectPath = protoString(directPath)
		}
		var fwdKeyTS *int64
		if mediaKeyTimestamp != 0 {
			fwdKeyTS = protoInt64(mediaKeyTimestamp)
		}
		fwdCtx := &waE2E.ContextInfo{
			IsForwarded:     protoBool(true),
			ForwardingScore: protoUint32(1),
		}

		m := &waE2E.Message{}
		switch classifyToWA(mediaType) {
		case whatsmeow.MediaImage:
			m.ImageMessage = &waE2E.ImageMessage{
				Caption:           protoString(content),
				Mimetype:          protoString(mime),
				URL:               protoString(url),
				DirectPath:        fwdDirectPath,
				MediaKey:          mediaKey,
				MediaKeyTimestamp: fwdKeyTS,
				FileEncSHA256:     fileEncSHA256,
				FileSHA256:        fileSHA256,
				FileLength:        &fileLength,
				ContextInfo:       fwdCtx,
			}
		case whatsmeow.MediaVideo:
			m.VideoMessage = &waE2E.VideoMessage{
				Caption:           protoString(content),
				Mimetype:          protoString(mime),
				URL:               protoString(url),
				DirectPath:        fwdDirectPath,
				MediaKey:          mediaKey,
				MediaKeyTimestamp: fwdKeyTS,
				FileEncSHA256:     fileEncSHA256,
				FileSHA256:        fileSHA256,
				FileLength:        &fileLength,
				ContextInfo:       fwdCtx,
			}
		case whatsmeow.MediaDocument:
			title := filename
			if title == "" {
				title = "Document"
			}
			m.DocumentMessage = &waE2E.DocumentMessage{
				Title:             protoString(title),
				FileName:          protoString(title),
				Caption:           protoString(content),
				Mimetype:          protoString(mime),
				URL:               protoString(url),
				DirectPath:        fwdDirectPath,
				MediaKey:          mediaKey,
				MediaKeyTimestamp: fwdKeyTS,
				FileEncSHA256:     fileEncSHA256,
				FileSHA256:        fileSHA256,
				FileLength:        &fileLength,
				ContextInfo:       fwdCtx,
			}
		case whatsmeow.MediaAudio:
			// Voice notes are Opus-in-OGG on WhatsApp; seconds/waveform are
			// not persisted in the store, so the forwarded bubble plays fine
			// without a duration chip.
			m.AudioMessage = &waE2E.AudioMessage{
				Mimetype:          protoString("audio/ogg; codecs=opus"),
				URL:               protoString(url),
				DirectPath:        fwdDirectPath,
				MediaKey:          mediaKey,
				MediaKeyTimestamp: fwdKeyTS,
				FileEncSHA256:     fileEncSHA256,
				FileSHA256:        fileSHA256,
				FileLength:        &fileLength,
				PTT:               protoBool(true),
				ContextInfo:       fwdCtx,
			}
		default:
			return &SendMessageResult{Success: false, Message: "unsupported media type"}, fmt.Errorf("unsupported media type %q", mediaType)
		}

		msg = m
		summary = fmt.Sprintf("forwarded %s to %s", mediaType, recipient)
	} else {
		// Text forward: ExtendedTextMessage (not bare Conversation) so the
		// bubble can carry ContextInfo — the WhatsApp "Forwarded" label,
		// same as the media path above. Bare Conversation sends render
		// label-less (proven 2026-10-21: text forwards arrived looking
		// like original messages).
		msg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: protoString(content),
				ContextInfo: &waE2E.ContextInfo{
					IsForwarded:     protoBool(true),
					ForwardingScore: protoUint32(1),
				},
			},
		}
		summary = fmt.Sprintf("forwarded to %s", recipient)
	}

	resp, err := c.send(context.Background(), toJID, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	// Persist the full media reference, not just type+url: without key,
	// hashes, direct path and length the forwarded row can itself be
	// neither downloaded nor forwarded again (consult 3/3).
	var media *ownSendMedia
	if mediaType != "" {
		media = &ownSendMedia{filename: filename, directPath: directPath, mediaKeyTimestamp: mediaKeyTimestamp,
			mediaKey: mediaKey, fileSHA256: fileSHA256, fileEncSHA256: fileEncSHA256, fileLength: fileLength}
	}
	c.persistOwnSend(resp.ID, toJID.String(), content, mediaType, url, "", resp.Timestamp, true, media)

	return &SendMessageResult{
		Success:   true,
		Message:   summary,
		MessageID: resp.ID,
		ChatJID:   toJID.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}, nil
}

// SendReaction sends a reaction to a message.
func (c *Client) SendReaction(chatJID, messageID, emoji string, remove bool) (*SendMessageResult, error) {
	if !c.WA.IsConnected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	jid, err := parseRecipient(chatJID)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid chat JID"}, err
	}

	// Get the sender of the original message for the reaction target
	var sender string
	var isFromMe bool
	row := c.Store.Messages.QueryRow(`SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?`, messageID, chatJID)
	if err := row.Scan(&sender, &isFromMe); err != nil {
		return &SendMessageResult{Success: false, Message: "message not found"}, err
	}

	reactionText := emoji
	if remove {
		reactionText = ""
	}

	// Build the reaction via whatsmeow's canonical builders (BuildReaction +
	// BuildMessageKey) for exact upstream parity. Our previous hand-rolled
	// key was wrong for 1:1 chats: it carried a Participant (canonical sets
	// that ONLY for group chats) and omitted SenderTimestampMS — reactions
	// went out with clean receipts + watcher journal events, but the server
	// silently dropped them (proven Oct 9 + Oct 14-15 2026, 1:1 LID chat;
	// upstream BuildMessageKey: user-server chats take NO Participant).
	//
	// Canonical sender semantics: empty JID = own message (FromMe=true);
	// the original author's JID = someone else's (FromMe=false; Participant
	// set by BuildMessageKey for non-user servers only, i.e. groups).
	var senderJID types.JID
	if !isFromMe {
		if strings.HasSuffix(chatJID, "@g.us") {
			// Store's sender column holds bare LID digits for group senders.
			senderJID = types.NewJID(sender, types.HiddenUserServer)
		} else {
			senderJID = jid // the 1:1 peer
		}
	}

	msg := c.WA.BuildReaction(jid, senderJID, messageID, reactionText)

	resp, err := c.sendMessageIdempotent(context.Background(), jid, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	action := "reacted"
	if remove {
		action = "removed reaction"
	}

	return &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("%s to message %s", action, messageID),
		MessageID: resp.ID,
		ChatJID:   jid.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}, nil
}

// RevokeMessage deletes a message for everyone by sending a revoke
// protocol message wrapping the target message key.
func (c *Client) RevokeMessage(chatJID, messageID string) (*SendMessageResult, error) {
	if !c.WA.IsConnected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	jid, err := parseRecipient(chatJID)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid chat JID"}, err
	}

	var sender string
	var isFromMe bool
	row := c.Store.Messages.QueryRow(`SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?`, messageID, chatJID)
	if err := row.Scan(&sender, &isFromMe); err != nil {
		// CLI-sent messages can be absent from the store; revoking our
		// own send is the default use case, so assume FromMe.
		isFromMe = true
	}

	msg := &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{
			Key: &waCommon.MessageKey{
				RemoteJID: protoString(chatJID),
				FromMe:    protoBool(isFromMe),
				ID:        protoString(messageID),
			},
			Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		},
	}

	resp, err := c.sendMessageIdempotent(context.Background(), jid, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	return &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("deleted message %s", messageID),
		MessageID: resp.ID,
		ChatJID:   jid.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}, nil
}

// PinMessage pins (or unpins, when unpin is true) a message in a chat for
// everyone via the top-level PinInChatMessage protocol payload; whatsmeow's
// send path maps it to the wire's edit=2 attribute (getEditAttribute). Pin
// duration is server-defaulted: the PinInChatMessage proto carries only
// Key/Type/SenderTimestampMS, no duration field. whatsmeow has no BuildPin
// helper, so the payload is assembled here following BuildReaction's
// canonical shape (BuildMessageKey + SenderTimestampMS) for upstream parity.
func (c *Client) PinMessage(chatJID, messageID string, unpin bool) (*SendMessageResult, error) {
	if !c.WA.IsConnected() {
		return &SendMessageResult{Success: false, Message: "not connected"}, fmt.Errorf("not connected")
	}

	jid, err := parseRecipient(chatJID)
	if err != nil {
		return &SendMessageResult{Success: false, Message: "invalid chat JID"}, err
	}

	// Same canonical sender semantics as reactions: empty JID = our own
	// message (FromMe=true); the original author's JID = someone else's
	// (FromMe=false, Participant set by BuildMessageKey for groups only).
	// A row absent from the store (CLI-sent, un-persisted) defaults to our
	// own, same fallback as revoke.
	var sender string
	var isFromMe bool
	row := c.Store.Messages.QueryRow(`SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?`, messageID, chatJID)
	if err := row.Scan(&sender, &isFromMe); err != nil {
		isFromMe = true
	}

	var senderJID types.JID
	if !isFromMe {
		if strings.HasSuffix(chatJID, "@g.us") {
			// Store's sender column holds bare LID digits for group senders.
			senderJID = types.NewJID(sender, types.HiddenUserServer)
		} else {
			senderJID = jid // the 1:1 peer
		}
	}

	pinType := waE2E.PinInChatMessage_PIN_FOR_ALL
	if unpin {
		pinType = waE2E.PinInChatMessage_UNPIN_FOR_ALL
	}

	msg := &waE2E.Message{
		PinInChatMessage: &waE2E.PinInChatMessage{
			Key:               c.WA.BuildMessageKey(jid, senderJID, messageID),
			Type:              pinType.Enum(),
			SenderTimestampMS: protoInt64(time.Now().UnixMilli()),
		},
	}

	resp, err := c.sendMessageIdempotent(context.Background(), jid, msg)
	if err != nil {
		return &SendMessageResult{Success: false, Message: err.Error()}, err
	}

	action := "pinned"
	if unpin {
		action = "unpinned"
	}

	return &SendMessageResult{
		Success:   true,
		Message:   fmt.Sprintf("%s message %s", action, messageID),
		MessageID: resp.ID,
		ChatJID:   jid.String(),
		Timestamp: resp.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}, nil
}

// DownloadMedia looks up media from DB and downloads via whatsmeow.
func (c *Client) DownloadMedia(messageID, chatJID string) (*DownloadMediaResult, error) {
	var mediaType, filename, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64

	row := c.Store.Messages.QueryRow("SELECT media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length FROM messages WHERE id = ? AND chat_jid = ?", messageID, chatJID)
	if err := row.Scan(&mediaType, &filename, &url, &mediaKey, &fileSHA256, &fileEncSHA256, &fileLength); err != nil {
		return &DownloadMediaResult{Success: false}, err
	}

	filename = uniqueMediaFilename(filename, messageID)

	if mediaType == "" || url == "" || len(mediaKey) == 0 || len(fileSHA256) == 0 || len(fileEncSHA256) == 0 || fileLength == 0 {
		return &DownloadMediaResult{Success: false}, fmt.Errorf("incomplete media info")
	}

	dp := extractDirectPathFromURL(url)

	// URL-first route (proven Sep 29 2026): WhatsApp servers 403 the
	// media-conn directPath route after the protocol update, while the
	// per-message signed URL (with its oh= token) still serves 200 to a
	// plain HTTPS GET with browser Origin/Referer headers. Try the URL
	// route first; fall back to the whatsmeow directPath route.
	if url != "" && len(mediaKey) > 0 {
		if data, err := c.downloadViaURL(url, mediaKey, classifyToWA(mediaType), fileLength, fileSHA256); err == nil {
			outPath, err2 := c.writeMediaFile(chatJID, filename, data)
			if err2 != nil {
				return &DownloadMediaResult{Success: false}, err2
			}
			return &DownloadMediaResult{
				Success:   true,
				MediaType: mediaType,
				Filename:  filename,
				Path:      outPath,
			}, nil
		}
	}

	dm := &downloadable{
		URL:           url,
		DirectPath:    dp,
		MediaKey:      mediaKey,
		FileLength:    fileLength,
		FileSHA256:    fileSHA256,
		FileEncSHA256: fileEncSHA256,
		MediaType:     classifyToWA(mediaType),
	}

	data, err := c.WA.Download(context.Background(), dm)
	if err != nil {
		return &DownloadMediaResult{Success: false}, err
	}

	outDir := filepath.Join(c.BaseDir, strings.ReplaceAll(chatJID, ":", "_"))
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return &DownloadMediaResult{Success: false}, err
	}

	out := filepath.Join(outDir, filename)
	if err := os.WriteFile(out, data, fs.FileMode(0644)); err != nil {
		return &DownloadMediaResult{Success: false}, err
	}

	abs, _ := filepath.Abs(out)
	return &DownloadMediaResult{
		Success:   true,
		MediaType: mediaType,
		Filename:  filename,
		Path:      abs,
	}, nil
}

// writeMediaFile persists already-decrypted media bytes for a chat.
func (c *Client) writeMediaFile(chatJID, filename string, data []byte) (string, error) {
	outDir := filepath.Join(c.BaseDir, strings.ReplaceAll(chatJID, ":", "_"))
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", err
	}
	out := filepath.Join(outDir, filename)
	if err := os.WriteFile(out, data, fs.FileMode(0644)); err != nil {
		return "", err
	}
	abs, _ := filepath.Abs(out)
	return abs, nil
}

// downloadViaURL fetches media over the per-message signed URL and decrypts
// it locally (URL route kept working after the Sep 2026 media-conn 403s).
// Mirrors whatsmeow's key derivation and media format:
// keys = HKDF-SHA256(mediaKey, nil, mediaType, 112) → iv|cipherKey|macKey;
// body = AES-CBC ciphertext || HMAC-SHA256(macKey, iv+ciphertext)[:10].
func (c *Client) downloadViaURL(url string, mediaKey []byte, mediaType whatsmeow.MediaType, fileLength uint64, fileSHA256 []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Origin", "https://web.whatsapp.com")
	req.Header.Set("Referer", "https://web.whatsapp.com/")
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			c.Logger.Warn("media url download: body close failed", "error", cerr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("url download status %d", resp.StatusCode)
	}
	file, err := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	if err != nil {
		return nil, err
	}

	keys := make([]byte, 112)
	krd := hkdf.New(sha256.New, mediaKey, nil, []byte(mediaType))
	if _, err := io.ReadFull(krd, keys); err != nil {
		return nil, err
	}
	iv, cipherKey, macKey := keys[:16], keys[16:48], keys[48:80]

	if len(file) <= 10 {
		return nil, fmt.Errorf("media too short")
	}
	ciphertext, mac := file[:len(file)-10], file[len(file)-10:]
	h := hmac.New(sha256.New, macKey)
	h.Write(iv)
	h.Write(ciphertext)
	if !hmac.Equal(h.Sum(nil)[:10], mac) {
		return nil, fmt.Errorf("media hmac mismatch")
	}

	block, err := aes.NewCipher(cipherKey)
	if err != nil {
		return nil, err
	}
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext not block aligned")
	}
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)

	// strip PKCS#7 padding (final block holds 1..16 bytes of pad)
	pad := int(plaintext[len(plaintext)-1])
	if pad <= 0 || pad > 16 || pad > len(plaintext) {
		return nil, fmt.Errorf("invalid padding")
	}
	plaintext = plaintext[:len(plaintext)-pad]

	if fileLength > 0 && uint64(len(plaintext)) != fileLength {
		return nil, fmt.Errorf("length mismatch: got %d want %d", len(plaintext), fileLength)
	}
	if len(fileSHA256) == sha256.Size {
		if sum := sha256.Sum256(plaintext); sum != *(*[sha256.Size]byte)(fileSHA256) {
			return nil, fmt.Errorf("sha256 mismatch")
		}
	}
	return plaintext, nil
}

// protoString returns a pointer to a string (for protobuf).
func protoString(s string) *string { return &s }

// protoBool returns a pointer to a bool (for protobuf).
func protoBool(b bool) *bool { return &b }

// protoUint32 returns a pointer to a uint32 (for protobuf).
func protoUint32(u uint32) *uint32 { return &u }

// protoInt64 returns a pointer to an int64 (for protobuf — media_key_timestamp).
func protoInt64(i int64) *int64 { return &i }

// parseRecipient parses a recipient string (phone or JID) into a types.JID.
func parseRecipient(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	return types.JID{User: recipient, Server: "s.whatsapp.net"}, nil
}

// connected reports whether the WhatsApp client is up. Seam-friendly:
// tests set isConnectedFn or leave WA nil.
func (c *Client) connected() bool {
	if c.isConnectedFn != nil {
		return c.isConnectedFn()
	}
	return c.WA != nil && c.WA.IsConnected()
}

// send routes through the test seam when set, else the real idempotent send.
func (c *Client) send(ctx context.Context, jid types.JID, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	if c.sendMessage != nil {
		return c.sendMessage(ctx, jid, msg)
	}
	return c.sendMessageIdempotent(ctx, jid, msg)
}

// ownSendMedia carries the media reference for a row this client sent, so
// the persisted row is downloadable and re-forwardable exactly like an
// ingested one. Nil for text sends.
type ownSendMedia struct {
	filename, directPath                string
	mediaKeyTimestamp                   int64
	mediaKey, fileSHA256, fileEncSHA256 []byte
	fileLength                          uint64
}

// canonicalMediaType maps a whatsmeow MediaType to the store's vocabulary.
// whatsmeow's constants are encryption KEY STRINGS ("WhatsApp Image Keys"),
// not display types; persisting them verbatim produced rows like
// "whatsapp document keys" (36 live rows at the time of the fix). The
// canonical set is extractMediaInfo's (helpers.go). An unknown value passes
// through unchanged so a future type is never silently relabelled.
func canonicalMediaType(mt whatsmeow.MediaType) string {
	switch mt {
	case whatsmeow.MediaImage:
		return "image"
	case whatsmeow.MediaVideo:
		return "video"
	case whatsmeow.MediaAudio:
		return "audio"
	case whatsmeow.MediaDocument:
		return "document"
	}
	return string(mt)
}

// persistOwnSend writes the row for a message this client just sent, so
// our own sends exist in the store (quote lookups on our own receipts,
// round verification, local greppability). Best-effort by design: a
// store failure never fails a send WhatsApp already accepted. Idempotent
// on the (id, chat_jid) primary key — the retry path reuses ids.
func (c *Client) persistOwnSend(id, chatJID, content, mediaType, url, replyToID string, ts time.Time, isForwarded bool, media *ownSendMedia) {
	if id == "" || chatJID == "" || c.Store == nil {
		return
	}
	sender := ""
	if c.WA != nil && c.WA.Store != nil && c.WA.Store.ID != nil {
		sender = c.WA.Store.ID.User
	}
	// Unknown is NULL, never '' — the read side sees through it
	// (COALESCE(NULLIF(sender_name, ''), l.name)).
	senderName := nullableName(c.Store.ResolveSenderName(sender))
	// messages.chat_jid has a FOREIGN KEY to chats(jid) and the store opens
	// with _foreign_keys=on. A send to a chat not yet in chats (a new
	// contact, or a phone JID whose thread lives under @lid) would fail the
	// INSERT and silently lose the row — the gap this persistence exists to
	// close. Upsert the chat first, exactly as ingest does (sync.go).
	if _, err := c.Store.Messages.Exec(`INSERT INTO chats (jid, name, last_message_time) VALUES (?, '', ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
			last_message_time = excluded.last_message_time`, chatJID, ts); err != nil {
		c.Logger.Warn("failed to upsert chat for own send", "jid", chatJID, "err", err)
	}
	// Media reference columns: written when a reference is supplied, else
	// NULL — the same shape ingest leaves for text rows.
	var mFilename, mDirectPath, mKeyTS, mKey, mSha, mEncSha, mLen any
	if media != nil {
		mFilename, mDirectPath, mKeyTS, mKey, mSha, mEncSha, mLen = media.filename, media.directPath, media.mediaKeyTimestamp, media.mediaKey, media.fileSHA256, media.fileEncSHA256, media.fileLength
	}
	if _, err := c.Store.Messages.Exec(`INSERT INTO messages
		(id, chat_jid, sender, sender_name, content, timestamp, is_from_me, media_type, url, reply_to_id, is_forwarded,
		 filename, direct_path, media_key_timestamp, media_key, file_sha256, file_enc_sha256, file_length)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, chat_jid) DO UPDATE SET
			timestamp = excluded.timestamp,
			content = CASE WHEN excluded.content != '' THEN excluded.content ELSE messages.content END,
			media_type = CASE WHEN excluded.media_type IS NOT NULL AND excluded.media_type != '' THEN excluded.media_type ELSE messages.media_type END,
			url = CASE WHEN excluded.url != '' THEN excluded.url ELSE messages.url END,
			reply_to_id = CASE WHEN excluded.reply_to_id != '' THEN excluded.reply_to_id ELSE messages.reply_to_id END,
			is_forwarded = excluded.is_forwarded,
			filename = COALESCE(excluded.filename, messages.filename),
			direct_path = COALESCE(excluded.direct_path, messages.direct_path),
			media_key_timestamp = COALESCE(excluded.media_key_timestamp, messages.media_key_timestamp),
			media_key = COALESCE(excluded.media_key, messages.media_key),
			file_sha256 = COALESCE(excluded.file_sha256, messages.file_sha256),
			file_enc_sha256 = COALESCE(excluded.file_enc_sha256, messages.file_enc_sha256),
			file_length = COALESCE(excluded.file_length, messages.file_length)`,
		id, chatJID, sender, senderName, content, ts, mediaType, url, replyToID, isForwarded,
		mFilename, mDirectPath, mKeyTS, mKey, mSha, mEncSha, mLen); err != nil {
		if c.Logger != nil {
			c.Logger.Warn("self-persist failed for sent message", "id", id, "chat_jid", chatJID, "err", err)
		}
	}
}

// buildQuotedMessage fetches the message being replied to and constructs a ContextInfo.
func (c *Client) buildQuotedMessage(messageID, chatJID string) (*waE2E.ContextInfo, error) {
	var sender, content string
	var isFromMe bool
	var mediaType *string

	row := c.Store.Messages.QueryRow(`
		SELECT sender, content, is_from_me, media_type
		FROM messages
		WHERE id = ? AND chat_jid = ?
	`, messageID, chatJID)

	err := row.Scan(&sender, &content, &isFromMe, &mediaType)
	if err != nil {
		return nil, fmt.Errorf("failed to find quoted message: %w", err)
	}

	participantJID := ""
	if strings.HasSuffix(chatJID, "@g.us") {
		resolved := c.resolveParticipantJIDForGroup(sender, chatJID)
		if resolved != "" {
			participantJID = resolved
		}
	} else {
		// 1:1 chat: WhatsApp needs ContextInfo.Participant set to the
		// quoted message's sender for the quote to render as a reply.
		// For our own messages that is the client's own JID; for the
		// counterparty's messages it is the chat JID itself.
		if isFromMe {
			if c.WA != nil && c.WA.Store != nil && c.WA.Store.ID != nil {
				participantJID = c.WA.Store.ID.User + "@s.whatsapp.net"
			}
		} else {
			participantJID = chatJID
		}
	}

	quotedMsg := &waE2E.Message{}
	quotedMsg.Conversation = protoString(quotedPreviewText(derefString(mediaType), content))

	ctx := &waE2E.ContextInfo{
		StanzaID:      protoString(messageID),
		QuotedMessage: quotedMsg,
	}

	if participantJID != "" {
		ctx.Participant = protoString(participantJID)
	}

	return ctx, nil
}

// resolveParticipantJID resolves a sender identifier (which may be a LID user part,
// a phone number, or a full JID) to a proper phone-based JID for use in
// ContextInfo.Participant. WhatsApp requires the phone JID (user@s.whatsapp.net)
// for quoted replies in group chats to display the sender name correctly.
func (c *Client) resolveParticipantJID(sender string) (string, bool) {
	// If sender already contains @, it may be a full JID or LID JID
	if strings.Contains(sender, "@") {
		parsed, err := types.ParseJID(sender)
		if err != nil {
			return sender, false
		}
		// If it's already a phone-based JID, use it directly
		if parsed.Server == "s.whatsapp.net" {
			return sender, true
		}
		// If it's a LID JID, extract the user part and try to resolve
		sender = parsed.User
	}

	// ALWAYS check lid_mappings first. LIDs are numeric and overlap with phone
	// number ranges (both 7-15 digits), so we can't distinguish by format alone.
	if c.Store != nil {
		if phone, _, found := c.Store.GetLIDMapping(sender); found && phone != "" {
			if !strings.Contains(phone, "@") {
				return phone + "@s.whatsapp.net", true
			}
			return phone, true
		}
	}

	// Not found in LID mappings. It might be a real phone number,
	// or an unmapped LID. Return it but signal unresolved.
	return sender + "@s.whatsapp.net", false
}

// resolveParticipantJIDForGroup resolves the sender to a phone JID, fetching
// group info from WhatsApp if needed to populate LID mappings.
func (c *Client) resolveParticipantJIDForGroup(sender, groupJID string) string {
	// First try the fast path
	result, resolved := c.resolveParticipantJID(sender)

	if !resolved {
		// Not found in LID mappings. Fetch group info to populate them.
		groupParsed, err := types.ParseJID(groupJID)
		if err == nil {
			if info, err := c.WA.GetGroupInfo(context.Background(), groupParsed); err == nil {
				for _, p := range info.Participants {
					if !p.LID.IsEmpty() {
						if !p.PhoneNumber.IsEmpty() {
							_ = c.Store.StoreLIDMapping(p.LID.User, p.PhoneNumber.User, "")
						} else if !p.JID.IsEmpty() && p.JID.Server == "s.whatsapp.net" {
							_ = c.Store.StoreLIDMapping(p.LID.User, p.JID.User, "")
						}
					}
				}
			}
		}
		// Retry after populating mappings
		result, _ = c.resolveParticipantJID(sender)
	}

	return result
}

// quotedPreviewText renders the quoted-message preview for an outgoing
// reply: captioned media keeps its caption (the emoji alone loses the
// message's text — caption consult R1, codex), caption-less media gets
// the emoji placeholder, text passes through.
func quotedPreviewText(mediaType, content string) string {
	switch {
	case mediaType != "" && content != "":
		return getMediaEmoji(mediaType) + " " + content
	case mediaType != "":
		return getMediaEmoji(mediaType)
	default:
		return content
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// getMediaEmoji returns an emoji representation for media types.
func getMediaEmoji(mediaType string) string {
	switch mediaType {
	case "image":
		return "Photo"
	case "video":
		return "Video"
	case "audio":
		return "Audio"
	case "document":
		return "Document"
	default:
		return "Media"
	}
}

// classify determines WhatsApp media type and MIME type from file extension.
func classify(path string) (whatsmeow.MediaType, string) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".jpg", ".jpeg":
		return whatsmeow.MediaImage, "image/jpeg"
	case ".png":
		return whatsmeow.MediaImage, "image/png"
	case ".gif":
		return whatsmeow.MediaImage, "image/gif"
	case ".webp":
		return whatsmeow.MediaImage, "image/webp"
	case ".mp4":
		return whatsmeow.MediaVideo, "video/mp4"
	case ".avi":
		return whatsmeow.MediaVideo, "video/avi"
	case ".mov":
		return whatsmeow.MediaVideo, "video/quicktime"
	case ".ogg":
		return whatsmeow.MediaAudio, "audio/ogg; codecs=opus"
	case ".pdf":
		return whatsmeow.MediaDocument, "application/pdf"
	case ".doc":
		return whatsmeow.MediaDocument, "application/msword"
	case ".docx":
		return whatsmeow.MediaDocument, "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xls":
		return whatsmeow.MediaDocument, "application/vnd.ms-excel"
	case ".xlsx":
		return whatsmeow.MediaDocument, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".ppt", ".pptx":
		return whatsmeow.MediaDocument, "application/vnd.ms-powerpoint"
	case ".txt", ".md":
		return whatsmeow.MediaDocument, "text/plain"
	case ".csv":
		return whatsmeow.MediaDocument, "text/csv"
	case ".json":
		return whatsmeow.MediaDocument, "application/json"
	case ".zip":
		return whatsmeow.MediaDocument, "application/zip"
	default:
		return whatsmeow.MediaDocument, "application/octet-stream"
	}
}

// isOgg checks if a file is an Ogg file.
func isOgg(path string) bool {
	return strings.ToLower(filepath.Ext(path)) == ".ogg"
}
