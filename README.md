# backend

Backend services for the LocalBizConnect app (the `app/` React Native client
currently runs on dummy data — these services are what eventually replace
that dummy layer).

**Scope, deliberately narrow for now**: Go + Gin + PostgreSQL, plus one Redis
(cache, rate limits, chat pub/sub, presence — see `platform-service/README.md`;
it is optional, Postgres stays the source of truth). No message queue and no
cloud SDKs until there's an actual need for one. Add infrastructure when a real requirement forces it, not in advance.
The one deliberate exception is real-time chat's use of WebSockets, inside
`commerce-service` (see its README) — instant delivery is a genuine, stated
requirement, not a speculative one, so it's an exception made on purpose
rather than scope creep. It's *not* a reason for a dedicated chat service at
this scale — see that README's "why this lives here" note.

## Services

| Service | Folder | Owns |
| --- | --- | --- |
| Platform | `platform-service/` | Email/Google login, session/token issuance, business profile (seller/buyer), email worker |
| Commerce | `commerce-service/` | Products, the seller↔buyer connection, orders, dashboard stats, and real-time chat (buyer↔seller + support — the one place this backend uses WebSockets) |
| Notifications | `notification-service/` | The notification feed / unread count shown on the dashboard (new order, trial ending, etc.) |

**Logging**: no dedicated service for now. Each service logs directly
(stdout/stdlib, structured JSON per the conventions below) — a centralized
log-ingestion service was planned (`backend/shared/logging` +
`log-service`) and deliberately shelved for a later pass once direct
per-service logging has actually been improved and the need for
centralization is real, not speculative.

Each service is its own Go module with its own `go.mod`, its own Postgres
database (or at least its own schema), and its own deployable binary — not a
shared monolith. They talk to each other over HTTP, not by importing each
other's internal packages.

### Design docs

- [`hld-client-integration.md`](./hld-client-integration.md) — the map
  between the RN app (`app/`) and these services: exactly which client file
  and function calls which endpoint, in what shape, and the checklist for
  cutting a service over from the app's current dummy data to the real
  thing.
- [`hld-supplier-bulk-messaging.md`](./hld-supplier-bulk-messaging.md) —
  admin-driven bulk import of wholesale suppliers, and sending one message
  to many users at once (a "campaign"). Extends `platform-service` and
  `notification-service`; no new service, no queue, staged scaling with
  explicit thresholds for when (if ever) that changes.

**These folders currently contain only this documentation.** No `.go` files,
`go.mod`, or subfolders have been created — that's intentional, so the actual
code structure is whatever you build by hand. Each service's `README.md`
describes the recommended layout as a reference, not as something already
scaffolded.

## Conventions shared across all services

### Structure (recommended, not created)

```
<service>/
├── cmd/
│   └── server/
│       └── main.go          # Wires config, DB, router, starts the HTTP server
├── internal/
│   ├── config/               # Env var loading + validation
│   ├── http/
│   │   ├── router.go          # Gin route registration
│   │   ├── middleware/        # Request-ID, recovery, structured-log middleware
│   │   └── handlers/          # One file per resource; handlers depend on
│   │                           # interfaces, not concrete DB types (see Testing)
│   ├── domain/                 # Plain structs + interfaces (no Gin, no SQL here)
│   ├── postgres/               # Interface implementations backed by Postgres
│   │   └── migrations/          # golang-migrate .sql files, numbered
│   └── logging/                 # Structured-logger setup, per service for now
├── go.mod
└── README.md
```

`internal/` (not `pkg/`) because nothing here is meant to be imported by
another service — cross-service communication is HTTP only.

### Why this shape makes unit testing easy

- **Handlers depend on interfaces defined in `domain/`**, not on
  `*sql.DB` or a concrete Postgres struct directly. A handler test passes a
  hand-written or generated fake implementing that interface — no real
  database, no network, no `docker-compose` needed to run `go test ./...`.
- **`postgres/` implementations get their own separate test suite** that
  does hit a real (test) database — these are the few tests allowed to be
  slower/integration-shaped. Keep them behind a build tag or a
  `-short`-skippable check so `go test ./...` in CI can run the fast handler
  tests without a database available.
- **`domain/` has zero framework imports**, so its business-rule tests
  (e.g. "an order can only move from `pending` to `accepted` or `rejected`")
  are trivial table-driven tests.
- Prefer Go's standard `testing` package + `net/http/httptest` for handler
  tests over pulling in a heavier test framework — Gin's `gin.Context` is
  straightforward to drive through `httptest.NewRecorder()`.

### API documentation

- Annotate handlers with [`swaggo/swag`](https://github.com/swaggo/swag)
  comments (`// @Summary`, `// @Param`, `// @Success`, ...) directly above
  each handler function in `internal/http/handlers/`. Generate
  `docs/swagger.json` + a `/swagger/index.html` route from that — the doc
  comments live next to the code they describe, so they don't drift.
- Keep a short `API.md` per service only if swag's generated UI isn't
  enough context (e.g. to document the auth flow's sequencing, not just
  each endpoint in isolation).

### Observability / logs

- Every service logs structured JSON (not printf-style text) directly
  (stdlib `log`/`log/slog` is enough for now — no centralized log service
  yet, see the Services table above) — one log line per request, one line
  per significant business event (order accepted, OTP sent, token
  refreshed), always including a request/correlation ID.
- A request-ID middleware generates (or forwards, if the client already
  sent one) an ID at the top of `internal/http/middleware/`, injects it into
  the request context, and every log line for that request includes it —
  this is what makes "why did this call fail" traceable across services.
- Each service exposes a `GET /healthz` (process is up) and
  `GET /readyz` (DB connection is actually reachable) — cheap to add now,
  expected by any real deployment platform later (k8s, ECS, Fly, ...).
- No log line ever contains a raw password, OTP, or token — log the fact an
  OTP was sent/verified, never the code itself, even in dev.

### Config

- All config through environment variables, loaded and validated once at
  startup in `internal/config/` (fail fast on a missing required var,
  rather than a nil-pointer panic three requests later). A `.env.example`
  per service documents what's required — never commit a real `.env`.

### Migrations

- `internal/postgres/migrations/`, plain numbered `.sql` files via
  [`golang-migrate`](https://github.com/golang-migrate/migrate) — no ORM
  auto-migration magic. Every schema change is a reviewable, ordered file.

## Talking to the RN app

`app/deploy/nginx/` already has a reverse-proxy config assuming a Gin binary
behind Nginx on a loopback port, and `app/src/lib/api/client.ts` +
`refreshLock.ts` already implement the client side of an access+refresh
token pair with single-flight refresh — auth-service's token contract
should match what those files already expect (see that repo's README,
"Dummy auth flow" section, for the exact swap-in steps).
