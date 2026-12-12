package chat

import (
	"encoding/json"
	"time"
)

// Conversation is the one thread between a seller and a buyer business, one per
// network.iam_binding for life. Status follows the binding: "active" lets both
// sides write, "read_only" (disconnected or blocked) keeps the history visible.
type Conversation struct {
	ID                 string     `json:"id"`
	BindingID          string     `json:"binding_id"`
	SellerID           string     `json:"seller_id"`
	BuyerID            string     `json:"buyer_id"`
	Status             string     `json:"status"`
	LastSeq            int64      `json:"last_seq"`
	LastMessageAt      *time.Time `json:"last_message_at"`
	LastMessagePreview *string    `json:"last_message_preview"`
	CreatedAt          time.Time  `json:"created_at"`
}

// ConversationSummary is one row of a user's inbox, seen from their side.
type ConversationSummary struct {
	Conversation
	MyBusinessID   string     `json:"my_business_id"`
	MyRole         string     `json:"my_role"` // "seller" | "buyer"
	PeerBusinessID string     `json:"peer_business_id"`
	Unread         int        `json:"unread"`
	MutedUntil     *time.Time `json:"muted_until"`
	ArchivedAt     *time.Time `json:"archived_at"`
	// LastSenderBusinessID wrote the newest message (nil: a system line or none yet).
	LastSenderBusinessID *string `json:"last_sender_business_id"`
	// PeerUserIDs are the accounts on the other side; used for presence and
	// typing, which are tracked per account.
	PeerUserIDs []string `json:"peer_user_ids"`
	PeerOnline  bool     `json:"peer_online"` // any peer account is online, see Presence
}

// Message is one numbered entry of a conversation. Seq counts 1, 2, 3 ... per
// conversation, so a client that missed a realtime event asks for "after seq N".
type Message struct {
	ID               string          `json:"id"`
	ConversationID   string          `json:"conversation_id"`
	Seq              int64           `json:"seq"`
	SenderBusinessID *string         `json:"sender_business_id"` // nil for system messages
	SenderUserID     *string         `json:"sender_user_id"`
	ClientMsgID      *string         `json:"client_msg_id"`
	Kind             string          `json:"kind"`
	Body             *string         `json:"body"`
	Payload          json.RawMessage `json:"payload"`
	ReplyToID        *string         `json:"reply_to_id"`
	EditedAt         *time.Time      `json:"edited_at"`
	DeletedAt        *time.Time      `json:"deleted_at"`
	CreatedAt        time.Time       `json:"created_at"`
	Attachments      []Attachment    `json:"attachments"`
}

type Attachment struct {
	ID        string `json:"id"`
	FileKey   string `json:"file_key"`
	MimeType  string `json:"mime_type"`
	SizeBytes int32  `json:"size_bytes"`
	Width     *int32 `json:"width"`
	Height    *int32 `json:"height"`
}

// Typing says someone started or stopped typing in a conversation.
type Typing struct {
	ConversationID string `json:"conversation_id"`
	UserID         string `json:"user_id"`
	Typing         bool   `json:"typing"`
}

// Event is what travels to live sockets, and between chat nodes over Redis:
// a new message, or a typing change.
type Event struct {
	Type    string   `json:"type"` // "message" | "typing"
	Message *Message `json:"message,omitempty"`
	Typing  *Typing  `json:"typing,omitempty"`
}

const (
	MaxBodyChars = 4000 // matches chat.messages CHECK
	DefaultPage  = 50
	MaxPage      = 100
	previewChars = 120 // matches chat.conversations CHECK

	StatusActive   = "active"
	StatusReadOnly = "read_only"

	KindText    = "text"
	KindProduct = "product"
	KindOrder   = "order"
	KindSystem  = "system"
)
