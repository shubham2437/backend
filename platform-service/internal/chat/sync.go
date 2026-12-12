package chat

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
)

// BindingSync is the state of one network.iam_binding in main_db, pushed to
// chat whenever it is created or changes (see cmd/api -> chatsync). Chat keeps
// its own copy of "may these two talk?" and of which accounts act for each
// business, because it cannot read main_db.
type BindingSync struct {
	BindingID    string    `json:"binding_id"`
	SellerID     string    `json:"seller_id"`
	BuyerID      string    `json:"buyer_id"`
	SellerUserID string    `json:"seller_user_id"` // the seller business's owner account
	BuyerUserID  string    `json:"buyer_user_id"`
	Status       string    `json:"status"`     // active | disconnected | blocked
	ChangedAt    time.Time `json:"changed_at"` // binding.updated_at; older syncs are ignored
}

// SyncBinding applies a binding state idempotently: it creates the
// conversation and both participants on first sight, records who acts for each
// business, and follows later status changes (writing a system message when
// the conversation opens, closes or reopens). A sync older than the one already
// applied changes nothing, so retries and reordering are harmless.
func (s *Service) SyncBinding(ctx context.Context, in BindingSync) error {
	var ids [5]pgtype.UUID
	for i, v := range []string{in.BindingID, in.SellerID, in.BuyerID, in.SellerUserID, in.BuyerUserID} {
		id, err := pgUUID(v)
		if err != nil {
			return ErrInvalid
		}
		ids[i] = id
	}
	binding, seller, buyer, sellerUser, buyerUser := ids[0], ids[1], ids[2], ids[3], ids[4]
	if seller == buyer || in.ChangedAt.IsZero() {
		return ErrInvalid
	}
	status := StatusActive
	switch in.Status {
	case "active":
	case "disconnected", "blocked":
		status = StatusReadOnly
	default:
		return ErrInvalid
	}
	at := pgtype.Timestamptz{Time: in.ChangedAt, Valid: true}

	var (
		conv  chatdb.Conversation
		event string
	)
	err := s.store.ExecTx(ctx, func(q chatdb.Querier) error {
		if err := q.UpsertBusinessMember(ctx, chatdb.UpsertBusinessMemberParams{BusinessID: seller, UserID: sellerUser}); err != nil {
			return err
		}
		if err := q.UpsertBusinessMember(ctx, chatdb.UpsertBusinessMemberParams{BusinessID: buyer, UserID: buyerUser}); err != nil {
			return err
		}
		cur, err := q.GetConversationByBindingForUpdate(ctx, binding)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			cur, err = q.CreateConversation(ctx, chatdb.CreateConversationParams{
				BindingID: binding, SellerID: seller, BuyerID: buyer, Status: status, StatusSyncedAt: at,
			})
			if err != nil {
				return err
			}
			for _, p := range []chatdb.UpsertParticipantParams{
				{ConversationID: cur.ID, BusinessID: seller, Role: "seller"},
				{ConversationID: cur.ID, BusinessID: buyer, Role: "buyer"},
			} {
				if err := q.UpsertParticipant(ctx, p); err != nil {
					return err
				}
			}
			event = "connected"
			if status == StatusReadOnly {
				event = systemEventFor(in.Status)
			}
		case err != nil:
			return err
		case in.ChangedAt.After(cur.StatusSyncedAt.Time) && cur.Status != status:
			cur, err = q.SetConversationStatus(ctx, chatdb.SetConversationStatusParams{ID: cur.ID, Status: status, StatusSyncedAt: at})
			if err != nil {
				return err
			}
			event = systemEventFor(in.Status)
		case in.ChangedAt.After(cur.StatusSyncedAt.Time):
			cur, err = q.SetConversationStatus(ctx, chatdb.SetConversationStatusParams{ID: cur.ID, Status: cur.Status, StatusSyncedAt: at})
			if err != nil {
				return err
			}
		}
		conv = cur
		return nil
	})
	if err != nil || event == "" {
		return err
	}
	msg, err := s.systemMessage(ctx, conv.ID, event)
	if err != nil {
		return err
	}
	s.publish(ctx, conv.ID, msg)
	return nil
}

func systemEventFor(bindingStatus string) string {
	switch bindingStatus {
	case "blocked":
		return "blocked"
	case "disconnected":
		return "disconnected"
	default:
		return "reconnected"
	}
}

var systemPreview = map[string]string{
	"connected":    "You are now connected",
	"reconnected":  "Connection restored",
	"disconnected": "Connection ended",
	"blocked":      "Connection ended",
}

// systemMessage appends a "connected / disconnected / ..." line. Unlike a
// person's message it is allowed in a read-only conversation, has no sender and
// needs no client_msg_id.
func (s *Service) systemMessage(ctx context.Context, conv pgtype.UUID, event string) (Message, error) {
	payload, _ := json.Marshal(map[string]string{"event": event})
	var row chatdb.Message
	err := s.store.ExecTx(ctx, func(q chatdb.Querier) error {
		n, err := q.NextSeq(ctx, chatdb.NextSeqParams{ID: conv, Preview: pgtype.Text{String: systemPreview[event], Valid: true}, System: true})
		if err != nil {
			return err
		}
		row, err = q.InsertMessage(ctx, chatdb.InsertMessageParams{ConversationID: conv, Seq: n.LastSeq, Kind: KindSystem, Payload: payload})
		if err != nil {
			return err
		}
		return q.TouchParticipants(ctx, chatdb.TouchParticipantsParams{ConversationID: conv, LastMessageAt: n.LastMessageAt})
	})
	if err != nil {
		return Message{}, err
	}
	return toMessage(row), nil
}
