package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// lidNameJoin is how the read side reaches the name kept for a LID sender
// (lid_mappings.name). It applies ONLY to a row that states its sender is
// a LID: sender_jid (migration v3) ending in @lid, or a sender stored as a
// full @lid JID (when sender_jid is absent). messages.sender carries bare
// digits for phone senders too, and the same digits can be one person's
// phone number and another person's LID — so bare-digit matching dressed a
// phone sender in a stranger's name. A legacy bare sender with no
// sender_jid states nothing and is never guessed. Both m.sender and l.lid
// may appear in bare or full (<digits>@lid) form; matching through the
// single-row subquery handles all combinations without fan-out if both
// spellings exist in lid_mappings.
const lidNameJoin = ` LEFT JOIN lid_mappings l ON (m.sender_jid LIKE '%@lid' OR (m.sender LIKE '%@lid' AND (m.sender_jid IS NULL OR m.sender_jid = ''))) AND l.lid = (SELECT l2.lid FROM lid_mappings l2 WHERE l2.lid IN (CASE WHEN m.sender LIKE '%@lid' THEN substr(m.sender, 1, length(m.sender) - 4) ELSE m.sender END, CASE WHEN m.sender LIKE '%@lid' THEN m.sender ELSE m.sender || '@lid' END) ORDER BY CASE WHEN COALESCE(l2.name, '') != '' THEN 0 ELSE 1 END, l2.lid LIMIT 1)`

// ListChats returns chats matching the given options.
func (d *DB) ListChats(opts ListChatsOptions) ([]Chat, error) {
	query := `
		SELECT c.jid, c.name, c.last_message_time,
			(SELECT content FROM messages WHERE chat_jid = c.jid ORDER BY julianday(timestamp) DESC NULLS LAST LIMIT 1) as last_message,
			(SELECT sender FROM messages WHERE chat_jid = c.jid ORDER BY julianday(timestamp) DESC NULLS LAST LIMIT 1) as last_sender,
			(SELECT is_from_me FROM messages WHERE chat_jid = c.jid ORDER BY julianday(timestamp) DESC NULLS LAST LIMIT 1) as last_is_from_me
		FROM chats c
		WHERE 1=1
	`
	var args []any

	if opts.Query != "" {
		query += " AND (LOWER(c.name) LIKE ? OR c.jid LIKE ?)"
		pattern := "%" + strings.ToLower(opts.Query) + "%"
		args = append(args, pattern, pattern)
	}

	if opts.OnlyGroups {
		query += " AND c.jid LIKE '%@g.us'"
	}

	query += " ORDER BY julianday(c.last_message_time) DESC NULLS LAST"

	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}

	rows, err := d.Messages.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var chats []Chat
	for rows.Next() {
		var jid string
		var name sql.NullString
		var lastTime sql.NullTime
		var lastMsg, lastSender sql.NullString
		var lastFromMe sql.NullBool

		if err := rows.Scan(&jid, &name, &lastTime, &lastMsg, &lastSender, &lastFromMe); err != nil {
			continue
		}

		chat := Chat{
			JID:     jid,
			IsGroup: strings.HasSuffix(jid, "@g.us"),
		}

		if name.Valid && name.String != "" {
			chat.Name = &name.String
		}
		if lastTime.Valid {
			chat.LastMessageTime = &lastTime.Time
		}
		if lastMsg.Valid {
			chat.LastMessage = &lastMsg.String
		}
		if lastSender.Valid {
			chat.LastSender = &lastSender.String
		}
		if lastFromMe.Valid {
			chat.LastIsFromMe = &lastFromMe.Bool
		}

		chats = append(chats, chat)
	}

	return chats, nil
}

// OldestMessageForChat returns the earliest stored message for a chat.
func (d *DB) OldestMessageForChat(chatJID string) (Message, error) {
	query := `
		SELECT m.id, m.chat_jid, m.sender,
		       COALESCE(NULLIF(m.sender_name, ''), l.name) as sender_name,
		       m.content, m.timestamp, m.is_from_me,
		       m.media_type, m.filename, c.name as chat_name,
		       m.reply_to_id, m.reply_to_text, m.vcard, m.is_forwarded
		FROM messages m
		LEFT JOIN chats c ON m.chat_jid = c.jid` + lidNameJoin + `
		WHERE m.chat_jid = ? AND m.id != ''
		ORDER BY ` + instantColumn + ` ASC NULLS LAST, m.id ASC
		LIMIT 1
	`

	messages, err := d.scanMessages(query, []any{chatJID})
	if err != nil {
		return Message{}, err
	}
	if len(messages) == 0 {
		return Message{}, sql.ErrNoRows
	}

	return messages[0], nil
}

// InvalidTimeFilterError reports an After/Before filter value that does not
// parse as RFC3339. ListMessages and SearchMessages return it instead of
// silently dropping the filter — a dropped window is a lie to the caller
// (rows they never asked for, presented as filtered). The CLI maps it to a
// usage error (exit 2).
type InvalidTimeFilterError struct {
	Flag  string // option name: "after" or "before"
	Value string // the rejected value, verbatim
}

func (e *InvalidTimeFilterError) Error() string {
	return fmt.Sprintf("invalid %s value %q: timestamps must be RFC3339 (e.g. 2026-12-03T01:01:57+04:00)", e.Flag, e.Value)
}

// Time is compared as an INSTANT, never as the stored text.
//
// messages.timestamp holds TEXT in the driver's format, written with
// whatever UTC offset the machine had: internal/whatsapp/sync.go binds
// time.Unix(...) — local time — so a row synced on a +04:00 machine reads
// `2026-12-02 23:30:00+04:00`. Text comparison orders and filters by
// wall-clock digits: that row sorted as if it were 23:30 UTC, four hours
// late, against a caller's `...Z` bound, and rows written under different
// offsets fell out of chronological order.
//
// instantColumn reads a stored timestamp and instantBound a parsed,
// UTC-normalized bound through SQLite's own date parser (julianday: a
// Julian day number, millisecond resolution — sub-millisecond nanoseconds
// collapse to the same millisecond — offsets honoured on both sides).
// Bounds are converted to UTC before binding so valid RFC3339 offsets
// beyond SQLite's +/-14:00 parser limit never turn julianday(?) into NULL.
// A stored value that parses as no instant (NULL, an empty or malformed
// string) is never inside a window and sorts after every dated row:
// unknown time is not guessed into a position.
const (
	instantColumn = "julianday(m.timestamp)"
	instantBound  = "julianday(?)"
)

// windowBounds builds the inclusive instant window for --after / --before:
// the SQL clause, its bound arguments, or the typed usage error for a
// value that is not RFC3339. Each bound is converted to UTC before binding
// so the driver writes a +00:00 timestamp that julianday(?) always parses
// (never NULL, even for RFC3339 offsets outside SQLite's +/-14h limit).
// Precision is millisecond (SQLite julianday resolution).
func windowBounds(after, before string) (clause string, args []any, err error) {
	if after != "" {
		afterTime, err := time.Parse(time.RFC3339, after)
		if err != nil {
			return "", nil, &InvalidTimeFilterError{Flag: "after", Value: after}
		}
		clause += " AND " + instantColumn + " >= " + instantBound
		args = append(args, afterTime.UTC())
	}
	if before != "" {
		beforeTime, err := time.Parse(time.RFC3339, before)
		if err != nil {
			return "", nil, &InvalidTimeFilterError{Flag: "before", Value: before}
		}
		clause += " AND " + instantColumn + " <= " + instantBound
		args = append(args, beforeTime.UTC())
	}
	return clause, args, nil
}

// ErrMutuallyExclusiveGroupFilters is returned when both OnlyGroups and
// NoGroups are set on ListMessagesOptions.
var ErrMutuallyExclusiveGroupFilters = errors.New("OnlyGroups and NoGroups are mutually exclusive")

// ListMessages returns messages matching the given options.
func (d *DB) ListMessages(opts ListMessagesOptions) ([]Message, error) {
	if opts.OnlyGroups && opts.NoGroups {
		return nil, ErrMutuallyExclusiveGroupFilters
	}

	query := `
		SELECT m.id, m.chat_jid, m.sender,
		       COALESCE(NULLIF(m.sender_name, ''), l.name) as sender_name,
		       m.content, m.timestamp, m.is_from_me,
		       m.media_type, m.filename, c.name as chat_name,
		       m.reply_to_id, m.reply_to_text, m.vcard, m.is_forwarded
		FROM messages m
		LEFT JOIN chats c ON m.chat_jid = c.jid` + lidNameJoin + `
		WHERE 1=1
	`
	var args []any

	if opts.ChatJID != "" {
		query += " AND m.chat_jid = ?"
		args = append(args, opts.ChatJID)
	}

	if opts.OnlyGroups {
		query += " AND m.chat_jid LIKE '%@g.us'"
	}

	if opts.NoGroups {
		// Direct chats only: a phone thread or a LID thread. The old
		// `NOT LIKE '%@g.us'` also let status@broadcast, newsletters and
		// broadcast lists through while the help promised one-to-one.
		query += " AND (m.chat_jid LIKE '%@s.whatsapp.net' OR m.chat_jid LIKE '%@lid')"
	}

	window, windowArgs, err := windowBounds(opts.After, opts.Before)
	if err != nil {
		return nil, err
	}
	query += window
	args = append(args, windowArgs...)

	if opts.Type != "" {
		switch opts.Type {
		case "text":
			query += " AND (m.media_type IS NULL OR m.media_type = '')"
		case "image", "video", "audio", "document", "sticker":
			query += " AND m.media_type = ?"
			args = append(args, opts.Type)
		}
	}

	query += " ORDER BY " + instantColumn + " DESC, m.id, m.chat_jid"

	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}

	return d.scanMessages(query, args)
}

// SearchMessages performs full-text search on messages.
func (d *DB) SearchMessages(opts SearchMessagesOptions) ([]Message, error) {
	query := `
		SELECT m.id, m.chat_jid, m.sender,
		       COALESCE(NULLIF(m.sender_name, ''), l.name) as sender_name,
		       m.content, m.timestamp, m.is_from_me,
		       m.media_type, m.filename, c.name as chat_name,
		       m.reply_to_id, m.reply_to_text, m.vcard, m.is_forwarded
		FROM messages m
		JOIN messages_fts fts ON m.rowid = fts.rowid
		LEFT JOIN chats c ON m.chat_jid = c.jid` + lidNameJoin + `
		WHERE messages_fts MATCH ?
	`
	args := []any{opts.Query}

	if opts.ChatJID != "" {
		query += " AND m.chat_jid = ?"
		args = append(args, opts.ChatJID)
	}

	if opts.FromJID != "" {
		query += " AND m.sender = ?"
		args = append(args, opts.FromJID)
	}

	window, windowArgs, err := windowBounds(opts.After, opts.Before)
	if err != nil {
		return nil, err
	}
	query += window
	args = append(args, windowArgs...)

	if opts.Type != "" {
		switch opts.Type {
		case "text":
			query += " AND (m.media_type IS NULL OR m.media_type = '')"
		case "image", "video", "audio", "document", "sticker":
			query += " AND m.media_type = ?"
			args = append(args, opts.Type)
		}
	}

	query += " ORDER BY " + instantColumn + " DESC, m.id, m.chat_jid"

	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}

	return d.scanMessages(query, args)
}

// GetChatName returns the name of a chat by JID.
func (d *DB) GetChatName(jid string) string {
	var name sql.NullString
	_ = d.Messages.QueryRow("SELECT name FROM chats WHERE jid = ?", jid).Scan(&name)
	if name.Valid {
		return name.String
	}
	return ""
}

// scanMessages is a helper to scan message rows into Message structs.
func (d *DB) scanMessages(query string, args []any) ([]Message, error) {
	rows, err := d.Messages.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var messages []Message
	for rows.Next() {
		var m Message
		var senderName, content, mediaType, filename, chatName, replyToID, replyToText, vcard sql.NullString
		var isForwarded sql.NullBool

		if err := rows.Scan(&m.ID, &m.ChatJID, &m.Sender, &senderName, &content, &m.Timestamp, &m.IsFromMe, &mediaType, &filename, &chatName, &replyToID, &replyToText, &vcard, &isForwarded); err != nil {
			continue
		}

		if senderName.Valid && senderName.String != "" {
			m.SenderName = &senderName.String
		}
		if content.Valid {
			m.Content = &content.String
		}
		if mediaType.Valid && mediaType.String != "" {
			m.MediaType = &mediaType.String
		}
		if filename.Valid && filename.String != "" {
			m.Filename = &filename.String
		}
		if chatName.Valid {
			m.ChatName = &chatName.String
		}
		if replyToID.Valid && replyToID.String != "" {
			m.ReplyToID = &replyToID.String
		}
		if replyToText.Valid && replyToText.String != "" {
			m.ReplyToText = &replyToText.String
		}
		if vcard.Valid && vcard.String != "" {
			m.VCard = &vcard.String
			m.Phones = ParseVCardPhones(vcard.String)
		}
		if isForwarded.Valid {
			m.IsForwarded = &isForwarded.Bool
		}

		messages = append(messages, m)
	}

	return messages, nil
}
