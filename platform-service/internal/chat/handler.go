package chat

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/middleware"
)

const (
	readLimit    = 16 << 10
	writeTimeout = 10 * time.Second
	pingEvery    = 30 * time.Second
)

// Handler serves the chat HTTP + WebSocket endpoints. Routes expect to sit
// behind middleware.JWTAuth.
type Handler struct {
	Service *Service
	Hub     *Hub
	Logger  *zap.Logger
	// InternalToken guards the service-to-service sync endpoint (the API sends
	// it as X-Internal-Token). Empty disables that endpoint.
	InternalToken string
}

// Routes registers the endpoints on mux (Go 1.22+ method/wildcard patterns).
func (h *Handler) Routes(mux *http.ServeMux, auth func(http.Handler) http.Handler) {
	// Every authenticated chat request also counts as a sign of life for presence.
	api := func(f http.HandlerFunc) http.Handler { return auth(h.touch(f)) }
	mux.Handle("POST /api/v1/chat/conversations", api(h.openConversation))
	mux.Handle("GET /api/v1/chat/conversations", api(h.listConversations))
	mux.Handle("GET /api/v1/chat/conversations/{id}/messages", api(h.history))
	mux.Handle("POST /api/v1/chat/conversations/{id}/messages", api(h.send))
	mux.Handle("POST /api/v1/chat/conversations/{id}/read", api(h.markRead))
	mux.Handle("PUT /api/v1/chat/conversations/{id}/mute", api(h.mute))
	mux.Handle("PUT /api/v1/chat/conversations/{id}/archive", api(h.archive))
	mux.Handle("POST /api/v1/chat/messages/{id}/report", api(h.report))
	mux.HandleFunc("POST /internal/v1/chat/bindings/{id}/orders", h.orderCard)
	mux.HandleFunc("PUT /internal/v1/chat/bindings/{id}", h.syncBinding)
	mux.Handle("POST /api/v1/chat/conversations/{id}/typing", api(h.setTyping))
	mux.Handle("GET /api/v1/chat/conversations/{id}/typing", api(h.peerTyping))
	mux.Handle("GET /api/v1/chat/presence", api(h.presence))
	mux.Handle("GET /api/v1/chat/ws", auth(http.HandlerFunc(h.ws)))
}

func (h *Handler) openConversation(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		BindingID string `json:"binding_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	conv, err := h.Service.OpenConversation(r.Context(), me, req.BindingID)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, conv)
}

func (h *Handler) listConversations(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	convs, err := h.Service.ListConversations(r.Context(), me, r.URL.Query().Get("archived") == "true")
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": convs})
}

func (h *Handler) history(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before_seq"), 10, 64)
	after, _ := strconv.ParseInt(q.Get("after_seq"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	msgs, err := h.Service.History(r.Context(), me, r.PathValue("id"), before, after, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

// httpSource is the presence source shared by all of a user's plain HTTP calls.
const httpSource = "http"

// touch marks the caller online (best effort, never delays or fails the request).
func (h *Handler) touch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.Service.Presence != nil {
			if me, ok := middleware.UserID(r.Context()); ok {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 300*time.Millisecond)
				_ = h.Service.Presence.Touch(ctx, me, httpSource)
				cancel()
			}
		}
		next.ServeHTTP(w, r)
	})
}

// setTyping is POST /conversations/{id}/typing {"typing": true|false}: the
// client sends true every couple of seconds while the person types.
func (h *Handler) setTyping(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		Typing bool `json:"typing"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if err := h.Service.SetTyping(r.Context(), me, r.PathValue("id"), req.Typing); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// peerTyping is GET /conversations/{id}/typing: is the other person typing now?
func (h *Handler) peerTyping(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	on, err := h.Service.PeerTyping(r.Context(), me, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"typing": on})
}

// presence answers GET /presence?ids=a,b,c with {"online": {"a": true, ...}}.
// Up to 100 ids; an id that is not online is simply absent.
func (h *Handler) presence(w http.ResponseWriter, r *http.Request) {
	var ids []string
	for _, raw := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id, err := normalizeID(strings.TrimSpace(raw)); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	online := map[string]bool{}
	for id, on := range h.Service.OnlineUsers(r.Context(), ids) {
		if on {
			online[id] = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"online": online})
}

// send is the REST way to write a message (the WebSocket does the same through
// the same service call); the stored message is also pushed to live sockets.
func (h *Handler) send(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		ClientMsgID string          `json:"client_msg_id"`
		Kind        string          `json:"kind"`
		Body        string          `json:"body"`
		Payload     json.RawMessage `json:"payload"`
		ReplyToID   string          `json:"reply_to_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	m, err := h.Service.Send(r.Context(), me, r.PathValue("id"), SendInput{ClientMsgID: req.ClientMsgID, Kind: req.Kind, Body: req.Body, Payload: req.Payload, ReplyToID: req.ReplyToID})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

// markRead moves the caller's read position: {"up_to_seq": N} or {} for
// "everything so far".
func (h *Handler) markRead(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		UpToSeq int64 `json:"up_to_seq"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
			return
		}
	}
	if err := h.Service.MarkRead(r.Context(), me, r.PathValue("id"), req.UpToSeq); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// report is POST /messages/{id}/report {"reason": "spam|abuse|fraud|other", "note": "..."}.
func (h *Handler) report(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if err := h.Service.Report(r.Context(), me, r.PathValue("id"), req.Reason, req.Note); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// mute is PUT /conversations/{id}/mute {"until": "<RFC 3339 time>"}; null unmutes.
func (h *Handler) mute(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		Until *time.Time `json:"until"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if err := h.Service.SetMuted(r.Context(), me, r.PathValue("id"), req.Until); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// archive is PUT /conversations/{id}/archive {"archived": true|false}.
func (h *Handler) archive(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())
	var req struct {
		Archived bool `json:"archived"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if err := h.Service.SetArchived(r.Context(), me, r.PathValue("id"), req.Archived); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) internalAuthorized(w http.ResponseWriter, r *http.Request) bool {
	got := r.Header.Get("X-Internal-Token")
	if h.InternalToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(h.InternalToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

// orderCard is POST /internal/v1/chat/bindings/{id}/orders: the API reports an
// order's progress into the connection's thread.
func (h *Handler) orderCard(w http.ResponseWriter, r *http.Request) {
	if !h.internalAuthorized(w, r) {
		return
	}
	var in OrderCard
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	m, err := h.Service.PostOrderCard(r.Context(), r.PathValue("id"), in)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// syncBinding is PUT /internal/v1/chat/bindings/{id}: the API tells chat the
// current state of a connection. Not reachable with a user token; callers must
// present the shared internal token.
func (h *Handler) syncBinding(w http.ResponseWriter, r *http.Request) {
	if !h.internalAuthorized(w, r) {
		return
	}
	var in BindingSync
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.BindingID != r.PathValue("id") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if err := h.Service.SyncBinding(r.Context(), in); err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Wire format. Client -> server: {"conversation_id": "...", "client_msg_id": "<uuid>", "body": "..."}.
// Server -> client: {"type":"message","message":{...}} for every message in
// the user's conversations (their own included, which doubles as the ack), or
// {"type":"error","error":"..."} when a send was rejected.
type inbound struct {
	// Type is "message" (default) or "typing".
	Type           string          `json:"type"`
	ConversationID string          `json:"conversation_id"`
	ClientMsgID    string          `json:"client_msg_id"`
	Kind           string          `json:"kind"`
	Body           string          `json:"body"`
	Payload        json.RawMessage `json:"payload"`
	ReplyToID      string          `json:"reply_to_id"`
	Typing         bool            `json:"typing"`
}

type outbound struct {
	Type    string   `json:"type"`
	Message *Message `json:"message,omitempty"`
	Typing  *Typing  `json:"typing,omitempty"`
	Error   string   `json:"error,omitempty"`
}

func (h *Handler) ws(w http.ResponseWriter, r *http.Request) {
	me, _ := middleware.UserID(r.Context())

	c, ok := h.Hub.add(me)
	if !ok {
		http.Error(w, `{"error":"shutting down"}`, http.StatusServiceUnavailable)
		return
	}
	defer h.Hub.remove(c)

	// Presence: this socket is a source of "online" while it is open. It is
	// renewed on every ping and dropped on exit; if the node dies instead, it
	// lapses by itself after PresenceTTL.
	source := "ws:" + newSourceID()
	if h.Service.Presence != nil {
		_ = h.Service.Presence.Touch(r.Context(), me, source)
		defer func() {
			_ = h.Service.Presence.Leave(context.WithoutCancel(r.Context()), me, source)
		}()
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already wrote the HTTP error
	}
	conn.SetReadLimit(readLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Reader: client frames -> service.Send. When it ends, the connection is over.
	readErr := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				readErr <- err
				return
			}
			var in inbound
			if json.Unmarshal(data, &in) != nil {
				h.reply(ctx, conn, outbound{Type: "error", Error: "invalid frame"})
				continue
			}
			if in.Type == "typing" {
				if err := h.Service.SetTyping(ctx, me, in.ConversationID, in.Typing); err != nil {
					h.reply(ctx, conn, outbound{Type: "error", Error: errorText(err)})
				}
				continue
			}
			if _, err := h.Service.Send(ctx, me, in.ConversationID, SendInput{ClientMsgID: in.ClientMsgID, Kind: in.Kind, Body: in.Body, Payload: in.Payload, ReplyToID: in.ReplyToID}); err != nil {
				h.reply(ctx, conn, outbound{Type: "error", Error: errorText(err)})
			}
		}
	}()

	// Writer: hub -> client, plus keepalive pings.
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case e := <-c.send:
			if !h.reply(ctx, conn, outbound{Type: e.Type, Message: e.Message, Typing: e.Typing}) {
				return
			}
		case <-ping.C:
			if h.Service.Presence != nil {
				_ = h.Service.Presence.Touch(ctx, me, source)
			}
			pctx, pcancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pctx)
			pcancel()
			if err != nil {
				conn.Close(websocket.StatusGoingAway, "ping failed")
				return
			}
		case <-c.done:
			conn.Close(websocket.StatusGoingAway, "server shutting down")
			return
		case err := <-readErr:
			if websocket.CloseStatus(err) == -1 && !errors.Is(err, context.Canceled) {
				h.Logger.Debug("chat ws read ended", zap.Error(err))
			}
			conn.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

// newSourceID is a random id for one WebSocket connection's presence entry.
func newSourceID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Handler) reply(ctx context.Context, conn *websocket.Conn, o outbound) bool {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	data, _ := json.Marshal(o)
	return conn.Write(wctx, websocket.MessageText, data) == nil
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errorText(err)})
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errorText(err)})
	case errors.Is(err, ErrReadOnly):
		writeJSON(w, http.StatusConflict, map[string]string{"error": errorText(err)})
	case errors.Is(err, ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": errorText(err)})
	default:
		h.Logger.Error("chat request failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func errorText(err error) string {
	switch {
	case errors.Is(err, ErrInvalid):
		return "invalid request"
	case errors.Is(err, ErrNotFound):
		return "conversation not found"
	case errors.Is(err, ErrForbidden):
		return "not a participant of this conversation"
	case errors.Is(err, ErrReadOnly):
		return "this conversation is read-only"
	default:
		return "internal error"
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
