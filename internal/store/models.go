package store

import "time"

// Chat represents a WhatsApp chat (direct message or group).
type Chat struct {
	JID             string     `json:"jid"`
	Name            *string    `json:"name,omitempty"`
	IsGroup         bool       `json:"is_group"`
	LastMessageTime *time.Time `json:"last_message_time,omitempty"`
	LastMessage     *string    `json:"last_message,omitempty"`
	LastSender      *string    `json:"last_sender,omitempty"`
	LastIsFromMe    *bool      `json:"last_is_from_me,omitempty"`
}

// Message represents a WhatsApp message.
type Message struct {
	ID         string    `json:"id"`
	ChatJID    string    `json:"chat_jid"`
	Sender     string    `json:"sender"`
	SenderName *string   `json:"sender_name,omitempty"`
	Content    *string   `json:"content,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
	IsFromMe   bool      `json:"is_from_me"`
	MediaType  *string   `json:"media_type,omitempty"`
	Filename   *string   `json:"filename,omitempty"`
	// Raw vCard payload of a shared contact card, verbatim from the
	// protocol (display name stays in Content as "👤 name"; the phone
	// numbers live here). Legacy rows keep NULL (migration v6).
	VCard *string `json:"vcard,omitempty"`
	// Dialable numbers parsed read-time from VCard (no migration):
	// a shared contact's phone is visible in every output format the
	// moment the row is listed, legacy vcard rows included.
	Phones []string `json:"phones,omitempty"`
	// Quoted-reply target (protocol ContextInfo.StanzaId) plus a text
	// snapshot of the quoted message, when this message is a reply.
	// Legacy rows keep NULL (migration v4; new records only).
	ReplyToID   *string `json:"reply_to_id,omitempty"`
	ReplyToText *string `json:"reply_to_text,omitempty"`
	// Protocol forwarded flag (ContextInfo.IsForwarded), verbatim
	// tri-state: true = forwarded, false = original, nil = pre-v7
	// legacy row (never guessed). A forwarded message is then
	// distinguishable from the sender's own words at read time.
	IsForwarded *bool   `json:"is_forwarded,omitempty"`
	ChatName    *string `json:"chat_name,omitempty"`
}

// Contact represents one WhatsApp account as the session's contact store
// knows it. A privacy LID and a phone number that are known to be the same
// account are merged into one entry: JID is the phone JID when it is known
// (else the LID JID), LID carries the privacy address.
type Contact struct {
	JID   string  `json:"jid"`
	LID   string  `json:"lid,omitempty"`
	Phone string  `json:"phone_number,omitempty"` // a real phone number (digits) — never a LID
	Name  *string `json:"name,omitempty"`
	// The contact-store fields, merged across both addresses of the pair.
	FirstName     string `json:"first_name,omitempty"`
	PushName      string `json:"push_name,omitempty"`
	BusinessName  string `json:"business_name,omitempty"`
	RedactedPhone string `json:"redacted_phone,omitempty"`
}

// SendResult represents the result of sending a message.
type SendResult struct {
	MessageID string `json:"message_id"`
	// CaptionMessageID is set when a media caption was delivered as a
	// separate text message (audio lane — AudioMessage has no caption
	// field in the WhatsApp protocol).
	CaptionMessageID string `json:"caption_message_id,omitempty"`
	ChatJID          string `json:"chat_jid"`
	Timestamp        string `json:"timestamp"`
}

// DownloadResult represents the result of downloading media.
type DownloadResult struct {
	Filename string `json:"filename"`
	Path     string `json:"path"`
}

// ConnectionStatus represents the WhatsApp connection status.
type ConnectionStatus struct {
	Connected bool        `json:"connected"`
	LoggedIn  bool        `json:"logged_in"`
	Device    *DeviceInfo `json:"device,omitempty"`
	Database  *DBStats    `json:"database,omitempty"`
}

// DeviceInfo contains device information.
type DeviceInfo struct {
	User   string `json:"user"`
	Device uint16 `json:"device"`
}

// DBStats contains database statistics.
type DBStats struct {
	Chats    int `json:"chats"`
	Messages int `json:"messages"`
}

// GroupInfo represents WhatsApp group information.
type GroupInfo struct {
	JID          string        `json:"jid"`
	Name         string        `json:"name"`
	Topic        string        `json:"topic,omitempty"`
	Created      time.Time     `json:"created"`
	CreatorJID   string        `json:"creator_jid,omitempty"`
	Participants []Participant `json:"participants,omitempty"`
}

// Participant represents a group participant.
type Participant struct {
	JID     string  `json:"jid"`
	LID     *string `json:"lid,omitempty"`
	Phone   *string `json:"phone,omitempty"`
	IsAdmin bool    `json:"is_admin"`
	Name    string  `json:"name,omitempty"`
}

// ListChatsOptions contains options for listing chats.
type ListChatsOptions struct {
	Query      string
	OnlyGroups bool
	Limit      int
	Page       int
}

// ListMessagesOptions contains options for listing messages.
type ListMessagesOptions struct {
	After      string
	Before     string
	Timeframe  string
	ChatJID    string
	Type       string
	OnlyGroups bool
	NoGroups   bool
	Limit      int
	Page       int
}

// SearchMessagesOptions contains options for searching messages.
type SearchMessagesOptions struct {
	Query     string
	ChatJID   string
	FromJID   string
	After     string
	Before    string
	Timeframe string
	Type      string
	Limit     int
	Page      int
}

// ContextResult represents aggregated context for LLMs.
type ContextResult struct {
	Connection  *ConnectionStatus `json:"connection"`
	RecentChats []ChatWithRecent  `json:"recent_chats"`
}

// ChatWithRecent represents a chat with its recent messages.
type ChatWithRecent struct {
	Chat           Chat      `json:"chat"`
	RecentMessages []Message `json:"recent_messages"`
}
