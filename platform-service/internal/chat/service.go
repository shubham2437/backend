package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

var (
	ErrInvalid   = errors.New("chat: invalid request")
	ErrNotFound  = errors.New("chat: not found")
	ErrForbidden = errors.New("chat: not a participant")
	ErrReadOnly  = errors.New("chat: conversation is read-only")
)

// Publisher delivers a stored message to users who are connected right now.
// The database is the source of truth; delivery is best-effort, so a user who
// is offline simply loads history later (or syncs "after seq N"). The
// in-process Hub implements it; the Redis bus replaces it across several nodes.
type Publisher interface {
	Publish(ctx context.Context, userIDs []string, m Message)
}

// EventPublisher is a Publisher that can also carry non-message events (typing).
// The in-process Hub and the Redis bus both are.
type EventPublisher interface {
	PublishEvent(ctx context.Context, userIDs []string, e Event)
}

// Service holds the chat rules. It talks to chat_db through chatdb.Store, the
// same shape as main's db.Store: single calls go to the Querier directly,
// multi-step writes (numbering a message) go through ExecTx.
type Service struct {
	store chatdb.Store
	pub   Publisher
	// Presence, when set, tells who is online (inbox rows carry peer_online). Optional.
	Presence Presence
}

func NewService(store chatdb.Store, pub Publisher) *Service {
	return &Service{store: store, pub: pub}
}

// access is what every conversation-scoped call needs: the thread and which
// side of it the caller's account is on.
func (s *Service) access(ctx context.Context, me, conversationID string) (chatdb.Conversation, chatdb.Participant, error) {
	cid, err := pgUUID(strings.ToLower(conversationID))
	if err != nil {
		return chatdb.Conversation{}, chatdb.Participant{}, ErrNotFound
	}
	uid, err := pgUUID(me)
	if err != nil {
		return chatdb.Conversation{}, chatdb.Participant{}, ErrInvalid
	}
	conv, err := s.store.GetConversation(ctx, cid)
	if errors.Is(err, pgx.ErrNoRows) {
		return chatdb.Conversation{}, chatdb.Participant{}, ErrNotFound
	}
	if err != nil {
		return chatdb.Conversation{}, chatdb.Participant{}, err
	}
	p, err := s.store.GetParticipantForUser(ctx, chatdb.GetParticipantForUserParams{ConversationID: cid, UserID: uid})
	if errors.Is(err, pgx.ErrNoRows) {
		// The caller already holds a valid conversation id; 403 is the honest status.
		return chatdb.Conversation{}, chatdb.Participant{}, ErrForbidden
	}
	if err != nil {
		return chatdb.Conversation{}, chatdb.Participant{}, err
	}
	return conv, p, nil
}

// OpenConversation returns the caller's view of the conversation of one
// connection (binding). The conversation is created by the binding sync, not
// here: chat cannot invent a seller-buyer relationship.
func (s *Service) OpenConversation(ctx context.Context, me, bindingID string) (ConversationSummary, error) {
	bid, err := pgUUID(strings.ToLower(bindingID))
	if err != nil {
		return ConversationSummary{}, ErrInvalid
	}
	rows, err := s.inbox(ctx, me, pgtype.UUID{}, bid, pgtype.Bool{})
	if err != nil {
		return ConversationSummary{}, err
	}
	if len(rows) == 0 {
		return ConversationSummary{}, ErrNotFound
	}
	return rows[0], nil
}

func (s *Service) inbox(ctx context.Context, me string, conversation, binding pgtype.UUID, archived pgtype.Bool) ([]ConversationSummary, error) {
	uid, err := pgUUID(me)
	if err != nil {
		return nil, ErrInvalid
	}
	rows, err := s.store.ListInbox(ctx, chatdb.ListInboxParams{UserID: uid, ConversationID: conversation, BindingID: binding, Archived: archived})
	if err != nil {
		return nil, err
	}
	out := make([]ConversationSummary, len(rows))
	var peers []string
	for i, r := range rows {
		out[i] = toSummary(r)
		peers = append(peers, out[i].PeerUserIDs...)
	}
	// Presence is a nicety: if it is unavailable the inbox still loads, everyone shown offline.
	if s.Presence != nil && len(peers) > 0 {
		if online, err := s.Presence.Online(ctx, peers); err == nil {
			for i := range out {
				for _, u := range out[i].PeerUserIDs {
					out[i].PeerOnline = out[i].PeerOnline || online[u]
				}
			}
		}
	}
	return out, nil
}

// ListConversations is the user's inbox: each thread with its last message
// preview and unread count, most recently active first.
func (s *Service) ListConversations(ctx context.Context, me string, archived bool) ([]ConversationSummary, error) {
	return s.inbox(ctx, me, pgtype.UUID{}, pgtype.UUID{}, pgtype.Bool{Bool: archived, Valid: true})
}

// SetTyping records that me is typing (or stopped) in a conversation, and tells
// the other side's live sockets. Without a Presence backend it is a no-op.
func (s *Service) SetTyping(ctx context.Context, me, conversationID string, typing bool) error {
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil {
		return err
	}
	if s.Presence == nil {
		return nil
	}
	cid := idStr(conv.ID)
	if err := s.Presence.SetTyping(ctx, cid, me, typing); err != nil {
		return err
	}
	if ep, ok := s.pub.(EventPublisher); ok {
		if peers := s.peerUsers(ctx, conv.ID, p.BusinessID); len(peers) > 0 {
			ep.PublishEvent(ctx, peers, Event{Type: "typing", Typing: &Typing{ConversationID: cid, UserID: me, Typing: typing}})
		}
	}
	return nil
}

// PeerTyping reports whether anyone on the other side is typing right now.
func (s *Service) PeerTyping(ctx context.Context, me, conversationID string) (bool, error) {
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil || s.Presence == nil {
		return false, err
	}
	for _, u := range s.peerUsers(ctx, conv.ID, p.BusinessID) {
		if on, err := s.Presence.IsTyping(ctx, idStr(conv.ID), u); err == nil && on {
			return true, nil
		}
	}
	return false, nil // typing is a nicety
}

func (s *Service) peerUsers(ctx context.Context, conv, business pgtype.UUID) []string {
	ids, err := s.store.ListPeerUsers(ctx, chatdb.ListPeerUsersParams{ConversationID: conv, BusinessID: business})
	if err != nil {
		return nil
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = idStr(id)
	}
	return out
}

// OnlineUsers reports which of the given users are online. Without a Presence
// backend nobody is.
func (s *Service) OnlineUsers(ctx context.Context, users []string) map[string]bool {
	if s.Presence == nil {
		return map[string]bool{}
	}
	online, err := s.Presence.Online(ctx, users)
	if err != nil {
		return map[string]bool{}
	}
	return online
}

// MarkRead records that me's business has read the conversation up to upToSeq
// (0 = everything so far). The position only moves forward.
func (s *Service) MarkRead(ctx context.Context, me, conversationID string, upToSeq int64) error {
	if upToSeq < 0 {
		return ErrInvalid
	}
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil {
		return err
	}
	_, err = s.store.MarkRead(ctx, chatdb.MarkReadParams{UpTo: upToSeq, ConversationID: conv.ID, BusinessID: p.BusinessID})
	return err
}

// History returns up to limit messages. With afterSeq > 0 it is the sync call:
// oldest first, everything newer than afterSeq. Otherwise newest first, older
// than beforeSeq (0 = from the newest).
func (s *Service) History(ctx context.Context, me, conversationID string, beforeSeq, afterSeq int64, limit int) ([]Message, error) {
	conv, _, err := s.access(ctx, me, conversationID)
	if err != nil {
		return nil, err
	}
	if beforeSeq < 0 || afterSeq < 0 || (beforeSeq > 0 && afterSeq > 0) {
		return nil, ErrInvalid
	}
	if limit <= 0 {
		limit = DefaultPage
	}
	if limit > MaxPage {
		limit = MaxPage
	}
	var rows []chatdb.Message
	if afterSeq > 0 {
		rows, err = s.store.ListMessagesAfter(ctx, chatdb.ListMessagesAfterParams{ConversationID: conv.ID, AfterSeq: afterSeq, PageSize: int32(limit)})
	} else {
		rows, err = s.store.ListMessagesBefore(ctx, chatdb.ListMessagesBeforeParams{ConversationID: conv.ID, BeforeSeq: beforeSeq, PageSize: int32(limit)})
	}
	if err != nil {
		return nil, err
	}
	return s.hydrate(ctx, rows)
}

// hydrate converts rows and attaches files to the messages that have any.
func (s *Service) hydrate(ctx context.Context, rows []chatdb.Message) ([]Message, error) {
	out := make([]Message, len(rows))
	var withFiles []pgtype.UUID
	index := map[pgtype.UUID]int{}
	for i, r := range rows {
		out[i] = toMessage(r)
		if r.Kind == "image" || r.Kind == "file" {
			withFiles = append(withFiles, r.ID)
			index[r.ID] = i
		}
	}
	if len(withFiles) == 0 {
		return out, nil
	}
	atts, err := s.store.ListAttachments(ctx, withFiles)
	if err != nil {
		return nil, err
	}
	for _, a := range atts {
		i := index[a.MessageID]
		out[i].Attachments = append(out[i].Attachments, toAttachment(a))
	}
	return out, nil
}

// SendInput is one outgoing message. ClientMsgID is generated by the app and
// makes a retry safe: sending the same id twice stores one message.
type SendInput struct {
	ClientMsgID string
	Kind        string // "text" (default) or "product"
	Body        string // the text; for a product card an optional caption
	// Payload is the product card: {product_id, title, price, variant_id?, image_key?}.
	// Chat cannot look the product up in main_db, so the card is a snapshot the
	// sender vouches for; only these fields are kept.
	Payload   json.RawMessage
	ReplyToID string // optional
}

// ProductCard is the stored shape of a kind="product" payload.
type ProductCard struct {
	ProductID string `json:"product_id"`
	VariantID string `json:"variant_id,omitempty"`
	Title     string `json:"title"`
	Price     string `json:"price"`
	ImageKey  string `json:"image_key,omitempty"`
}

func (c ProductCard) valid() bool {
	isID := func(v string) bool { _, err := authkit.ParseUUID(strings.ToLower(v)); return err == nil }
	if !isID(c.ProductID) || (c.VariantID != "" && !isID(c.VariantID)) {
		return false
	}
	t := utf8.RuneCountInString(strings.TrimSpace(c.Title))
	return t >= 1 && t <= 200 && c.Price != "" && len(c.Price) <= 20 && len(c.ImageKey) <= 300
}

// Send numbers and stores the message in one transaction, then publishes it to
// every account on both sides (the sender's other devices included). A retry
// with the same client_msg_id returns the original message and publishes
// nothing.
func (s *Service) Send(ctx context.Context, me, conversationID string, in SendInput) (Message, error) {
	kind := in.Kind
	if kind == "" {
		kind = KindText
	}
	body := strings.TrimSpace(in.Body)
	if utf8.RuneCountInString(body) > MaxBodyChars {
		return Message{}, ErrInvalid
	}
	var (
		payload []byte
		preview string
	)
	switch kind {
	case KindText:
		if body == "" {
			return Message{}, ErrInvalid
		}
		preview = body
	case KindProduct:
		var card ProductCard
		if json.Unmarshal(in.Payload, &card) != nil || !card.valid() {
			return Message{}, ErrInvalid
		}
		card.Title = strings.TrimSpace(card.Title)
		payload, _ = json.Marshal(card)
		preview = "Product: " + card.Title
	default:
		return Message{}, ErrInvalid // image / file need uploads; order cards come from the API, not from users
	}
	clientID, err := pgUUID(strings.ToLower(in.ClientMsgID))
	if err != nil {
		return Message{}, ErrInvalid
	}
	var replyTo pgtype.UUID
	if in.ReplyToID != "" {
		if replyTo, err = pgUUID(strings.ToLower(in.ReplyToID)); err != nil {
			return Message{}, ErrInvalid
		}
	}
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil {
		return Message{}, err
	}
	if replyTo.Valid {
		orig, err := s.store.GetMessage(ctx, replyTo)
		if err != nil || orig.ConversationID != conv.ID {
			return Message{}, ErrInvalid
		}
	}
	uid, _ := pgUUID(me)
	return s.write(ctx, conv, p.BusinessID, uid, clientID, kind, pgtype.Text{String: body, Valid: body != ""}, payload, replyTo, previewOf(preview), false)
}

// write stores one message from a business: idempotent on (conversation,
// sender business, client id), numbered under the conversation's row lock, and
// published after commit. allowReadOnly lets order updates through a closed
// conversation; people's messages never are.
func (s *Service) write(ctx context.Context, conv chatdb.Conversation, business, user, clientID pgtype.UUID, kind string, body pgtype.Text, payload []byte, replyTo pgtype.UUID, preview pgtype.Text, allowReadOnly bool) (Message, error) {
	replay := func() (Message, bool) {
		m, err := s.store.GetMessageByClientID(ctx, chatdb.GetMessageByClientIDParams{ConversationID: conv.ID, SenderBusinessID: business, ClientMsgID: clientID})
		if err != nil {
			return Message{}, false
		}
		return toMessage(m), true
	}
	if m, ok := replay(); ok {
		return m, nil
	}
	if conv.Status != StatusActive && !allowReadOnly {
		return Message{}, ErrReadOnly
	}

	var row chatdb.Message
	err := s.store.ExecTx(ctx, func(q chatdb.Querier) error {
		n, err := q.NextSeq(ctx, chatdb.NextSeqParams{ID: conv.ID, Preview: preview, System: allowReadOnly})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReadOnly // went read-only since the check above
		}
		if err != nil {
			return err
		}
		row, err = q.InsertMessage(ctx, chatdb.InsertMessageParams{
			ConversationID: conv.ID, Seq: n.LastSeq, SenderBusinessID: business, SenderUserID: user,
			ClientMsgID: clientID, Kind: kind, Body: body, Payload: payload, ReplyToID: replyTo,
		})
		if err != nil {
			return err
		}
		return q.TouchParticipants(ctx, chatdb.TouchParticipantsParams{
			ConversationID: conv.ID, LastMessageAt: n.LastMessageAt, BusinessID: business, Column4: n.LastSeq,
		})
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		// Two copies of the same send raced; the other one won.
		if m, ok := replay(); ok {
			return m, nil
		}
	}
	if err != nil {
		return Message{}, err
	}
	m := toMessage(row)
	s.publish(ctx, conv.ID, m)
	return m, nil
}

// OrderCard is an order update the API wants shown in the connection's thread
// ("Order #1042 placed / dispatched ..."). Sent service-to-service only.
type OrderCard struct {
	OrderID          string `json:"order_id"`
	OrderNo          string `json:"order_no"`
	Status           string `json:"status"`
	Total            string `json:"total"`
	SenderBusinessID string `json:"sender_business_id"` // the business whose action caused it
}

// PostOrderCard appends an order card to the conversation of a connection.
// The same (order, status) posted twice is stored once. Unlike a person's
// message it is allowed in a read-only conversation: an order that is already
// in flight still reports progress.
func (s *Service) PostOrderCard(ctx context.Context, bindingID string, in OrderCard) (Message, error) {
	bid, err := pgUUID(strings.ToLower(bindingID))
	if err != nil {
		return Message{}, ErrInvalid
	}
	orderID, err := pgUUID(strings.ToLower(in.OrderID))
	sender, err2 := pgUUID(strings.ToLower(in.SenderBusinessID))
	if err != nil || err2 != nil || in.OrderNo == "" || in.Status == "" || in.Total == "" || len(in.OrderNo) > 40 || len(in.Status) > 20 || len(in.Total) > 20 {
		return Message{}, ErrInvalid
	}
	conv, err := s.store.GetConversationByBinding(ctx, bid)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	if sender != conv.SellerID && sender != conv.BuyerID {
		return Message{}, ErrInvalid
	}
	// One message per (order, status): a deterministic client id makes a repeat a replay.
	sum := sha256.Sum256([]byte(idStr(orderID) + "/" + in.Status))
	var clientID pgtype.UUID
	copy(clientID.Bytes[:], sum[:16])
	clientID.Valid = true
	payload, _ := json.Marshal(map[string]string{"order_id": idStr(orderID), "order_no": in.OrderNo, "status": in.Status, "total": in.Total})
	return s.write(ctx, conv, sender, pgtype.UUID{}, clientID, KindOrder, pgtype.Text{}, payload, pgtype.UUID{},
		previewOf("Order "+in.OrderNo+": "+in.Status), true)
}

// SetMuted silences the conversation for the caller's business until the given
// time (nil = unmute). Muting only changes how clients treat new messages; it
// does not stop delivery.
func (s *Service) SetMuted(ctx context.Context, me, conversationID string, until *time.Time) error {
	if until != nil && !until.After(time.Now()) {
		return ErrInvalid
	}
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil {
		return err
	}
	ts := pgtype.Timestamptz{}
	if until != nil {
		ts = pgtype.Timestamptz{Time: *until, Valid: true}
	}
	return s.store.SetMuted(ctx, chatdb.SetMutedParams{ConversationID: conv.ID, BusinessID: p.BusinessID, MutedUntil: ts})
}

// SetArchived moves the conversation out of (or back into) the caller's inbox.
// A new message brings an archived conversation back by itself.
func (s *Service) SetArchived(ctx context.Context, me, conversationID string, archived bool) error {
	conv, p, err := s.access(ctx, me, conversationID)
	if err != nil {
		return err
	}
	ts := pgtype.Timestamptz{}
	if archived {
		ts = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	}
	return s.store.SetArchived(ctx, chatdb.SetArchivedParams{ConversationID: conv.ID, BusinessID: p.BusinessID, ArchivedAt: ts})
}

// publish pushes a stored message to every account on both sides.
func (s *Service) publish(ctx context.Context, conv pgtype.UUID, m Message) {
	ids, err := s.store.ListConversationUsers(ctx, conv)
	if err != nil || len(ids) == 0 {
		return
	}
	users := make([]string, len(ids))
	for i, id := range ids {
		users[i] = idStr(id)
	}
	s.pub.Publish(ctx, users, m)
}

// ReportReasons are the values chat.message_reports.reason accepts.
var reportReasons = map[string]bool{"spam": true, "abuse": true, "fraud": true, "other": true}

// Report files "report this message" for admin review. Only a participant can
// report, only the other side's messages, and reporting twice changes nothing.
func (s *Service) Report(ctx context.Context, me, messageID, reason, note string) error {
	mid, err := pgUUID(strings.ToLower(messageID))
	if err != nil {
		return ErrNotFound
	}
	note = strings.TrimSpace(note)
	if !reportReasons[reason] || utf8.RuneCountInString(note) > 500 {
		return ErrInvalid
	}
	msg, err := s.store.GetMessage(ctx, mid)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	_, p, err := s.access(ctx, me, idStr(msg.ConversationID))
	if err != nil {
		return err
	}
	if !msg.SenderBusinessID.Valid || msg.SenderBusinessID == p.BusinessID {
		return ErrInvalid // system messages and your own words are not reportable
	}
	_, err = s.store.CreateReport(ctx, chatdb.CreateReportParams{
		MessageID: mid, ReporterBusinessID: p.BusinessID, Reason: reason,
		Note: pgtype.Text{String: note, Valid: note != ""},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // already reported
	}
	return err
}

func previewOf(body string) pgtype.Text {
	r := []rune(strings.Join(strings.Fields(body), " "))
	if len(r) > previewChars {
		r = append(r[:previewChars-1], '…')
	}
	return pgtype.Text{String: string(r), Valid: true}
}

func normalizeID(s string) (string, error) {
	raw, err := authkit.ParseUUID(strings.ToLower(s))
	if err != nil {
		return "", ErrInvalid
	}
	return authkit.FormatUUID(raw), nil
}
