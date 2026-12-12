# Chat design: seller ↔ buyer messaging

Status: proposal. A separate `chat` service with its own `chat_db`, next to the main API (`main_db`: auth, business, store, network, catalog, inventory, commerce). Schema: `chat_db.sql`.

## 1. What chat does

- A **seller and a connected buyer** can message each other. One conversation per `network.iam_binding` (one per seller–buyer pair).
- Messages: **text, images, PDFs, product cards** ("Basmati 5kg, ₹450") and **order cards** ("Order #1042, dispatched"), plus **system lines** ("Connected", "Disconnected").
- Realtime delivery while the app is open; **push notification** when it is closed.
- **Unread counts**, read receipts ("Seen"), typing indicator, online dot.
- Reply to a message, edit text (15 min), delete for everyone (15 min), mute, archive, report.
- **Disconnect or block ends sending, not history.** The conversation becomes read-only for both sides; reconnecting makes it active again.

Out of scope for v1: group chats, voice notes, video calls, message search, end-to-end encryption, staff accounts (the schema is ready for them).

## 2. Architecture

```mermaid
flowchart LR
  app["Mobile app (Expo)"]
  subgraph CHAT["chat service (Go)"]
    ws["WebSocket gateway"]
    api["Chat REST API"]
  end
  redis[("Redis<br/>pub/sub + presence")]
  chatdb[("chat_db")]
  main["main API"]
  maindb[("main_db")]
  worker["worker"]
  push["Expo push<br/>(FCM / APNs)"]
  s3[("private bucket")]

  app <-->|"live events"| ws
  app -->|"send, history, read"| api
  api --> chatdb
  api -->|"publish"| redis
  redis -->|"fan-out"| ws
  app -->|"upload via signed URL"| s3
  main --> maindb
  maindb -->|"notifications.jobs"| worker
  worker -->|"binding changed"| api
  api -->|"recipient offline"| main
  worker --> push
```

| Piece | Job |
| --- | --- |
| **WebSocket gateway** | Holds one connection per open app. Pushes new messages, read receipts and typing to the user. Stateless; any number of pods. |
| **Chat REST API** | Sends messages, loads history, marks read, uploads, edits, deletes. Every write goes through REST, so it works the same with or without a socket. |
| **Redis** | Pub/sub fans an event out to whichever gateway pod holds the recipient's socket. Also holds short-lived presence (`online:{business}`) and typing keys. Nothing permanent lives here. |
| **chat_db** | Conversations, participants, messages, attachments, reports. The only source of truth for chat. |
| **main API + worker** | Owns connections. Tells chat when a binding is created, disconnected, blocked or reconnected. Sends push notifications through the existing `notifications.jobs` queue. |

Why a separate service and database: chat traffic (many small writes, long-lived sockets) has a different shape from the store and order API. It can scale and be deployed on its own, and `chat_db` keeps no foreign keys into `main_db`, as the original design required.

## 3. Who can chat (the connection rule)

Chat follows `network.iam_binding` and keeps its own copy in `chat.conversations.status`:

| Binding in main_db | Conversation in chat_db | Effect |
| --- | --- | --- |
| created (invite accepted) | created, `active` | System line "Connected"; both can send |
| `disconnected` | `read_only` | History visible to both; sending returns 403 |
| `blocked` | `read_only` | Same; seller's choice is not shown to the buyer beyond "You can't reply" |
| reconnected | `active` | System line "Reconnected"; old history still there |

**How the copy stays in sync** (no cross-database calls on the hot path):

```mermaid
sequenceDiagram
  participant M as main API
  participant DB as main_db
  participant W as worker
  participant C as chat service
  M->>DB: UPDATE iam_binding status, INSERT iam_binding_events, INSERT notifications.jobs chat_sync_binding (one transaction)
  W->>DB: claim job (FOR UPDATE SKIP LOCKED)
  W->>C: PUT /internal/bindings/{binding_id} {seller_id, buyer_id, status, changed_at}
  C->>C: upsert conversation, ignore if changed_at is older than status_synced_at
  C-->>W: 200 (safe to retry)
```

- The job is written in the **same transaction** as the binding change, so chat can never miss one.
- The call is **idempotent** and carries `changed_at`. A retried or late job with an older time is ignored (`status_synced_at` guard), so jobs arriving out of order cannot reopen a disconnected chat.
- Between the binding change and the sync (normally under a second), a message can still go through. That is acceptable for chat; orders and store access check `main_db` directly.

## 4. Data model (`chat_db`)

```
conversations (1 per iam_binding) ──< participants (seller row + buyer row)
       │
       └──< messages (seq 1, 2, 3 …) ──< attachments
                    └──< message_reports
```

| Table | Holds |
| --- | --- |
| `conversations` | `binding_id`, `seller_id`, `buyer_id`, `status`, `last_seq`, last message time and preview |
| `participants` | Per side: `last_read_seq`, mute, archive, and a copy of `last_message_at` for the inbox index |
| `messages` | `seq`, sender, `client_msg_id`, `kind`, `body` or `payload`, reply, edit and delete times |
| `attachments` | File key in the private bucket, type, size, image size |
| `message_reports` | Spam and abuse reports for admin review |

Full DDL with every constraint is in `chat_db.sql`.

### Three decisions that make it reliable

**1. A sequence number per conversation (`seq`).** Every message gets the next number: 1, 2, 3 … The number is taken by incrementing `conversations.last_seq` in the same statement that inserts the message, so two people sending at once get different numbers and the order is the same on every phone.

**2. Unread = numbers, not rows.** Each participant stores only `last_read_seq`.
`unread = conversations.last_seq − participants.last_read_seq`. No "read" row per message, so marking 500 messages read is one update. `last_read_seq` only moves forward (`GREATEST`).

**3. Sync by sequence, realtime as a hint.** Redis pub/sub can drop an event (a pod restarts, the phone loses signal). That is fine: the app remembers the last `seq` it has for each conversation and, on reconnect, asks for everything after it. The socket makes chat fast; the sequence makes it correct.

## 5. Sending a message

```mermaid
sequenceDiagram
  participant A as Seller app
  participant C as chat API
  participant DB as chat_db
  participant R as Redis
  participant G as Gateway (buyer)
  participant B as Buyer app
  A->>A: show message as "sending", create client_msg_id
  A->>C: POST /conversations/{id}/messages {client_msg_id, kind, body}
  C->>DB: one statement: last_seq + 1 (only if active and sender is a participant), insert message, update both participants
  DB-->>C: seq = 5
  C-->>A: 201 {id, seq: 5}
  A->>A: mark "sent"
  C->>R: PUBLISH user:{buyer_id} message.new
  R->>G: event
  G->>B: message.new {seq: 5}
  alt buyer has no live socket
    C->>C: ask main API to queue a push (at most 1 per conversation per 30 s)
  end
  B->>C: POST /conversations/{id}/read {seq: 5}
  C->>R: PUBLISH user:{seller_id} read.updated
```

The insert is one SQL statement (tested in `chat_db.sql`'s test run):

```sql
WITH c AS (
  UPDATE chat.conversations
     SET last_seq = last_seq + 1, last_message_at = now(), last_message_preview = left($body, 120), updated_at = now()
   WHERE id = $conversation AND status = 'active'
     AND EXISTS (SELECT 1 FROM chat.participants p WHERE p.conversation_id = $conversation AND p.business_id = $sender)
  RETURNING id, last_seq, last_message_at
), m AS (
  INSERT INTO chat.messages (conversation_id, seq, sender_business_id, sender_user_id, client_msg_id, kind, body)
  SELECT id, last_seq, $sender, $user, $client_msg_id, 'text', $body FROM c
  RETURNING id, seq
)
UPDATE chat.participants pp
   SET last_message_at = c.last_message_at,
       archived_at     = NULL,                                          -- new message un-archives
       last_read_seq   = CASE WHEN pp.business_id = $sender THEN c.last_seq ELSE pp.last_read_seq END
  FROM c WHERE pp.conversation_id = c.id;
-- 0 rows from c  => not a participant (403) or conversation read-only (403)
```

- **Retries are safe.** If the network drops after the server saved the message, the app sends again with the same `client_msg_id`. The unique index rejects the duplicate and the API returns the message already stored. Nothing is counted twice.
- **The conversation row is the lock.** Sends in one conversation queue behind each other for a millisecond; different conversations never block each other.

## 6. Realtime events

One socket per open app: `wss://chat.<domain>/ws`, authenticated with the same access token as the main API.

| Direction | Event | Payload |
| --- | --- | --- |
| server → app | `message.new` | full message incl. `seq` |
| server → app | `message.updated` | edited or deleted message |
| server → app | `read.updated` | `conversation_id`, `business_id`, `last_read_seq` (shows "Seen") |
| server → app | `typing` | `conversation_id`, `business_id` (expires after 5 s) |
| server → app | `conversation.updated` | `status` changed (active / read_only) |
| server → app | `presence` | `business_id`, `online` |
| app → server | `typing` | `conversation_id` (throttled to 1 per 3 s) |
| app → server | `ping` | every 25 s; server drops sockets silent for 60 s |

Sending a message is **not** a socket event; it is the REST call in section 5, so there is one write path to test and secure.

**Presence:** while a socket is open the gateway refreshes `online:{business_id}` in Redis with a 60 s expiry. Only the other participants of a conversation can see it.

## 7. Push notifications

- After a message is saved, if the recipient has no `online:` key, chat calls the main API's internal endpoint, which writes a `notifications.jobs` row (`chat_message`). The existing worker sends it with Expo push. One push pipeline for the whole app; device tokens stay in `main_db`.
- **Collapse:** at most one push per conversation per 30 s (Redis key `pushed:{conversation}:{business}`), with a collapse key so the phone shows "3 new messages from Sharma Wholesale".
- No push while `muted_until > now()`.
- Push text: sender's business name and the 120-char preview. Product and order cards show "Shared a product" / "Shared order #1042".

## 8. Files and images

1. App asks `POST /uploads` → chat checks participation, returns a presigned PUT URL for the private bucket (`chat/{conversation_id}/{uuid}`), max 20 MB, JPEG / PNG / WebP / PDF.
2. App uploads directly to the bucket, then sends a message of kind `image` or `file` with the file keys.
3. Viewing: `GET /attachments/{id}` checks the viewer is a participant, then returns a signed URL valid for 5 minutes. A disconnected buyer can still open files from the history (read-only), never new ones.

## 9. Product and order cards

Chat cannot join `main_db`, so a card is a **snapshot** in `messages.payload`, taken by the app from data it already has:

```json
{"product_id": "…", "variant_id": "…", "title": "Basmati Rice 5kg", "price": "450.00", "image_key": "…"}
{"order_id": "…", "order_no": 1042, "status": "dispatched", "total": "21500.00"}
```

Tapping a card opens the product or order screen, which loads live data from the main API with its normal access checks. If the buyer was disconnected since, they see "No longer available" instead of the product.

## 10. Edit, delete, report

| Action | Rule | Effect |
| --- | --- | --- |
| Edit | Sender, text only, within 15 min | `body` replaced, `edited_at` set, `message.updated` sent |
| Delete for everyone | Sender, within 15 min | `body` and `payload` cleared, `deleted_at` set, row kept so `seq` has no gap. If it was the latest message, set the conversation preview to "Message deleted". |
| Delete for me | Later | Needs a per-participant hidden list; not in v1 |
| Report | Other participant | Row in `message_reports`; admins review from the back office |

## 11. API

```
# app → chat (access token)
GET    /v1/conversations?cursor=                 inbox: latest first, with unread counts
GET    /v1/conversations/{id}/messages?before_seq=&limit=50    scroll back
GET    /v1/conversations/{id}/messages?after_seq=              catch up after reconnect
POST   /v1/conversations/{id}/messages           {client_msg_id, kind, body | payload | attachment_ids, reply_to_id}
PATCH  /v1/messages/{id}                         edit
DELETE /v1/messages/{id}                         delete for everyone
POST   /v1/conversations/{id}/read               {seq}
POST   /v1/conversations/{id}/mute               {until}
POST   /v1/conversations/{id}/archive | unarchive
POST   /v1/uploads                               presigned upload URL
GET    /v1/attachments/{id}                      signed download URL
POST   /v1/messages/{id}/report                  {reason, note}
GET    /ws                                       WebSocket

# main worker → chat (service token, internal network only)
PUT    /internal/bindings/{binding_id}           {seller_id, buyer_id, status, changed_at}
```

There is no "create conversation" endpoint: conversations exist only because a binding exists. The app opens a chat from the buyer or seller screen with the `binding_id`.

## 12. Security

- **Auth:** chat verifies the main API's access token locally (shared signing key). Add a `business_id` claim to the access token so chat never needs a lookup to know who the caller is. Tokens are short-lived; a revoked session stops working within one token lifetime.
- **Every read and write checks participation** (`participants` row for the caller's business). Return 404 for conversations the caller is not in.
- **Rate limits:** 30 messages per minute per user, 10 uploads per minute, typing events throttled.
- Message text is stored as plain text and rendered as plain text in the app (no HTML), with links detected client-side.
- Database role: the chat service gets its own role on `chat_db` only, like `main_svc` on `main_db`.

## 13. Scale notes

Working assumption for v1: up to 50k businesses, 5k sockets open at once, a few hundred messages per second at peak.

- One Postgres for `chat_db` is plenty. The hot paths are index lookups: `(conversation_id, seq)` for history and `(business_id, last_message_at)` for the inbox.
- Gateways are stateless; add pods behind a load balancer with WebSocket support. Redis pub/sub publishes to `user:{business_id}` channels; each gateway subscribes only for the users connected to it.
- When `messages` grows large (tens of millions of rows), partition it by month on `created_at`. The design needs no other change.

## 14. Build order

1. `chat_db` migration, internal binding sync, conversations created for existing bindings (one-off backfill).
2. REST: send text, history, catch-up, read. App polls at first; this is already usable.
3. WebSocket gateway + Redis: live messages, read receipts, typing, presence.
4. Push notifications through the main worker.
5. Images and PDFs, product and order cards.
6. Edit, delete, mute, archive, report.

## 15. Verified on Postgres 16

| Scenario | Result |
| --- | --- |
| Second conversation for the same seller–buyer pair | rejected |
| Three sends from both sides | `seq` 2, 3, 4 in order (1 is the "Connected" line) |
| Retry of a send with the same `client_msg_id` | rejected, `last_seq` unchanged |
| Business that is not a participant sends | 0 rows, nothing written |
| Unread after seller sends | seller 0, buyer 1 |
| Mark read 4, then a late "read 2" | stays at 4 |
| Catch-up "after seq 2" | returns 3 and 4 |
| Product card without payload | rejected |
| Delete for everyone that keeps the text | rejected; clearing it works |
| Binding disconnected → send | 0 rows (read-only) |
| Older, delayed sync says "active" | ignored, stays read-only |

## 16. Open decisions

| Question | Recommendation |
| --- | --- |
| Should a seller be able to message all buyers at once (broadcast)? | Later, as a "broadcast list" that sends one normal message per conversation, so replies stay private. |
| Can a disconnected buyer still read history? | Yes, read-only. Change to hidden if sellers ask for it. |
| Keep messages forever? | Yes for v1; add a retention policy only if storage or regulation requires it. |
| Staff accounts | `participants` is keyed by business and messages store `sender_user_id`, so staff can join without a schema change. |