package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Where pont learned a LID <-> phone pair. Stored in lid_mappings.source
// (migration v9); a row that predates the column reads as LIDSourceLegacy.
const (
	// A live message's SenderAlt / RecipientAlt: the protocol's own
	// statement that two addresses are the same account.
	LIDSourceMessageAlt = "message_alt"
	// The history-sync envelope's global PhoneNumberToLidMappings.
	LIDSourceHistorySync = "history_sync"
	// A 1:1 history-sync conversation's PnJID / LidJID.
	LIDSourceHistoryConversation = "history_sync_conversation"
	// A group participant list (pont groups / quoted-reply resolution).
	LIDSourceGroupInfo = "group_info"
	// A whois --online registration check (IsOnWhatsApp).
	LIDSourceIsOnWhatsApp = "is_on_whatsapp"
	// A --online profile lookup (GetUserInfo reported the LID).
	LIDSourceUserInfo = "user_info"
	// A pair stored before its source was recorded.
	LIDSourceLegacy = "legacy"
)

// LIDPair is one known LID <-> phone-number pair. Addresses are full JIDs;
// Phone is empty when only the LID is known.
type LIDPair struct {
	LID    string `json:"lid"`
	Phone  string `json:"phone,omitempty"`
	Source string `json:"source,omitempty"`
}

// StoreLIDPair records a LID <-> phone pair and where it was learned. lid
// and phone are the BARE user parts — the form messages.sender carries and
// the form every other writer of this table uses; phone may be "" when only
// the LID is known. An existing value is kept when the new observation is
// emptier, a re-observed phone refreshes the source, and a row nothing
// changes is left exactly as it is (updated_at means "last change").
func (d *DB) StoreLIDPair(lid, phone, name, source string) error {
	if lid == "" {
		return fmt.Errorf("lid is required")
	}
	_, err := d.Messages.Exec(`
		INSERT INTO lid_mappings (lid, phone, name, source, updated_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(lid) DO UPDATE SET
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE lid_mappings.phone END,
			name = COALESCE(NULLIF(excluded.name, ''), lid_mappings.name),
			source = CASE
				WHEN excluded.phone != '' AND excluded.phone != COALESCE(lid_mappings.phone, '') THEN excluded.source
				ELSE COALESCE(lid_mappings.source, excluded.source) END,
			updated_at = CURRENT_TIMESTAMP
		WHERE (excluded.phone != '' AND excluded.phone != COALESCE(lid_mappings.phone, ''))
			OR (excluded.name != '' AND excluded.name != COALESCE(lid_mappings.name, ''))
			OR (excluded.source != '' AND lid_mappings.source IS NULL)
	`, lid, phone, name, source)
	return err
}

// lidKeys are the two forms a LID is stored under across the store's
// history: the bare user and the full JID.
func lidKeys(lid string) (bare, full string) {
	bare = strings.SplitN(lid, "@", 2)[0]
	return bare, bare + "@lid"
}

// fullJID returns user as a full JID on server unless it already carries one.
func fullJID(user, server string) string {
	if strings.Contains(user, "@") {
		return user
	}
	return user + "@" + server
}

func pairFromRow(lid string, phone, source sql.NullString) LIDPair {
	pair := LIDPair{LID: lid, Source: LIDSourceLegacy}
	if phone.Valid && phone.String != "" {
		pair.Phone = fullJID(phone.String, "s.whatsapp.net")
	}
	if source.Valid && source.String != "" {
		pair.Source = source.String
	}
	return pair
}

// LookupLIDPair returns the stored pair for a LID, given as the bare user
// or the full JID. Best-effort: a store error reads as "not found".
func (d *DB) LookupLIDPair(lid string) (LIDPair, bool) {
	bare, full := lidKeys(lid)
	var phone, source sql.NullString
	err := d.Messages.QueryRow(`SELECT phone, source FROM lid_mappings WHERE lid IN (?, ?)`, bare, full).Scan(&phone, &source)
	if err != nil {
		return LIDPair{}, false
	}
	return pairFromRow(full, phone, source), true
}

// LIDPairsForPhone returns every stored pair claiming the phone (bare user
// or full JID), ordered by LID. More than one is a conflict for the caller
// to flag — the table keys by LID, so nothing here enforces one LID per phone.
func (d *DB) LIDPairsForPhone(phone string) []LIDPair {
	bare := strings.SplitN(phone, "@", 2)[0]
	rows, err := d.Messages.Query(`SELECT lid, phone, source FROM lid_mappings WHERE phone IN (?, ?) ORDER BY lid`, bare, fullJID(phone, "s.whatsapp.net"))
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var pairs []LIDPair
	for rows.Next() {
		var lid string
		var phoneCol, source sql.NullString
		if err := rows.Scan(&lid, &phoneCol, &source); err != nil {
			continue
		}
		pairs = append(pairs, pairFromRow(fullJID(lid, "lid"), phoneCol, source))
	}
	return pairs
}

// IdentityTraffic summarizes what the message store holds for one identity.
type IdentityTraffic struct {
	LastMessageTime *time.Time
	MessageCount    int
	// Groups in the store the identity has written in. Membership itself
	// is not persisted locally.
	SharedGroups []string
}

// IdentityTraffic counts the messages an identity took part in — sent by
// either of its addresses, or exchanged with it in a 1:1 thread — and
// lists the groups it wrote in. ids are the candidate forms of its
// addresses: bare users and full JIDs, LID and phone alike.
func (d *DB) IdentityTraffic(ids []string) (IdentityTraffic, error) {
	var traffic IdentityTraffic
	var clean []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return traffic, nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(clean)), ", ")
	where := fmt.Sprintf(`(m.sender IN (%s) OR m.sender_jid IN (%s) OR m.chat_jid IN (%s))`, placeholders, placeholders, placeholders)
	args := make([]any, 0, 3*len(clean))
	for i := 0; i < 3; i++ {
		for _, id := range clean {
			args = append(args, id)
		}
	}

	if err := d.Messages.QueryRow(`SELECT COUNT(*) FROM messages m WHERE `+where, args...).Scan(&traffic.MessageCount); err != nil {
		return traffic, err
	}
	// The newest row is read as a row, not as MAX(): the aggregate loses the
	// column's declared type and comes back as a string.
	var last sql.NullTime
	err := d.Messages.QueryRow(`SELECT m.timestamp FROM messages m WHERE `+where+` ORDER BY m.timestamp DESC LIMIT 1`, args...).Scan(&last)
	if err != nil && err != sql.ErrNoRows {
		return traffic, err
	}
	if last.Valid {
		traffic.LastMessageTime = &last.Time
	}

	senderArgs := args[:2*len(clean)]
	senderWhere := fmt.Sprintf(`(m.sender IN (%s) OR m.sender_jid IN (%s))`, placeholders, placeholders)
	rows, err := d.Messages.Query(`SELECT DISTINCT m.chat_jid FROM messages m WHERE m.chat_jid LIKE '%@g.us' AND `+senderWhere+` ORDER BY m.chat_jid`, senderArgs...)
	if err != nil {
		return traffic, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var group string
		if err := rows.Scan(&group); err != nil {
			return traffic, err
		}
		traffic.SharedGroups = append(traffic.SharedGroups, group)
	}
	return traffic, rows.Err()
}
