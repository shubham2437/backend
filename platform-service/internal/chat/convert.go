package chat

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

func pgUUID(s string) (pgtype.UUID, error) {
	raw, err := authkit.ParseUUID(s)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: raw, Valid: true}, nil
}

func idStr(u pgtype.UUID) string { return authkit.FormatUUID(u.Bytes) }

func optID(u pgtype.UUID) *string {
	if !u.Valid {
		return nil
	}
	s := idStr(u)
	return &s
}

func optTime(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

func optText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}

func toConversation(c chatdb.Conversation) Conversation {
	return Conversation{
		ID: idStr(c.ID), BindingID: idStr(c.BindingID), SellerID: idStr(c.SellerID), BuyerID: idStr(c.BuyerID),
		Status: c.Status, LastSeq: c.LastSeq, LastMessageAt: optTime(c.LastMessageAt),
		LastMessagePreview: optText(c.LastMessagePreview), CreatedAt: c.CreatedAt.Time,
	}
}

func toSummary(r chatdb.ListInboxRow) ConversationSummary {
	peers := make([]string, len(r.PeerUserIds))
	for i, u := range r.PeerUserIds {
		peers[i] = idStr(u)
	}
	return ConversationSummary{
		Conversation: Conversation{
			ID: idStr(r.ID), BindingID: idStr(r.BindingID), SellerID: idStr(r.SellerID), BuyerID: idStr(r.BuyerID),
			Status: r.Status, LastSeq: r.LastSeq, LastMessageAt: optTime(r.LastMessageAt),
			LastMessagePreview: optText(r.LastMessagePreview), CreatedAt: r.CreatedAt.Time,
		},
		MyBusinessID: idStr(r.MyBusinessID), MyRole: r.MyRole, PeerBusinessID: idStr(r.PeerBusinessID),
		Unread: int(r.Unread), MutedUntil: optTime(r.MutedUntil), ArchivedAt: optTime(r.ArchivedAt),
		LastSenderBusinessID: optID(r.LastSenderBusinessID), PeerUserIDs: peers,
	}
}

func toMessage(m chatdb.Message) Message {
	return Message{
		ID: idStr(m.ID), ConversationID: idStr(m.ConversationID), Seq: m.Seq,
		SenderBusinessID: optID(m.SenderBusinessID), SenderUserID: optID(m.SenderUserID), ClientMsgID: optID(m.ClientMsgID),
		Kind: m.Kind, Body: optText(m.Body), Payload: m.Payload, ReplyToID: optID(m.ReplyToID),
		EditedAt: optTime(m.EditedAt), DeletedAt: optTime(m.DeletedAt), CreatedAt: m.CreatedAt.Time,
		Attachments: []Attachment{},
	}
}

func toAttachment(a chatdb.Attachment) Attachment {
	out := Attachment{ID: idStr(a.ID), FileKey: a.FileKey, MimeType: a.MimeType, SizeBytes: a.SizeBytes}
	if a.Width.Valid {
		out.Width = &a.Width.Int32
	}
	if a.Height.Valid {
		out.Height = &a.Height.Int32
	}
	return out
}
