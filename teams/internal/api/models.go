// models.go — typed views of the raw chatsvc objects.
//
// CONTRACT: `chats --json` and `messages <chat> --json` print the
// TOP-LEVEL ARRAY of raw items (byte-compatible with
// incoming/teams-fixtures/{chats,messages}-sample.json: same key
// names, same nesting, ids as exact strings, newest-first). The CLI
// prints the merged raw item array; these typed models round-trip the
// fixtures losslessly (proved by models_test.go: fixture → model →
// re-serialize → key-by-key compare) so typed consumers see every
// field.
//
// Exact round-trip rules used throughout:
//   - optional strings are *string (absent → omitted; "" → emitted)
//   - fields that may arrive as string, number, or null are
//     json.RawMessage (nil → omitted; null → emitted as null; the raw
//     value re-emits verbatim) — variant live shapes (numeric
//     deletetime, non-stringified cards, numeric version) must never
//     break a read
//   - unknown keys are captured in Extra and re-emitted verbatim.
package api

import "encoding/json"

// Message is one chatsvc message row (also the shape of a conversation's
// lastMessage). Key names are the API's exact wire names.
type Message struct {
	SequenceID          int64  `json:"sequenceId"`
	ConversationID      string `json:"conversationid"`
	ConversationLink    string `json:"conversationLink"`
	Content             string `json:"content"`
	Type                string `json:"type"`
	ID                  string `json:"id"`
	Clientmessageid     string `json:"clientmessageid"`
	Messagetype         string `json:"messagetype"`
	From                string `json:"from"`
	Imdisplayname       string `json:"imdisplayname"`
	Composetime         string `json:"composetime"`
	Originalarrivaltime string `json:"originalarrivaltime"`

	// contenttype is absent on lastMessage rows (present on real message
	// rows) — pointer keeps the distinction.
	Contenttype *string `json:"contenttype,omitempty"`

	// version arrives as a string on messages; tolerate other JSON
	// shapes without failing the read.
	Version json.RawMessage `json:"version,omitempty"`

	// Optional scalars (absent on some rows — e.g. system feed rows
	// carry no fromGivenNameInToken).
	FromGivenNameInToken   *string `json:"fromGivenNameInToken,omitempty"`
	FromFamilyNameInToken  *string `json:"fromFamilyNameInToken,omitempty"`
	FromDisplayNameInToken *string `json:"fromDisplayNameInToken,omitempty"`

	// annotationsSummary is present in messages but often an EXPLICIT
	// null — RawMessage preserves null (a pointer would collapse it to
	// absent).
	AnnotationsSummary json.RawMessage `json:"annotationsSummary,omitempty"`

	// properties: dict of mostly-stringified sub-payloads.
	Properties *MessageProperties `json:"properties,omitempty"`

	// amsreferences is absent on plain messages, [] on structured ones.
	AMSReferences *[]string `json:"amsreferences,omitempty"`

	// Extra re-emits every key the typed fields above don't cover
	// (e.g. s2spartnername on feed lastMessage rows).
	Extra map[string]json.RawMessage `json:"-"`
}

// MessageProperties is the message `properties` dict. Cards/Files/
// Mentions/Links usually arrive JSON-STRINGIFIED (values are JSON
// strings whose bodies are arrays/objects) but live rows have shown
// non-string variants — every member is RawMessage; use the Str()
// accessor for the string form. Deletetime has been observed as a
// numeric epoch too.
type MessageProperties struct {
	Cards             json.RawMessage `json:"cards,omitempty"`
	Files             json.RawMessage `json:"files,omitempty"`
	Mentions          json.RawMessage `json:"mentions,omitempty"`
	Links             json.RawMessage `json:"links,omitempty"`
	FormatVariant     json.RawMessage `json:"formatVariant,omitempty"`
	LanguageStamp     json.RawMessage `json:"languageStamp,omitempty"`
	Deletetime        json.RawMessage `json:"deletetime,omitempty"`
	Pinned            json.RawMessage `json:"pinned,omitempty"`
	ForwardTemplateID json.RawMessage `json:"forwardTemplateId,omitempty"`

	Emotions json.RawMessage `json:"emotions,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

// Str returns the string form of a raw property value: a quoted string
// unquotes; any other shape (number, object, null) yields "".
func (p *MessageProperties) Str(raw json.RawMessage) string {
	if p == nil || len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

// CardsStr / FilesStr / DeletetimeStr: the string forms the extractors
// consume.
func (p *MessageProperties) CardsStr() string      { return p.Str(p.Cards) }
func (p *MessageProperties) FilesStr() string      { return p.Str(p.Files) }
func (p *MessageProperties) DeletetimeStr() string { return p.Str(p.Deletetime) }

// Conversation is one chatsvc conversation row.
type Conversation struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	// Conversation-level version is a NUMBER (fixture: 1794297235154).
	Version int64 `json:"version"`

	Properties       json.RawMessage `json:"properties,omitempty"`
	ThreadProperties json.RawMessage `json:"threadProperties,omitempty"`
	MemberProperties json.RawMessage `json:"memberProperties,omitempty"`
	LastMessage      *Message        `json:"lastMessage,omitempty"`

	Messages                  *string `json:"messages,omitempty"`
	TargetLink                *string `json:"targetLink,omitempty"`
	LastUpdatedMessageID      *int64  `json:"lastUpdatedMessageId,omitempty"`
	LastUpdatedMessageVersion *int64  `json:"lastUpdatedMessageVersion,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

var messageKnownKeys = map[string]bool{
	"sequenceId": true, "conversationid": true, "conversationLink": true,
	"content": true, "contenttype": true, "type": true, "id": true,
	"clientmessageid": true, "version": true, "messagetype": true,
	"from": true, "imdisplayname": true, "composetime": true,
	"originalarrivaltime": true, "fromGivenNameInToken": true,
	"fromFamilyNameInToken": true, "fromDisplayNameInToken": true,
	"annotationsSummary": true, "properties": true, "amsreferences": true,
}

var messagePropertiesKnownKeys = map[string]bool{
	"cards": true, "files": true, "mentions": true, "links": true,
	"formatVariant": true, "languageStamp": true, "deletetime": true,
	"pinned": true, "forwardTemplateId": true, "emotions": true,
}

var conversationKnownKeys = map[string]bool{
	"id": true, "type": true, "version": true, "properties": true,
	"threadProperties": true, "memberProperties": true,
	"lastMessage": true, "messages": true, "targetLink": true,
	"lastUpdatedMessageId": true, "lastUpdatedMessageVersion": true,
}

func splitExtras(data []byte, known map[string]bool) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	for k := range raw {
		if known[k] {
			delete(raw, k)
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	return raw, nil
}

func mergeExtras(b []byte, extra map[string]json.RawMessage) ([]byte, error) {
	if len(extra) == 0 {
		return b, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, err
	}
	for k, v := range extra {
		obj[k] = v
	}
	return json.Marshal(obj)
}

// UnmarshalJSON captures typed fields + unknown keys into Extra.
func (m *Message) UnmarshalJSON(data []byte) error {
	type plain Message
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*m = Message(p)
	extra, err := splitExtras(data, messageKnownKeys)
	if err != nil {
		return err
	}
	m.Extra = extra
	return nil
}

// MarshalJSON re-emits typed fields + Extra verbatim.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	b, err := json.Marshal(plain(m))
	if err != nil {
		return nil, err
	}
	return mergeExtras(b, m.Extra)
}

// UnmarshalJSON for MessageProperties (same Extra pattern).
func (p *MessageProperties) UnmarshalJSON(data []byte) error {
	type plain MessageProperties
	var aux plain
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*p = MessageProperties(aux)
	extra, err := splitExtras(data, messagePropertiesKnownKeys)
	if err != nil {
		return err
	}
	p.Extra = extra
	return nil
}

// MarshalJSON for MessageProperties.
func (p MessageProperties) MarshalJSON() ([]byte, error) {
	type plain MessageProperties
	b, err := json.Marshal(plain(p))
	if err != nil {
		return nil, err
	}
	return mergeExtras(b, p.Extra)
}

// UnmarshalJSON for Conversation (same Extra pattern).
func (c *Conversation) UnmarshalJSON(data []byte) error {
	type plain Conversation
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*c = Conversation(p)
	extra, err := splitExtras(data, conversationKnownKeys)
	if err != nil {
		return err
	}
	c.Extra = extra
	return nil
}

// MarshalJSON for Conversation.
func (c Conversation) MarshalJSON() ([]byte, error) {
	type plain Conversation
	b, err := json.Marshal(plain(c))
	if err != nil {
		return nil, err
	}
	return mergeExtras(b, c.Extra)
}
