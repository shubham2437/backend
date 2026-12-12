# Research: production-grade custom error/status codes for a Go + Gin API

**Status**: research notes, not a spec. See `error-handling-lld.md` for the
actual design and `internal/http/README.md` for how to use it once built.

## The question

Right now every handler in `internal/server/*.go` does its own thing:

```go
c.JSON(http.StatusOK, verifyOTPResponse{Verified: false})
c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "a valid E.164 phone number is required"})
c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
```

This works, but doesn't scale: every handler invents its own error shape
(`{"error": "..."}` vs whatever), there's no machine-readable code a client
can `switch` on without string-matching a human sentence, no request ID for
correlating a client-reported bug to a server log line, and no single place
that defines "what does a 429 look like from this API."

## Primary reference: two real production Go services already solve this

Rather than inventing this from scratch, I read the actual implementation in
two sibling repos on this machine that already ship this pattern in
production:

- **A sibling auth service** (`internal/api/response.go`,
  `error_definitions.go`, `codes.go`) — same problem domain as this one.
  Has `ErrOTPInvalid`/`ErrOTPExpired`/`ErrOTPMaxAttempts` already in its
  registry.
- **A sibling dataset/backend service** (`api/response.go`,
  `error_definitions.go`, `codes.go`) — a much larger service, same core
  pattern, more error categories (credits, RAI policy, etc).

Both independently converged on the same shape, which is a strong signal
it's the right one to copy rather than redesign. Findings below are drawn
directly from reading that code.

## The pattern, as built there

### 1. Two response envelopes, always the same shape

Every success response:
```json
{
  "status": "success",
  "data": { ... },
  "messages": [],
  "code": "DSQ-2000",
  "standard_code": "OK",
  "request_id": "...",
  "timestamp": "2026-01-01T00:00:00Z"
}
```

Every error response:
```json
{
  "status": "error",
  "error": { "external": "Invalid OTP", "code": "InvalidInput", "details": [] },
  "code": "DSQ-4000",
  "request_id": "...",
  "timestamp": "2026-01-01T00:00:00Z"
}
```

A client (or a support engineer) always looks in the same place regardless
of which endpoint they called. `data`/`messages` are always present (never
omitted, so client code never null-checks a missing key), `details` is a
field-level validation list when relevant and `[]` otherwise (never `null`
in JSON — avoids `nil` vs `[]` JS gotchas on the frontend).

### 2. Two parallel codes, deliberately not one

- **`standard_code`/`error.code`** — a small, stable, English string
  (`"NotFound"`, `"Unauthorized"`, `"ValidationFailed"`). This is what a
  client's code actually branches on (`if (err.code === "Unauthorized")`).
  There are maybe 15-20 of these total, shared across the whole API.
- **`code`** (the "DSQ-XXXX" / app-specific code) — a *numbered* code, one
  per HTTP-status-class-and-subtype (`DSQ-4000` = generic 400, `DSQ-4001` =
  400 specifically because validation failed, `DSQ-4290` = 429). This is for
  **dashboards, SLA tracking, and grepping logs** — "how many DSQ-4290s did
  we serve this week" is a single metric query. It is *not* what client code
  should switch on (that's what `standard_code` is for) — it's an
  operational/observability artifact.

Why two, not one? A client wants a small stable enum. Ops wants a code
precise enough to distinguish "this exact validation rule failed" from "some
other 400" without inventing a new HTTP status. Collapsing them into one
forces a bad compromise on one side or the other. This is the single most
important idea to carry over — everything else is plumbing around it.

### 3. A single error registry, one entry per distinct failure

```go
var ErrorRegistry = map[string]ErrorDefinition{
    "ErrOTPInvalid": {Code: "InvalidInput", DefaultMsg: "Invalid OTP",
        HTTPStatus: http.StatusBadRequest, AllowCustom: true},
    "ErrOTPMaxAttempts": {Code: "TooManyRequests", DefaultMsg: "Maximum OTP attempts exceeded",
        HTTPStatus: http.StatusTooManyRequests, AllowCustom: false},
}
```

Every place in the codebase that can fail in a *named* way gets one entry
here (not one per call site — `ErrNotFound` is reused everywhere a 404 is
generic). A handler calls `RespondWithAPIError(c, "ErrOTPInvalid")` — it
never constructs the JSON body itself. This is what guarantees consistency:
it's structurally impossible for two endpoints to return different shapes
for "the same kind of error," because there's only one function that builds
the body.

`AllowCustom` matters: some errors have a message that's always the same
(`ErrOTPMaxAttempts` — nothing case-specific to say), others need
per-call-site context (`ErrNotFound` → "Order not found" vs "Product not
found") without inventing a new registry key for every noun in the app.

### 4. Request ID correlation, seeded by middleware, propagated everywhere

A `RequestIDMiddleware` either reads an inbound `X-Request-ID` header or
mints a UUID, stores it in both the Gin context and the underlying
`context.Context` (so code that only has `ctx`, not `*gin.Context`, can
still read it — relevant for anything called from a background goroutine or
a non-HTTP code path), and echoes it back as a response header. Every
envelope includes it. This is what turns "a user says something broke" into
"grep this exact request_id in the logs" instead of a guessing game.

### 5. One `RespondWith<Status>` helper per common case, one escape hatch

`RespondWithNotFound`, `RespondWithUnauthorized`, `RespondWithBadRequest`,
etc. cover the common cases with a plain message. `RespondWithAPIError(c,
key, customMsg...)` covers anything registered. `RespondWithErrorEnvelope`
(full control over every field) is the deliberate one-off escape hatch for
middleware or a genuinely unique case — used sparingly, not the default.

## Alternatives considered (and why the above wins for this project)

- **RFC 7807 "Problem Details for HTTP APIs"** (`type`/`title`/`status`/
  `detail`/`instance` fields) — the standards-based option. Rejected as the
  primary shape here only because it doesn't have a slot for the
  dashboard/SLA numbered code without extending the spec anyway, and two
  real sibling services already use the DSQ-style shape — matching them
  means a future shared client library or shared logging dashboard "just
  works" across all three services for free. Not wrong, just not what
  minimizes integration friction *here*.
- **Sentinel errors + `errors.Is`** (Go's own idiom, e.g.
  `var ErrNotFound = errors.New(...)`) — good *inside* Go code (service →
  service, or storage layer → handler), bad as the wire format: a raw Go
  error has no HTTP status, no client-facing message, no code. The registry
  pattern above is best understood as "the HTTP-boundary translation layer
  sitting on top of" whatever internal errors/sentinels the code already
  returns — not a replacement for them. (This service already uses
  `errors.Is(err, pgx.ErrNoRows)` internally — that stays; it's a different
  layer.)
- **A single flat `errors.New("some string")` compared by message text** —
  what most quick prototypes do, what this service currently does
  (`gin.H{"error": "internal error"}`). The failure mode is exactly what
  prompted this research: no code to test against, message text becomes a
  de facto API contract nobody documented, i18n is impossible without
  parsing English sentences.
- **HTTP status code alone as the "error code"** — too coarse. Two
  completely different 400s (missing field vs malformed phone number vs
  CAPTCHA required) are indistinguishable to a client without this.

## What does NOT need to be copied from the reference services

The reference implementations carry infrastructure this project doesn't
have and shouldn't add just to match: Sentry error reporting, Zap structured
logging, Turnstile/CAPTCHA-specific codes, RAI content-policy codes, credit/
quota codes tied to a billing system, a workqueue publish path needing the
request ID mirrored into a job payload. The LLD below keeps only the parts
that generalize to any small Gin service: the two envelopes, the two-code
scheme, the registry, and request-ID middleware.
