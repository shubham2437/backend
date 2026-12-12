# LLD: structured logging mechanism for auth-service

**Status**: superseded, not implemented. The centralized `log-service` +
`backend/shared/logging` client this doc depended on were shelved (see
`../../README.md`'s "Logging" note) before either was built out. Logging
is instead implemented directly in-process via `uber-go/zap` — see
`zap-logger-lld.md` for the as-implemented design. Kept here for historical
context only (the request-ID-bridging and business-event-logging reasoning
below informed the zap design too). Do not implement against this doc.

---

*(original planning doc follows, unmodified except this status note)*

**Original status**: planned, not yet wired in. `auth-service` currently
logs through the stdlib `log` package only (4 call sites total, all in
`cmd/server/main.go`: 3× `log.Fatalf`, 1× `log.Printf`) — unstructured text
to stdout, no request-ID correlation, no levels beyond fatal-vs-not. This
document is the design record for replacing that with the shared structured
client, `backend/shared/logging` (its build is in progress — see
`../../log-service/plan.md`; as of this writing only `go.mod` and
`reqid.go` exist there). Implement against this doc; update the "Status"
line to "implemented" once `auth-service` actually imports and wires it.

## Goal

Every log line auth-service emits should be structured JSON, carry the same
request ID the response envelope already carries (see
`error-handling-lld.md` §5), and go through one mechanism — not a mix of
`log.Printf` here and something else there. This mirrors
`../../README.md`'s "Observability / logs" convention: one line per request,
one line per significant business event, always with a correlation ID,
never a raw password/OTP/token.

## 1. Where this code lives

Two separate modules, two separate concerns — deliberately not merged:

```
backend/shared/logging/        (its own Go module — see log-service/plan.md Part A)
├── reqid.go                     WithRequestID / RequestIDFromContext
├── logger.go                    Logger wrapping log/slog
├── middleware.go                 RequestIDMiddleware(), AccessLogMiddleware()
├── client.go                     batches entries, POSTs to log-service, stdout fallback
└── scrub.go                       key-deny-list redaction

backend/auth-service/
├── cmd/server/main.go            constructs the shared logging.Client, passes
│                                   it into Server, defers Client.Close()
└── internal/server/
    └── server.go                  Server gains a Logger/Client field handlers
                                     can call; existing apierror.RequestIDMiddleware
                                     stays the source of truth for the HTTP
                                     request ID (see §3 — bridged, not replaced)
```

`shared/logging` is imported by `auth-service`'s `go.mod` via a module
path (or a local `replace` directive during development, same as any other
versioned dependency) — never copy-pasted, per the shared-client rationale
already in `log-service/README.md`.

## 2. Why this isn't just `internal/apierror` again

`auth-service` already has its own `internal/apierror` package (request ID
+ error/success envelopes, see `error-handling-lld.md`). That package is
**not** duplicated or replaced by `shared/logging` — they solve different
problems:

| | `internal/apierror` | `shared/logging` |
| --- | --- | --- |
| Produces | the JSON **response** sent to the HTTP caller | **log lines** sent to log-service / stdout |
| Request ID | mints/reads it for the response envelope | mints/reads it for log correlation |
| Scope | this service only, no network call | shared across every service, ships data over HTTP to log-service |

Both need a request ID. They must agree on the *same* ID for one request —
that's the bridging problem §3 covers. They do not need to agree on
implementation, package structure, or even which module owns the ID
generation logic; `apierror.RequestIDMiddleware` already decides the ID for
a request (reusing an inbound `X-Request-ID` or minting one), and
`shared/logging` consumes that decision rather than making its own.

## 3. Request-ID bridging (the one integration point that matters)

`apierror.RequestIDMiddleware()` already runs first in `router.go` and sets
the ID on both the Gin context and the request's `context.Context` under
its own unexported key. `shared/logging.RequestIDFromContext` reads a
*different* context key (it's a separate module — it cannot see
`apierror`'s unexported key). Without bridging, every log line would get a
freshly-minted, uncorrelated ID instead of the one already in the response
envelope.

Fix: a tiny adapter middleware, registered immediately after
`apierror.RequestIDMiddleware()`, that copies the already-decided ID across:

```go
// internal/http/router.go
router.Use(apierror.RequestIDMiddleware())
router.Use(func(c *gin.Context) {
    id := apierror.GetRequestID(c)
    ctx := logging.WithRequestID(c.Request.Context(), id)
    c.Request = c.Request.WithContext(ctx)
    c.Next()
})
router.Use(loggingClient.AccessLogMiddleware()) // now sees the same ID
```

This keeps `apierror` as the single place that *decides* the ID (no change
to its existing, already-tested behavior) and makes `shared/logging` a
downstream consumer of that decision, not a second ID-minting authority.

## 4. Per-call-site migration map

Every current `log.*` call in `cmd/server/main.go`, and what it becomes:

| Current | Becomes |
| --- | --- |
| `log.Fatalf("config: %v", err)` | stays `log.Fatalf` — this fires *before* the logging client exists (no config yet means no target URL to send logs to); startup failures this early are necessarily stdlib-only |
| `log.Fatalf("postgres: %v", err)` (`initDB`) | same reasoning — DB isn't up yet, nothing to correlate; stays stdlib `log.Fatalf` |
| `log.Printf("auth-service listening on :%s", cfg.Port)` | `loggingClient.Info(ctx, "server starting", map[string]any{"port": cfg.Port})` — this one fires *after* config + client construction, so it's the first line that should go through the structured path |
| `log.Fatalf("server: %v", err)` (final `router.Run` error) | `loggingClient.Error(ctx, "server exited", err, nil)` **then** `log.Fatalf` — log structured first (best effort; the process is exiting anyway), fall through to the stdlib fatal so the process still exits non-zero even if the logging client itself is the thing that's broken |

No handler-level `log.*` calls exist today to migrate — `internal/server/*.go`
currently has zero logging statements (all error paths go through
`apierror.RespondWithAPIError`, which is a response, not a log line). New
business-event logging (OTP sent, OTP verified, refresh rotated, token
reuse detected) is **new** instrumentation, not a migration — see §5.

## 5. New business-event log lines to add (not currently logged at all)

Matching `../../README.md`'s "one line per significant business event"
convention, and the audit-log events `internal/server/otp_refresh.go`
already records to the DB (`otp_login_success`, `refresh_token_rotated`) —
these should also produce a structured log line, since the DB audit log and
the log-service's queryable log stream serve different consumers (audit log
= compliance/this-user's-history; log-service = ops/debugging-across-services):

| Event | Call site | Fields |
| --- | --- | --- |
| OTP sent | `SendOTP`, after `CreateOTPCode` succeeds | `phone` (consider: last-4-digits only, not full number — TBD at implementation time), never the code itself |
| OTP verification failed | `VerifyOTP`, wrong/expired/no-code branches | `reason` ("wrong_code" \| "expired" \| "not_found" \| "max_attempts") |
| OTP verification succeeded / user created | `VerifyOTP`, success branch | `userId`, `firstLogin` (bool) |
| Refresh token rotated | `Refresh`, success branch | `userId`, `familyId` |
| Refresh token reuse detected | `Refresh`, revoked-family branch | `userId` (if known), `familyId` — **security-relevant, should be level `warn` or above** |
| Account disabled login attempt | `Refresh` / `RequireAuth`, disabled-account branch | `userId` |

**Never log**: the OTP code itself, the raw JWT/access token, the raw
refresh token. `shared/logging.scrub.go`'s key-deny-list is the backstop,
but call sites should not pass these fields in the first place — matching
the discipline already documented inline in `otp_refresh.go` ("Never log the
code itself — only that one was sent, and to whom.").

## 6. What this explicitly does NOT include (yet)

- No OTel tracing integration — this stays plain structured logging +
  request-ID correlation; tracing is a separate, bigger piece of
  infrastructure not justified at this scale yet (see `log-service/plan.md`'s
  own "why two modules, not the reference kit's nine" rationale).
- No log level configuration via env var beyond a hardcoded default — add
  `LOG_LEVEL` to `internal/config` only once there's an actual need to
  dial verbosity per environment.
- No synchronous logging on the request's hot path — `shared/logging.Client`
  buffers and flushes asynchronously (see `log-service/plan.md` Part A); a
  log-service outage must never add latency to, or fail, an auth-service
  request.
- No change to `internal/apierror`'s existing request-ID behavior — §3's
  bridge is additive, not a replacement.

## 7. Testing plan

1. **Bridging test**: a request through the full middleware chain
   (`apierror.RequestIDMiddleware` → bridge → `AccessLogMiddleware`)
   produces one access-log entry whose `request_id` field exactly matches
   the `X-Request-ID` response header — proves §3's adapter actually wires
   the two IDs together instead of silently diverging.
2. **No logging-client dependency in handler unit tests**: `SendOTP`/
   `VerifyOTP`/`Refresh` tests (`internal/server/otp_refresh_test.go`)
   should keep passing unmodified with a nil/no-op logger — business-event
   logging must be a side effect handlers can't be blocked on, consistent
   with `shared/logging.Client` never blocking the request path (§6).
3. **Deny-list coverage**: a scrub test asserting `otp_code`, `access_token`,
   `refresh_token`, `authorization` fields are redacted if a call site ever
   accidentally includes one — defense-in-depth, matching §5's "never log"
   list.
