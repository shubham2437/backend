// Package chatsync tells the chat service about seller-buyer connections.
//
// chat_db is a separate database: chat cannot read network.iam_binding, so the
// API pushes each connection's state to chat after it commits (a buyer accepts
// an invite; a seller suspends, removes or reconnects a buyer). Chat applies it
// idempotently and ignores anything older than what it already has, so a
// repeated or reordered push is harmless.
//
// The push is best effort: a failure is logged and never fails the request that
// caused it. `go run ./cmd/chatsync` re-sends every connection, which repairs
// any push that was lost while chat was down.
package chatsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// State is the payload chat's PUT /internal/v1/chat/bindings/{id} expects.
type State struct {
	BindingID    string    `json:"binding_id"`
	SellerID     string    `json:"seller_id"`
	BuyerID      string    `json:"buyer_id"`
	SellerUserID string    `json:"seller_user_id"`
	BuyerUserID  string    `json:"buyer_user_id"`
	Status       string    `json:"status"`
	ChangedAt    time.Time `json:"changed_at"`
}

// Client calls the chat service. A nil Client does nothing, so tests and a
// deployment without chat need no special cases.
type Client struct {
	URL   string // e.g. http://chat:10083
	Token string // INTERNAL_API_TOKEN
	HTTP  *http.Client
	Log   *zap.Logger
}

// New returns nil when chat is not configured.
func New(url, token string, log *zap.Logger) *Client {
	if url == "" || token == "" {
		return nil
	}
	return &Client{URL: url, Token: token, HTTP: &http.Client{Timeout: 3 * time.Second}, Log: log}
}

// Send pushes one state to chat.
func (c *Client) Send(ctx context.Context, s State) error {
	if c == nil {
		return nil
	}
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.URL+"/internal/v1/chat/bindings/"+s.BindingID, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", c.Token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("chat answered %d", resp.StatusCode)
	}
	return nil
}

// Push reads a connection's current state from main_db and sends it. It runs
// after the change has committed and only logs on failure.
func (c *Client) Push(ctx context.Context, q db.Querier, binding pgtype.UUID) {
	if c == nil {
		return
	}
	// The request may be finished by the time this matters; do not tie the push to it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	row, err := q.GetBindingForSync(ctx, binding)
	if err == nil {
		err = c.Send(ctx, FromRow(row.ID.Bytes, row.SellerID.Bytes, row.BuyerID.Bytes, row.SellerUserID.Bytes, row.BuyerUserID.Bytes, row.Status, row.UpdatedAt.Time))
	}
	if err != nil && c.Log != nil {
		c.Log.Warn("chat sync failed; run `go run ./cmd/chatsync` to repair", zap.String("binding_id", authkit.FormatUUID(binding.Bytes)), zap.Error(err))
	}
}

// FromRow builds the payload from a binding row's columns.
func FromRow(id, seller, buyer, sellerUser, buyerUser [16]byte, status string, changed time.Time) State {
	return State{
		BindingID: authkit.FormatUUID(id), SellerID: authkit.FormatUUID(seller), BuyerID: authkit.FormatUUID(buyer),
		SellerUserID: authkit.FormatUUID(sellerUser), BuyerUserID: authkit.FormatUUID(buyerUser),
		Status: status, ChangedAt: changed,
	}
}
