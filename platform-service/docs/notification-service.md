# Notification design

Status: proposal. Builds on `notifications.jobs` (migration 000003) and the existing worker. New tables in migration `000009_notifications` (`main_db`, schema `notifications`).

## 1. What it does

When something happens that a person should know about, the app tells them in the right places:

| Channel | Where the user sees it | Used for |
| --- | --- | --- |
| **In-app inbox** | Bell icon list with a badge count | Everything except chat messages |
| **Push** | Phone notification (Expo → FCM / APNs) | Anything time-sensitive: new order, order dispatched, invite accepted, chat message |
| **SMS** | Text message | Invites to people **not yet on the app**; OTP stays in `auth` as today |
| **Email** | Email | Invites by email; later: daily summary, invoices |

Users control what they get per category and channel, can set quiet hours, and can never miss security alerts.

## 2. Architecture

```mermaid
flowchart LR
  api["main API"]
  chat["chat service"]
  db[("main_db<br/>notifications.*")]
  worker["worker"]
  expo["Expo push"]
  sms["SMS provider<br/>(MSG91)"]
  mail["Email provider<br/>(SES)"]
  redis[("Redis")]
  gw["WebSocket gateway"]
  app["Mobile app"]

  api -->|"event + job in one transaction"| db
  chat -->|"POST /internal/notify"| api
  worker -->|"claim job"| db
  worker -->|"inbox + deliveries"| db
  worker --> expo --> app
  worker --> sms
  worker --> mail
  worker -->|"publish notification.new"| redis --> gw --> app
  app -->|"GET /notifications, mark read"| api
```

- **No new service.** The main API writes jobs, the existing worker sends them, and the WebSocket gateway built for chat also updates the bell badge live.
- **Same transaction as the event** (outbox pattern). `INSERT INTO commerce.orders …` and `INSERT INTO notifications.jobs …` commit together, so an order can never exist without its notification, and a rolled-back order never sends one.

## 3. What gets sent (catalog)

Each type is defined once in Go (`internal/notify/catalog.go`) with its category, recipients, template and urgency.

| Type | Who receives it | Category | Urgent* | Example text |
| --- | --- | --- | --- | --- |
| `invite.received` | Invited person (push if on the app, else SMS / email) | connections | no | "Sharma Wholesale invited you to their store" |
| `binding.connected` | Seller | connections | no | "Gupta Kirana joined your store" |
| `binding.disconnected` | The other side | connections | no | "Sharma Wholesale removed you from their store" |
| `order.placed` | Seller | orders | **yes** | "New order #1042 from Gupta Kirana · ₹12,900" |
| `order.accepted` | Buyer | orders | no | "Order #1042 accepted" |
| `order.rejected` | Buyer | orders | no | "Order #1042 rejected: out of stock" |
| `order.dispatched` | Buyer | orders | no | "Order #1042 is on the way" |
| `order.delivered` | Buyer, seller | orders | no | "Order #1042 delivered" |
| `order.cancelled` | The other side | orders | **yes** | "Order #1042 cancelled by Gupta Kirana" |
| `stock.low` | Seller | stock | no | "Low stock: Basmati 5kg, 4 bags left in MIDC Godown" |
| `chat.message` | Other participant (push only, no inbox) | chat | no | "Sharma Wholesale: Rs 430 per bag for 50+" |
| `business.verified` / `business.rejected` | Owner | account | no | "Your business is verified" |
| `security.new_login` | User | account | **yes** | "New login on Android, Pune" |

\* **Urgent** ignores quiet hours (still respects "off" preferences, except account alerts).

## 4. Default preferences

Only the rows a user changes are stored in `notifications.preferences`; everything else comes from this table in code.

| Category | Push | In-app | SMS | Email | Can turn off? |
| --- | --- | --- | --- | --- | --- |
| orders | on | on | off | off | yes |
| connections | on | on | off | off | yes |
| chat | on | — | off | off | yes (or mute one chat) |
| stock | on | on | off | off | yes |
| account | on | on | off | on | push and in-app: **no** (enforced by a CHECK) |
| updates (later, product news) | off | on | off | off | yes |

SMS and email are used for invites to people who are not users yet (no preferences exist for them), and OTP is handled by `auth` directly.

## 5. Tables

Full DDL with every constraint: `000009_notifications.up.sql`.

```mermaid
erDiagram
  jobs ||--o{ inbox : "creates"
  jobs ||--o{ deliveries : "creates"
  users ||--o{ devices : "has phones"
  users ||--o| user_settings : "language, quiet hours"
  users ||--o{ preferences : "on/off overrides"
  users ||--o{ inbox : "bell list"
  inbox ||--o{ deliveries : "sent as"
  devices ||--o{ deliveries : "push to"

  jobs {
    uuid id PK
    text job_type "notify"
    jsonb payload
    text status
    text dedupe_key UK "new"
  }
  devices {
    uuid id PK
    uuid user_id FK
    text platform "android | ios | web"
    text push_token UK
    timestamptz disabled_at
  }
  user_settings {
    uuid user_id PK
    text language "en | hi"
    text timezone
    time quiet_start
    time quiet_end
  }
  preferences {
    uuid user_id PK
    text category PK
    text channel PK
    bool enabled
  }
  inbox {
    uuid id PK
    uuid user_id FK
    text type "order.placed"
    text title
    text body
    jsonb data "deep link"
    timestamptz read_at
  }
  deliveries {
    uuid id PK
    uuid job_id FK
    uuid device_id FK
    text channel "push | sms | email"
    text status "pending | sent | delivered | failed | skipped"
    text skip_reason
  }
```

### 5.1 `jobs` (existing, one new column)

| Field | Meaning |
| --- | --- |
| `dedupe_key` | **New.** Stops the same notification being queued twice. `stock.low:<variant>:2026-10-09` allows one low-stock alert per variant per day. Enqueue with `ON CONFLICT (dedupe_key) DO NOTHING`. |

A notify job's `payload`: `{"type":"order.placed","business_id":"…","data":{"order_id":"…","order_no":1042,"buyer_name":"Gupta Kirana","total":"12900.00"}}`. The worker turns `business_id` into the users to notify.

### 5.2 `devices`: phones that can receive push

| Field | Meaning |
| --- | --- |
| `user_id` | Who is logged in on this phone |
| `session_id` | The login session; logging out disables this device |
| `platform` | `android`, `ios`, `web` |
| `provider` | `expo` today; `fcm`/`apns` if you ever leave Expo |
| `push_token` | Expo push token. Unique: when a different user logs in on the same phone, the row moves to them |
| `app_version` | To debug "notifications don't work on old versions" |
| `last_seen_at` | Updated when the app opens; devices unused for 60 days are disabled as `stale` |
| `disabled_at`, `disabled_reason` | `logout`, `unregistered` (app uninstalled, from Expo receipts), `invalid_token`, `stale` |

### 5.3 `user_settings`: language and quiet hours

| Field | Meaning |
| --- | --- |
| `language` | `en` or `hi`; templates exist in both |
| `timezone` | Default `Asia/Kolkata` |
| `quiet_start`, `quiet_end` | e.g. 22:00–07:00. Non-urgent push is held until `quiet_end` (the job is re-queued with `run_after`); the inbox entry still appears immediately |

### 5.4 `preferences`: on/off overrides

| Field | Meaning |
| --- | --- |
| `category` | `orders`, `connections`, `chat`, `stock`, `account`, `updates` |
| `channel` | `push`, `in_app`, `sms`, `email` |
| `enabled` | The user's choice. A CHECK forbids turning off `account` on push or in-app |

### 5.5 `inbox`: the bell list

| Field | Meaning |
| --- | --- |
| `user_id` | Who sees it |
| `business_id` | Which business it is about (needed when staff accounts arrive) |
| `type`, `category` | `order.placed`, `orders` |
| `title`, `body` | Already rendered in the user's language, so old entries never change wording |
| `image_key` | Product photo or store logo (private bucket, signed URL) |
| `data` | Where a tap goes: `{"screen":"order","order_id":"…"}` |
| `group_key` | `order:<id>`; push uses it as the collapse id, so "accepted" replaces "placed" on the lock screen |
| `source_job_id` | The job that made it; unique with `user_id`, so a retried job never duplicates a bell entry |
| `read_at` | Empty = unread. Badge = count of unread (partial index, verified index-only scan) |
| `expires_at` | 90 days; a nightly job deletes expired rows |

### 5.6 `deliveries`: log of every send outside the app

| Field | Meaning |
| --- | --- |
| `job_id`, `inbox_id`, `user_id` | What and who. `user_id` is empty for an SMS invite to a non-user |
| `device_id` | Push: which phone |
| `destination` | SMS: phone in E.164 (checked). Email: address |
| `channel`, `type` | `push` / `sms` / `email`, and the notification type |
| `provider`, `provider_ref` | `expo` + ticket id, `msg91` + message id |
| `status` | `pending` → `sent` → `delivered`, or `failed`, or `skipped` |
| `skip_reason` | `preference_off`, `quiet_hours`, `no_device`, `throttled`, `invalid_destination`. Answers "why didn't I get it?" |
| `error`, `attempts` | Provider error text; required when `failed` |

A unique index on `(job_id, channel, device or destination)` means a retried job never pushes twice to the same phone.

## 6. How the worker processes one job

```mermaid
sequenceDiagram
  participant API as main API
  participant DB as main_db
  participant W as worker
  participant R as Redis
  participant E as Expo
  API->>DB: INSERT order + INSERT jobs(notify, order.placed) [one transaction]
  W->>DB: claim job (FOR UPDATE SKIP LOCKED)
  W->>DB: recipients: business owner (later: staff)
  W->>DB: load user_settings, preferences, active devices
  W->>W: render title/body in user's language
  W->>DB: INSERT inbox (if in_app on)
  W->>R: PUBLISH user:{business_id} notification.new
  alt quiet hours and not urgent
    W->>DB: deliveries(push, skipped: quiet_hours), re-queue push job with run_after = quiet_end
  else push on and devices exist
    W->>E: send (batches of up to 100)
    E-->>W: tickets
    W->>DB: deliveries(push, sent, ticket id)
  end
  W->>DB: job status = done
  Note over W,E: ~15 min later, job check_push_receipts reads receipts. DeviceNotRegistered disables the device.
```

Rules the worker follows:

1. **Idempotent.** If the worker crashes halfway, the job is retried; the unique indexes on `inbox` and `deliveries` make the repeat a no-op for anything already done.
2. **Throttle.** `chat.message`: at most one push per conversation per recipient per 30 s (Redis `SETNX pushed:…`). `stock.low`: one per variant per day (`dedupe_key`). Throttled sends are logged as `skipped: throttled`.
3. **Collapse.** Push uses `group_key` as the collapse id, so five order updates show as one notification on the phone.
4. **Badge.** Push includes the unread inbox count, so the app icon badge is right.
5. **Backoff.** Provider errors (5xx, timeouts) use the existing job retry: `run_after = now() + 2^attempts minutes`, up to `max_attempts`.

## 7. Providers

| Channel | Provider | Notes |
| --- | --- | --- |
| Push | **Expo Push API** | You already use Expo. Send returns tickets; check receipts later and disable devices that return `DeviceNotRegistered`. |
| SMS | **MSG91** (or similar Indian provider) | Commercial SMS in India must use a sender ID and message templates registered on the **DLT platform** (TRAI rules). Register the invite template before launch. |
| Email | **Amazon SES** (or similar) | Set up SPF, DKIM and DMARC on your domain, or emails land in spam. |

Each provider sits behind a small Go interface (`Sender.Send(ctx, msg) (ref string, err error)`), so it can be swapped or faked in tests.

## 8. API

```
# app → main API (access token)
POST   /api/v1/notifications/devices              {push_token, platform, app_version}   on login and app open
DELETE /api/v1/notifications/devices/{token}      on logout
GET    /api/v1/notifications?cursor=              bell list, newest first
GET    /api/v1/notifications/unread-count
POST   /api/v1/notifications/{id}/read
POST   /api/v1/notifications/read-all
GET    /api/v1/notifications/preferences          merged: defaults + user overrides
PUT    /api/v1/notifications/preferences          [{category, channel, enabled}]
PUT    /api/v1/notifications/settings             {language, quiet_start, quiet_end}

# chat service → main API (service token, internal only)
POST   /internal/notify                           {type: "chat.message", business_id, data, dedupe_key}
```

Live badge: when the worker inserts an inbox row it publishes `notification.new` to `user:{business_id}` in Redis; the WebSocket gateway (from the chat design) forwards it to the open app.

## 9. Background jobs

| `job_type` | When | Does |
| --- | --- | --- |
| `notify` | Every event | Section 6 |
| `check_push_receipts` | Every 15 min | Reads Expo receipts for `sent` deliveries older than 15 min; marks `delivered` or `failed`; disables dead devices |
| `notifications_cleanup` | Nightly | Deletes inbox rows past `expires_at`, deliveries older than 30 days, `done` jobs older than 7 days; disables devices unseen for 60 days |

The worker needs `SELECT, INSERT, UPDATE, DELETE` on `notifications.*` and `SELECT` on `auth.users`, `business.businesses` (to resolve recipients). Grant narrowly in `03_grants_main_db.sh`.

## 10. PostgreSQL, not MongoDB or a separate store

- **The outbox needs the same transaction as the event.** That only works if the jobs table is in the same database as orders and bindings, which is Postgres `main_db`.
- **Duplicates are prevented by unique indexes**, and data rules by CHECK constraints (verified below).
- **Volume is small.** A few notifications per order and per connection: thousands to low millions of rows, cleaned up after 30–90 days.
- Redis is used only for the live badge (pub/sub) and push throttling, never as the queue, because pub/sub drops messages when no one is listening.

## 11. Verified on Postgres 16 (migrations 001–009)

| Scenario | Result |
| --- | --- |
| Same low-stock alert queued twice in one day | second insert skipped (`dedupe_key`) |
| Same phone token registered by another user | one row, moved to the new user |
| Turn off security alerts on push | rejected |
| Quiet hours with only a start time | rejected |
| Worker retries a job: second inbox row | rejected (`inbox_once_idx`) |
| Notification type `OrderPlaced` | rejected (must be `order.placed`) |
| Delivery marked `skipped` without a reason | rejected |
| Retry pushes again to the same device | rejected (`deliveries_once_idx`) |
| SMS to `9876543210` | rejected (must be E.164) |
| Delivery marked `failed` without an error | rejected |
| Expo says `DeviceNotRegistered` | device disabled, 0 active devices |
| Badge count query | index-only scan on `inbox_unread_idx` |

## 12. Build order

1. Migration 009; device registration from the app; `notify` job with push for `order.placed`.
2. Inbox (bell list, unread count, mark read) and the rest of the order and connection types.
3. Preferences and quiet hours screens.
4. `check_push_receipts` and nightly cleanup.
5. SMS invites (after DLT template approval) and email invites.
6. Chat push via `/internal/notify`; live badge over the WebSocket.

## 13. Open decisions

| Question | Recommendation |
| --- | --- |
| Daily summary email for sellers ("12 orders, 3 low-stock items")? | Later; it is one more job type reading existing tables. |
| WhatsApp messages for invites and order updates? | Popular with Indian retailers. Add as a channel later via the WhatsApp Business API; needs approved templates like SMS. |
| Staff accounts | Recipients become "owner + staff with the right role"; tables already key on `user_id`. |
| Marketing / product announcements | Category `updates`, off for push by default; needs an admin send screen. |