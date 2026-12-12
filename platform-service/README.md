# platform-service

The platform backend for LocalBizConnect (formerly `auth-service`), made of three
deployables: the **API** (email/password + Google sign-in, email OTP, sessions,
seller/buyer business profile), the **chat** service (realtime seller-buyer
messaging) and the **notification worker** (sends the emails). Go + PostgreSQL. See `../README.md` for cross-service conventions.

## Deployables

| Binary | Port | Does | Postgres role |
| --- | --- | --- | --- |
| `cmd/api` | 10081 | REST API (`/api/v1/auth/*`, `/me`, `/business`, and the seller side: `/store`, `/catalog`, `/inventory` — see `docs/seller-api.md`), health probes. Never sends email — it enqueues jobs. | `main_svc` |
| `cmd/chat` | 10083 | WebSocket + REST for seller-buyer chat (one conversation per connection). Verifies the API's JWTs, never issues them. Own database `chat_db`. | `chat_svc` |
| `cmd/worker` | none | The notification service: polls `notifications.jobs`, sends OTP / password-reset email over SMTP. | `worker_svc` |

One module, one `Dockerfile` (`--build-arg SERVICE=api|chat|worker`, distroless runtime).

## Layout

```
cmd/api, cmd/chat, cmd/worker   the only places dependencies are constructed
internal/
  auth/                   login, register, OTP, sessions, Google, RequireAuth   (schema auth)
    googleauth/           Google ID-token verifier
  business/               business profile + GET /me                            (schema business)
  store/                  the seller's store + sections, and RequireSeller /
                          RequireStore (who may use the seller endpoints)        (schema store)
  catalog/                products, variants, price tiers, attributes            (schema catalog)
  inventory/              warehouses, stock levels, receipts, adjustments,
                          append-only movement ledger                            (schema inventory)
  notification/           job queue (queue.go), worker loop (worker.go), email
                          handlers, mailer/ (SMTP)                              (schema notifications)
  chat/                   conversations, messages, WebSocket hub (handler → service →
                          chatdb.Store; own sqlc package chatdb)                 (chat_db, schema chat)
  chatsync/               the API's client that pushes connection state to chat
  api/router.go           assembles the Gin router from module handlers
  platform/               no business logic: config, db (pool + sqlc output),
                          apierror, logging, middleware, authkit (tokens,
                          passwords, OTP), validator, health, testkit (test fakes)
migrations/main_db/       001 auth · 002 business · 003 notifications · 004 store · 005 network ·
                          006 catalog · 007 inventory · 008 commerce · 009 seed categories (run as main_owner)
migrations/chat_db/       001 chat · 002 read cursors · 003 chat v2 (per-binding) (run as chat_owner)
deploy/postgres/init/     01 roles · 02 databases + CONNECT · 03 main grants · 04 chat grants
deploy/postgres/test_isolation.sh
deploy/env/               *.env.example (committed); *.env (gitignored)
```

`chat_db` holds no foreign keys into `main_db`: business, user and binding ids are plain
UUIDs. Chat trusts the user id inside the verified JWT, so a token revoked in the API
(password change) stays valid in chat until it expires (15 min), and chat cannot show
display names — the client resolves them through the API (by connection id).

Chat needs two facts that live in `main_db`: which accounts act for which business
(`chat.business_members`) and whether a seller-buyer connection is still allowed to talk
(`chat.conversations.status`). The API pushes both after every change to
`network.iam_binding` (invite accepted, buyer suspended / removed / reconnected) with
`PUT /internal/v1/chat/bindings/{id}` on chat, signed with the shared `INTERNAL_API_TOKEN`
(`internal/chatsync`). Chat applies it idempotently and ignores anything older than
`status_synced_at`. The push is best effort — it never fails the seller's request — so
`go run ./cmd/chatsync` (env: `DATABASE_URL` of main_db, `CHAT_INTERNAL_URL`,
`INTERNAL_API_TOKEN`) re-sends every connection; run it after creating chat_db and
whenever chat was down for a change.

Modules do not import each other's internals; the only cross-module edges are
`business → auth` (reads the signed-in user via `auth.UserFromContext`),
`auth → notification` (enqueues email jobs), and `store → auth` plus
`catalog, inventory → store` (they read the caller's business and store from
the `store.RequireSeller` / `RequireStore` middleware; they never take a
business id from the request). `catalog` and `inventory` meet only in SQL (the
stock summary on a product), not in Go.

## Database access model

One Postgres server, two databases, one schema per module. Enforced by
roles and grants, not convention (`deploy/postgres/init/`):

| Role | Used by | Can connect to | Can do |
| --- | --- | --- | --- |
| `main_owner` | `make migrate-main` only | main_db | owns all schemas; DDL |
| `main_svc` | API | main_db | SELECT/INSERT/UPDATE/DELETE on `auth`, `business`, `notifications` |
| `worker_svc` | worker | main_db | SELECT/INSERT/UPDATE on `notifications` only |
| `chat_owner` | `make migrate-chat` only | chat_db | owns schema `chat`; DDL |
| `chat_svc` | chat | chat_db only | SELECT/INSERT/UPDATE/DELETE on `chat` |

`CONNECT` is revoked from `PUBLIC`, `public` schema access is revoked from
`PUBLIC`, and `ALTER DEFAULT PRIVILEGES FOR ROLE main_owner` covers tables and
sequences future migrations create. Passwords come only from env files.
`public` keeps `USAGE` for the two runtime roles because the `citext` type lives
there (they still cannot create anything). `make test-isolation` asserts all of it.

## Run it

```
cp deploy/env/postgres.env.example deploy/env/postgres.env   # same for api / worker
make up               # postgres → migrations (main_db, chat_db) → api + chat + worker
make test-isolation   # proves the grants
make logs
make down             # also deletes the volume (init scripts only run on an empty one)
```

Outside docker, point `DATABASE_URL` at `localhost:5438`. API needs `JWT_SECRET`,
`OTP_SECRET`; the worker needs SMTP settings (Gmail App Password) and holds no
signing secrets. `OTP_DEBUG_ECHO=true` is local dev only.

## Chat

One conversation per connection (`chat.conversations.binding_id`), created by the sync
above. `POST /api/v1/chat/conversations {binding_id}`, `GET /api/v1/chat/conversations`,
`GET /api/v1/chat/conversations/{id}/messages?before_seq=|after_seq=&limit=`, and
`GET /api/v1/chat/ws` (token in `Authorization` or `?access_token=`; full list in
`docs/seller-api.md`). Messages are numbered `seq` 1, 2, 3 … per conversation, so a client
that missed a live event asks for `after_seq=N`; sends carry a `client_msg_id` so a retry
stores one message. When the connection ends the conversation turns `read_only`: history
stays, sending answers 409. Client frame: `{"conversation_id","client_msg_id","body"}`;
server frames: `{"type":"message","message":{…}}` (the sender gets hers back as the ack)
and `{"type":"error","error":"…"}`. Messages are written to `chat_db` first, then pushed to
connected participants; offline users read history on reconnect.

Live delivery goes through Redis pub/sub when `REDIS_URL` is set (see **Redis** below), so a
user on any chat instance receives a message sent through another. Without Redis the in-process
`Hub` delivers on that one instance. Also: read tracking and unread counts, `POST/GET
/conversations/{id}/typing`, `GET /presence?ids=`, and `peer_online` on each inbox row. Not built
yet: push notifications for offline users (the worker's job), group chats.

## Redis

The platform has its **own** Redis (`redis` service in `docker-compose.yml`, host port **6380**,
password from `deploy/env/redis.env`, append-only persistence). It is separate from any other
project's Redis on this machine. **Each process holds its own client**, named in `CLIENT LIST`:

| Process | Client name | Uses it for |
| --- | --- | --- |
| API | `platform-api` | the cache plan below, and rate limits shared across replicas (login / sign-up) |
| chat | `platform-chat` | publish events (messages, typing), **one subscription per process** (`PSUBSCRIBE platform:chat:user:*`), presence, typing |
| worker | `platform-worker` | connected, not used yet: push throttling and cache invalidation arrive with the notification work |

### The cache plan (API)

Defined in one place, `internal/storecache`, with every write path calling its invalidation.

| Key | TTL | Cleared when |
| --- | --- | --- |
| `cache:categories` | 24 h | an admin edits categories |
| `cache:store:{store_id}` (store + business name and logo) | 10 min | the store or the business profile is edited |
| `cache:store:{store_id}:sections` | 10 min | a section is added, renamed or deleted |
| `cache:product:{product_id}` (variants, base prices, tiers, attributes, media keys) | 10 min | the product, a variant, a tier, an attribute or media changes |
| `cache:store:{store_id}:v{ver}:products:{section}:{page}` | 5 min | any product of the store is published, edited, paused or archived: `cache:store:{store_id}:ver` is bumped, so every page goes stale at once |
| `cache:access:{buyer_id}:{store_id}` (allow only) | 30 s | the connection is suspended or removed (deleted in that same request); a paused or closed store is refused by the store profile check |
| `cache:stock:{variant_id}` (status only) | 45 s | never: a short TTL is enough; display only |
| `cache:store:biz:{business_id}` (the seller's own store lookup) | 10 min | as the store profile |

**Only base prices are cached.** A buyer's special price (`iam_binding_prices`) is read from
Postgres on every request and applied on top, so one buyer's price can never reach another.

**Never cached:** exact stock counts and reservations (reserving reads Postgres with the guarded
update), special prices, the seller's own product list and dashboard, orders, search, the chat inbox.

**Rules the code enforces** (`internal/platform/cache`): cache-aside; on write, update Postgres
*then delete* the key (never overwrite); every TTL jittered by +-10%; concurrent misses share one
load; Redis down or slow is a miss, and after one failure a circuit breaker skips Redis for 5 s so
requests do not pay a timeout per cache call. Version counters start at the clock in
milliseconds, so one that was evicted can never reuse a number an old page was cached under.

**Eviction:** this one Redis runs `maxmemory 256mb` with `volatile-lru`: only keys that have a TTL
can be evicted, and every key written here has one (cache entries, version counters, presence,
typing, rate-limit windows). Never `noeviction` for a cache: when memory fills, writes fail and
the API starts returning errors. If the cache later moves to its own instance, give that one
`allkeys-lru` (or `allkeys-lfu` if a few stores get most of the traffic) and keep presence, push
throttles and rate limits on this one.

After changing categories with a migration, clear the key: `redis-cli -a $REDIS_PASSWORD del cache:categories`
(or wait up to 24 h).

Redis only ever moves *signals and copies*: Postgres stays the source of truth for messages,
jobs and stores. So it is optional everywhere. A process started without `REDIS_URL`, or with
Redis down, still works: no cache (reads go to Postgres), per-process rate limits, chat
delivering to its own sockets with presence in memory. go-redis reconnects, and a pub/sub
subscription re-subscribes, by itself when Redis restarts.

Presence: a user is online while any *source* is fresh (60 s): an open WebSocket (renewed by each
ping) or recent chat HTTP calls (the app polls). Typing lasts 5 s unless renewed. Both lapse on
their own, so a killed app or a crashed node needs no cleanup.

Tests use an in-memory Redis by default; point them at the real container with
`REDIS_TEST_URL=redis://:<password>@localhost:6380/0 go test ./...` (the cross-node delivery,
presence, cache and shared-limit tests then run against it).

## Queries (sqlc)

SQL lives in `internal/platform/db/queries/*.sql` (schema-qualified), generated
into `internal/platform/db` by `sqlc generate`; chat has its own set in
`internal/chat/queries` → `internal/chat/chatdb`. Tables live in schemas, so
`sqlc.yaml` has a `rename` block to keep model names short (`db.User`, not
`db.AuthUser`) — add one there when you add a table. `db.Store` (sqlc `Querier`
plus `ExecTx`) is what handlers depend on; tests substitute `testkit.FakeStore`.

## Tests

`go test ./...` — handler tests run against in-memory fakes; no database needed.
The chat tests need a real `chat_db` (numbering, idempotency and CHECKs are the point) and
are skipped unless `CHAT_TEST_DATABASE_URL` is set, e.g.
`postgres://chat_svc:dev-chat-svc@localhost:5438/chat_db?sslmode=disable&search_path=chat`.

## Known gaps (honest list)

- Handlers in `auth` and `business` still hold request parsing, rules and
  `db.Store` calls in one layer. The handler → service → repository split is
  not done; sqlc's `db.Store` is the repository for now. Split a module when its
  rules need testing without HTTP.
- `auth` and `business` share a transaction (registering a business updates the
  user), so they share one sqlc package rather than one per module.
- Dev hot reload (`air`) was dropped; compose builds the real images.
- `docs/*-lld.md` are historical design notes written when this was `auth-service`.
