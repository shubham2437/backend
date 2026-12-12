# LLD: custom error handling & status codes for auth-service

**Status**: implemented. This document is kept as the design record; see
`internal/server/README.md` for the as-built usage guide.

**Deviation from the original plan, made during implementation**: §1 below
originally said this code would live in `internal/http`. It was built in
`internal/server` instead — `internal/http/router.go` already imports
`internal/server` for the `*Server` type, and `internal/server`'s handlers
are the ones calling `RespondWithAPIError`/`RespondWithSuccess`, so putting
the response/error code in `internal/http` would have created an import
cycle (`http` → `server` → `http`). Putting it in `internal/server` — where
the handlers calling it already live — needed no new package and has no
cycle. Everything else in this document (types, codes, registry, migration
map) was implemented exactly as written, just under a different package
name than originally planned.

## Goal

Replace every ad-hoc `c.JSON(http.StatusX, gin.H{"error": "..."})` /
`c.JSON(http.StatusOK, someStruct{...})` call across `internal/server/*.go`
with two things every response goes through: a **success envelope** and an
**error envelope**, each carrying a stable app-level code (`LBC-XXXX`) on
top of the HTTP status, plus a request ID for log correlation.

## 1. Where this code lives (as built — see deviation note above)

```
internal/server/
├── otp.go, refresh.go, me.go, middleware_auth.go, health.go, tokens.go  (existing handlers)
├── response.go          (envelopes + RespondWith* helpers)
├── error_definitions.go  (ErrorRegistry + RespondWithAPIError)
├── codes.go            (LBC-XXXX constants + key→code map)
└── request_id.go        (RequestIDMiddleware + GetRequestID/GetRequestIDFromContext)
```

Handlers, already in `internal/server/*.go`, call `RespondWithAPIError(c,
"ErrOTPInvalid")` etc. directly — same package, no import needed. They never
build a JSON body by hand again. `internal/http/router.go` calls
`server.RequestIDMiddleware()` (registered first, via `router.Use(...)`,
before any route group).

## 2. Types (`response.go`)

```go
type ValidationErrorDetail struct {
    Field string `json:"field"`
    Issue string `json:"issue"`
}

type SuccessMessage struct {
    Type     string `json:"type"`     // "info" | "warning"
    External string `json:"external"`
}

type SuccessEnvelope struct {
    Status       string           `json:"status"`         // always "success"
    Data         interface{}      `json:"data"`            // never omitted; null or object
    Messages     []SuccessMessage `json:"messages"`        // never null; [] when none
    Code         string           `json:"code"`            // LBC-2XXX
    StandardCode string           `json:"standard_code"`   // "OK" | "Created" | "Accepted"
    RequestID    string           `json:"request_id"`
    Timestamp    string           `json:"timestamp"`       // RFC3339 UTC
}

type ErrorBody struct {
    External string                  `json:"external"`          // user-facing message
    Code     string                  `json:"code"`               // stable string enum, e.g. "InvalidInput"
    Details  []ValidationErrorDetail `json:"details"`            // never null; [] when none
}

type ErrorEnvelope struct {
    Status    string    `json:"status"`     // always "error"
    Error     ErrorBody `json:"error"`
    Code      string    `json:"code"`       // LBC-4XXX / LBC-5XXX
    RequestID string    `json:"request_id"`
    Timestamp string    `json:"timestamp"`
}
```

`error.code` (small stable string set, ~15-20 values total) is what client
code branches on. `code` at the top level (`LBC-XXXX`) is the numbered,
dashboard/log-grep-friendly code — see research doc §2 for why both exist.

## 3. App codes (`codes.go`) — `LBC-` prefix

Chosen over reusing the reference services' own prefix: this is a
LocalBizConnect app-wide prefix (meant to be shared across
`commerce-service`/`notification-service` too, once they adopt the same
pattern), not tied to any other organization's naming.

```go
const (
    // 2xxx Success
    LBC2000OK       = "LBC-2000"
    LBC2010Created  = "LBC-2010"
    LBC2020Accepted = "LBC-2020"

    // 4xxx Client errors (mirrors HTTP: 4xx -> LBC-4xxx)
    LBC4000InvalidInput     = "LBC-4000"
    LBC4001ValidationFailed = "LBC-4001"
    LBC4010Unauthorized     = "LBC-4010"
    LBC4030Forbidden        = "LBC-4030"
    LBC4040NotFound         = "LBC-4040"
    LBC4090Conflict         = "LBC-4090"
    LBC4290RateLimited      = "LBC-4290"

    // 5xxx Server errors
    LBC5000InternalServer     = "LBC-5000"
    LBC5001DatabaseError      = "LBC-5001"
    LBC5030ServiceUnavailable = "LBC-5030"
)
```

Deliberately not copying the reference's 3xx-for-validation / 6xx-RAI / 7xx-
credits blocks — this service has no content-policy or billing concerns yet.
Add a new `LBCxxxx` block only when a real category shows up (same "add
infrastructure when a real requirement forces it" rule as the rest of this
backend).

## 4. The error registry (`error_definitions.go`)

One entry per **distinct failure this service can actually produce today** —
audited from every current `c.JSON(http.StatusX, ...)` call site in
`internal/server/{otp,refresh,middleware_auth,me}.go`:

```go
type ErrorDefinition struct {
    Code        string // stable string enum -> ErrorBody.Code
    DefaultMsg  string
    HTTPStatus  int
    AllowCustom bool // true = a call site may override DefaultMsg
}

var ErrorRegistry = map[string]ErrorDefinition{
    // Input validation
    "ErrInvalidInput": {Code: "InvalidInput", DefaultMsg: "Invalid request",
        HTTPStatus: http.StatusBadRequest, AllowCustom: true},
    "ErrInvalidPhone": {Code: "InvalidInput", DefaultMsg: "a valid E.164 phone number is required",
        HTTPStatus: http.StatusBadRequest, AllowCustom: false},

    // OTP (names match a sibling production repo's own registry on
    // purpose — same problem domain, no reason to invent different names)
    "ErrOTPInvalid":     {Code: "InvalidInput", DefaultMsg: "Invalid OTP",
        HTTPStatus: http.StatusBadRequest, AllowCustom: false},
    "ErrOTPExpired":     {Code: "InvalidInput", DefaultMsg: "OTP has expired",
        HTTPStatus: http.StatusBadRequest, AllowCustom: false},
    "ErrOTPMaxAttempts": {Code: "TooManyRequests", DefaultMsg: "Maximum OTP attempts exceeded",
        HTTPStatus: http.StatusTooManyRequests, AllowCustom: false},
    "ErrRateLimited": {Code: "RateLimited", DefaultMsg: "Rate limit exceeded, try again later",
        HTTPStatus: http.StatusTooManyRequests, AllowCustom: true}, // covers both the 5/hour cap and the 30s min-gap, with a custom message per call site

    // Auth / session
    "ErrUnauthorized":   {Code: "Unauthorized", DefaultMsg: "Authentication required",
        HTTPStatus: http.StatusUnauthorized, AllowCustom: true}, // covers "missing bearer token" via custom message
    "ErrInvalidToken":   {Code: "InvalidToken", DefaultMsg: "Invalid or expired token",
        HTTPStatus: http.StatusUnauthorized, AllowCustom: false},
    "ErrSessionRevoked": {Code: "SessionRevoked", DefaultMsg: "session revoked, please log in again",
        HTTPStatus: http.StatusUnauthorized, AllowCustom: false}, // reuse-detection AND token_version bump both land here
    "ErrRefreshTokenExpired": {Code: "InvalidToken", DefaultMsg: "refresh token expired",
        HTTPStatus: http.StatusUnauthorized, AllowCustom: false},
    "ErrAccountDisabled": {Code: "Forbidden", DefaultMsg: "account disabled",
        HTTPStatus: http.StatusForbidden, AllowCustom: false},

    // System
    "ErrInternalError": {Code: "InternalServer", DefaultMsg: "An internal error occurred. Please try again later.",
        HTTPStatus: http.StatusInternalServerError, AllowCustom: false}, // never leak the real DB/driver error externally
}

var ErrorKeyToCode = map[string]string{
    "ErrInvalidInput":        LBC4000InvalidInput,
    "ErrInvalidPhone":        LBC4000InvalidInput,
    "ErrOTPInvalid":          LBC4000InvalidInput,
    "ErrOTPExpired":          LBC4000InvalidInput,
    "ErrOTPMaxAttempts":      LBC4290RateLimited,
    "ErrRateLimited":         LBC4290RateLimited,
    "ErrUnauthorized":        LBC4010Unauthorized,
    "ErrInvalidToken":        LBC4010Unauthorized,
    "ErrSessionRevoked":      LBC4010Unauthorized,
    "ErrRefreshTokenExpired": LBC4010Unauthorized,
    "ErrAccountDisabled":     LBC4030Forbidden,
    "ErrInternalError":       LBC5000InternalServer,
}

func RespondWithAPIError(c *gin.Context, key string, customMsg ...string) {
    def, ok := ErrorRegistry[key]
    if !ok {
        RespondWithInternalError(c, "unknown error: "+key) // fail loud in dev, never ship an unregistered key
        return
    }
    external := def.DefaultMsg
    if len(customMsg) > 0 && def.AllowCustom && customMsg[0] != "" {
        external = customMsg[0]
    }
    code := ErrorKeyToCode[key] // "" falls through to LBC-5000 by resolveCode's own default
    c.JSON(def.HTTPStatus, ErrorEnvelope{
        Status:    "error",
        Error:     ErrorBody{External: external, Code: def.Code, Details: []ValidationErrorDetail{}},
        Code:      code,
        RequestID: GetRequestID(c),
        Timestamp: time.Now().UTC().Format(time.RFC3339),
    })
}
```

## 5. Request ID (`request_id.go`)

```go
const RequestIDHeader = "X-Request-ID"
const requestIDContextKey = "request_id"

func RequestIDMiddleware() gin.HandlerFunc {
    return func(c *gin.Context) {
        id := c.GetHeader(RequestIDHeader)
        if id == "" || !isAcceptableRequestID(id) {
            id = uuid.NewString() // crypto/rand-backed v4, no new dependency needed beyond authn's existing NewUUID + FormatUUID
        }
        c.Set(requestIDContextKey, id)
        c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestIDContextKey, id))
        c.Header(RequestIDHeader, id)
        c.Next()
    }
}

func GetRequestID(c *gin.Context) string {
    if v, ok := c.Get(requestIDContextKey); ok {
        if s, ok := v.(string); ok {
            return s
        }
    }
    return ""
}
```

Registered first in `router.go`, before every route group, so every
response — success or error — has it. `authn.NewUUID()`/`FormatUUID()`
(already built for refresh-token family IDs) can generate this ID too — no
new UUID library needed.

`isAcceptableRequestID` mirrors the reference's reasoning: accept a
reasonably-shaped inbound ID from an upstream caller (nginx, a future BFF)
instead of always minting a fresh one and silently breaking end-to-end trace
correlation — but reject anything with control characters or absurd length
(header-injection defense).

## 6. `/healthz` and `/readyz` are excluded from the envelope

These are infrastructure probes consumed by Docker/orchestrators, not API
clients — they stay exactly as they are (`c.Status(200)` / plain
`{"error": "..."}` on failure). Wrapping them adds noise for zero benefit;
no orchestrator parses `SuccessEnvelope.data`.

## 7. Per-file migration map

Every current response call site, and what it becomes:

**`internal/server/otp.go` — `SendOTP`**
| Current | Becomes |
| --- | --- |
| `422` invalid phone | `RespondWithAPIError(c, "ErrInvalidPhone")` |
| `429` rate limit (5/hour) | `RespondWithAPIError(c, "ErrRateLimited", "too many codes requested, try again later")` |
| `429` min-gap | `RespondWithAPIError(c, "ErrRateLimited", "please wait before requesting another code")` |
| `500` internal error (×3 call sites) | `RespondWithAPIError(c, "ErrInternalError")` |
| `200` success | `RespondWithSuccess(c, LBC2000OK, "OK", gin.H{"debugCode": code})` (or `gin.H{}` when `OTPDebugEcho` is false) |

**`internal/server/otp.go` — `VerifyOTP`**
| Current | Becomes |
| --- | --- |
| `422` bind error | `RespondWithAPIError(c, "ErrInvalidInput", "phone and code are required")` |
| `200 {verified:false}` (wrong/expired/no-code — **deliberately not an error status**, see below) | `RespondWithSuccess(c, LBC2000OK, "OK", verifyOTPResponse{Verified: false})` |
| `500` internal error (×4 call sites) | `RespondWithAPIError(c, "ErrInternalError")` |
| `200 {verified:true, ...}` | `RespondWithSuccess(c, LBC2000OK, "OK", verifyOTPResponse{...})` |

> **Important, do not "fix" this while migrating**: `verified:false` for a
> wrong/expired code stays a `200` success response, not a `4xx` error. This
> is deliberate existing behavior (avoids an oracle that reveals *why*
> verification failed via HTTP status alone) — the envelope changes only
> wraps the same status code choice, it doesn't second-guess it.

**`internal/server/refresh.go` — `Refresh`**
| Current | Becomes |
| --- | --- |
| `422` bind error | `RespondWithAPIError(c, "ErrInvalidInput", "refreshToken is required")` |
| `401` unknown token | `RespondWithAPIError(c, "ErrInvalidToken", "invalid refresh token")` |
| `401` reuse detected | `RespondWithAPIError(c, "ErrSessionRevoked")` |
| `401` expired | `RespondWithAPIError(c, "ErrRefreshTokenExpired")` |
| `403` disabled account | `RespondWithAPIError(c, "ErrAccountDisabled")` |
| `500` internal error (×4 call sites) | `RespondWithAPIError(c, "ErrInternalError")` |
| `200` success | `RespondWithSuccess(c, LBC2000OK, "OK", refreshResponse{...})` |

**`internal/server/middleware_auth.go` — `RequireAuth`**
| Current | Becomes |
| --- | --- |
| `401` missing bearer | `RespondWithAPIError(c, "ErrUnauthorized", "missing bearer token")` |
| `401` invalid/expired JWT | `RespondWithAPIError(c, "ErrInvalidToken")` |
| `401` token revoked (version mismatch) | `RespondWithAPIError(c, "ErrSessionRevoked")` |
| `403` account disabled | `RespondWithAPIError(c, "ErrAccountDisabled")` |

Note the middleware must call `c.Abort()` after responding (it already does,
implicitly, by returning after `AbortWithStatusJSON` — switch to
`RespondWithAPIError` + explicit `c.Abort()`, since `RespondWithAPIError`
itself only calls `c.JSON`, not `c.AbortWithStatusJSON`).

**`internal/server/me.go` — `Me`**
| Current | Becomes |
| --- | --- |
| `401` unauthenticated (defensive — middleware should already have gated this) | `RespondWithAPIError(c, "ErrUnauthorized")` |
| `200` success | `RespondWithSuccess(c, LBC2000OK, "OK", meResponse{...})` |

## 8. This is a breaking wire-format change — and now is the right time

Every success body moves from top-level fields (`{"verified": true,
"accessToken": "..."}`) to nested under `data`
(`{"status":"success","data":{"verified":true,"accessToken":"..."},...}`).
`backend/hld-client-integration.md` §3/§4 currently documents the *old*
unwrapped shape as the contract the RN client's cutover will target.

Per that same document, **the RN client hasn't been cut over to the real
auth-service yet** — it's still running on `app/src/features/auth/services/auth.service.ts`'s
dummy implementation. That makes this the cheapest possible moment to adopt
the new envelope: zero real clients to migrate, only a documentation update
(`hld-client-integration.md` §3's contract table needs `data.` prefixes
added to every response shape) before the eventual cutover.

## 9. Testing plan

The existing `fakeQuerier`-based unit tests in `internal/server/*_test.go`
already assert on response bodies — they need updating (not rewriting) to
expect the new envelope shape once this is implemented:

1. **Envelope shape tests** (new, package `internal/http`): given a
   `RespondWithAPIError(c, "ErrOTPInvalid")` call against a
   `httptest.ResponseRecorder`, assert the exact JSON shape, status code,
   and that `Details`/`Messages` are `[]`, never `null`.
2. **Registry completeness test** (new): assert every key in
   `ErrorRegistry` has an entry in `ErrorKeyToCode` (a key with no code
   mapping is a bug caught at test time, not discovered from a support
   ticket — same idea as the reference's own completeness tests).
3. **Existing handler tests** (`otp_test.go`, `refresh_test.go`): update
   response-parsing helpers to unwrap `resp.Data` before asserting on
   `Verified`/`AccessToken`/etc. — the *test scenarios themselves* (rate
   limit, reuse-detection, wrong code, ...) don't change, only how the
   response body is parsed.
4. **Request ID test**: assert a request with no `X-Request-ID` header gets
   one minted and echoed back; a request with a well-formed inbound one gets
   it preserved end-to-end into the response body.

## 10. What this explicitly does NOT include (yet)

- No Sentry/error-reporting integration — this service has no error-tracking
  vendor wired up; add `RespondWithErrorEnvelope`'s hook point later if one
  is chosen, don't pre-build for a vendor that isn't decided.
- No i18n/translated messages — `External` is English-only for now; the
  registry structure (a `DefaultMsg` per key) is what makes adding a
  locale-keyed message table later a non-breaking addition, not a redesign.
- No RFC 7807 `Content-Type: application/problem+json` — plain
  `application/json` with this envelope, matching the two reference services
  exactly (see research doc for why).
