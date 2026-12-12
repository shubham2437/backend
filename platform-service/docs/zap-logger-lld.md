# LLD: zap structured logging for auth-service

**Status**: implemented. Supersedes
`logger-mechanism-lld.md`'s approach — that doc planned to route logs
through a separate `backend/shared/logging` client + a centralized
`log-service`; both were shelved (see `../../README.md`'s "Logging" note:
"each service logs directly... for now"). This doc is the direct,
in-process replacement: `auth-service` logs via `uber-go/zap` to stdout,
no network call, no second service involved.

## Research notes

**Why zap over stdlib `log`/`log/slog`**: the user asked for zap
specifically, and it's a reasonable choice independent of that — zap is
the structured-JSON logger most Go services at this kind of scale
converge on, and `backend/README.md`'s "Observability / logs" convention already
requires structured JSON, levels, and a request ID on every line — all
first-class zap features, none of which stdlib `log` provides without
hand-rolling.

**`*zap.Logger` vs `*zap.SugaredLogger`**: use the strongly-typed
`*zap.Logger` (`zap.String(...)`, `zap.Int(...)` fields), not the
`Sugared` variant. More verbose at call sites, but faster (no
`interface{}` boxing/reflection) and the LLDs in this repo already favor
explicit typed structures (`ErrorRegistry`, `SuccessEnvelope`) over
reflection-based convenience — same philosophy applied here.

**Always JSON, no `zap.NewDevelopment()` console mode**: `zap.NewDevelopment()`
gives colorized, human-readable console output — nice for `go run` by eye,
but `backend/README.md` mandates structured JSON unconditionally ("every
service logs structured JSON (not printf-style text)"), and a second output
mode is a config branch to maintain for a benefit (prettier local terminal
output) this project doesn't need. One format, always.

**No chicken-and-egg startup problem, unlike the shelved plan**: the
previous design (`logger-mechanism-lld.md` §4) had to leave 2 of 4
`log.Fatalf` call sites on stdlib `log`, because the shared client needed
config (the log-service URL) before it could exist, and those 2 calls fire
before config is loaded. zap has no such dependency — it needs nothing but
an optional `LOG_LEVEL` env var read directly via `os.Getenv`, independent
of `config.Load()`. So the zap logger is constructed as literally the
first thing in `main()`, and **every** `log.*` call site in this service
converts, none left on stdlib. See §4.

**Request-ID bridging is a non-issue here** (unlike the shelved plan's §3):
that problem only existed because `shared/logging` was a *separate Go
module* with its own unexported context key, unable to see
`internal/apierror`'s request-ID decision without an adapter middleware.
`internal/logging` here lives in the *same module* as `internal/apierror`
— it can call `apierror.GetRequestID(c)` directly, no bridge needed.

## 1. Where this code lives

```
internal/logging/
├── logger.go      # New(levelStr string) (*zap.Logger, error)
├── context.go      # WithLogger(ctx, lg) / FromContext(ctx) — never nil
└── middleware.go     # Middleware(base *zap.Logger) gin.HandlerFunc
                        #   — injects a request-scoped child logger + emits
                        #     one access-log line per request
```

`internal/logging` depends on `internal/apierror` (for `GetRequestID`), not
the other way around — same directional-dependency discipline as every
other package pairing in this service.

## 2. `logger.go` — construction

```go
func New(levelStr string) (*zap.Logger, error) {
    level := zapcore.InfoLevel
    if levelStr != "" {
        if err := level.UnmarshalText([]byte(levelStr)); err != nil {
            return nil, fmt.Errorf("invalid LOG_LEVEL %q: %w", levelStr, err)
        }
    }

    cfg := zap.Config{
        Level:            zap.NewAtomicLevelAt(level),
        Encoding:         "json",
        OutputPaths:      []string{"stdout"},
        ErrorOutputPaths: []string{"stderr"},
        EncoderConfig: zapcore.EncoderConfig{
            TimeKey:        "ts",
            LevelKey:       "level",
            MessageKey:     "msg",
            CallerKey:      "caller",
            StacktraceKey:  "stacktrace",
            LineEnding:     zapcore.DefaultLineEnding,
            EncodeLevel:    zapcore.LowercaseLevelEncoder,
            EncodeTime:     zapcore.ISO8601TimeEncoder,
            EncodeDuration: zapcore.StringDurationEncoder,
            EncodeCaller:   zapcore.ShortCallerEncoder,
        },
    }

    logger, err := cfg.Build(
        zap.AddCaller(),
        zap.AddStacktrace(zapcore.ErrorLevel), // stack trace only on Error+
    )
    if err != nil {
        return nil, err
    }
    return logger.With(zap.String("service", "auth-service")), nil
}
```

`LOG_LEVEL` is a new optional env var in `internal/config` (default
`"info"` when unset — matches the existing `getenvDefault` pattern already
used for `PORT`). Not required, so no `RequireAll`-style fail-fast check.

## 3. `context.go` — request-scoped propagation

```go
type loggerKey struct{}

func WithLogger(ctx context.Context, lg *zap.Logger) context.Context {
    return context.WithValue(ctx, loggerKey{}, lg)
}

// FromContext never returns nil — a handler/test that never went through
// Middleware (e.g. a unit test calling s.SendOTP directly, see
// internal/server/otp_refresh_test.go) gets a no-op logger instead of a
// nil-pointer panic.
func FromContext(ctx context.Context) *zap.Logger {
    if lg, ok := ctx.Value(loggerKey{}).(*zap.Logger); ok {
        return lg
    }
    return zap.NewNop()
}
```

This is the same no-op-fallback shape `apierror.GetRequestID` already uses
(`""` on unset) and the same reasoning `logger-mechanism-lld.md` §7.2 called
for: business-event logging must never be something a handler unit test has
to wire up just to avoid a panic.

## 4. `middleware.go` — per-request logger + access log

```go
func Middleware(base *zap.Logger) gin.HandlerFunc {
    return func(c *gin.Context) {
        if c.Request.URL.Path == "/healthz" || c.Request.URL.Path == "/readyz" {
            c.Next() // orchestrators poll these every few seconds — keep them quiet
            return
        }

        start := time.Now()
        reqLogger := base.With(zap.String("request_id", apierror.GetRequestID(c)))
        c.Request = c.Request.WithContext(WithLogger(c.Request.Context(), reqLogger))

        c.Next()

        status := c.Writer.Status()
        fields := []zap.Field{
            zap.String("method", c.Request.Method),
            zap.String("path", c.FullPath()),
            zap.Int("status", status),
            zap.Duration("latency", time.Since(start)),
        }
        switch {
        case status >= 500:
            reqLogger.Error("request completed", fields...)
        case status >= 400:
            reqLogger.Warn("request completed", fields...)
        default:
            reqLogger.Info("request completed", fields...)
        }
    }
}
```

Registered in `internal/http/router.go` immediately after
`apierror.RequestIDMiddleware()` (so `GetRequestID` already has a value by
the time this reads it):

```go
func NewRouter(s *server.Server, baseLogger *zap.Logger) *gin.Engine {
    router := gin.Default()
    router.Use(apierror.RequestIDMiddleware())
    router.Use(logging.Middleware(baseLogger))
    ...
}
```

`baseLogger` is passed as its own parameter, not a `Server` field — keeps
`servertest.New`-style test construction (which builds a bare `*Server{}`
with no logger) unaffected; only `main.go`'s real wiring needs it.

## 5. Per-call-site migration map (`cmd/server/main.go`)

Every existing `log.*` call converts — no stdlib `log` left in this
service once this lands:

| Current | Becomes |
| --- | --- |
| `log.Fatalf("config: %v", err)` | `logger.Fatal("config load failed", zap.Error(err))` — zap's `Fatal` calls `os.Exit(1)` after logging, same effect as `log.Fatalf` |
| `log.Fatalf("postgres: %v", err)` (`initDB`) | `logger.Fatal("postgres connect failed", zap.Error(err))` |
| `log.Printf("auth-service listening on :%s", cfg.Port)` | `logger.Info("server starting", zap.String("port", cfg.Port))` |
| `log.Fatalf("server: %v", err)` (`router.Run` error) | `logger.Fatal("server exited", zap.Error(err))` |

`logger` itself is constructed as the very first statement in `main()`,
before `config.Load()` — see "no chicken-and-egg" research note above.
`defer logger.Sync()` right after construction, so buffered log entries
flush on every exit path including the `Fatal` calls above (zap flushes
before exiting on `Fatal`, but `Sync` is added defensively for any future
non-fatal early return).

## 6. New business-event log lines (net-new instrumentation)

Same event list `logger-mechanism-lld.md` §5 already specified — carried
over unchanged, now implemented via `logging.FromContext(c.Request.Context())`
inside each handler instead of a shared client's `.Log(...)` call:

| Event | Call site | Level | Fields |
| --- | --- | --- | --- |
| OTP sent | `SendOTP`, after `CreateOTPCode` succeeds | Info | — (no phone number logged; see "never log" list below) |
| OTP verification failed | `VerifyOTP`, wrong/expired/no-code branches | Info | `reason` |
| OTP verified / user created | `VerifyOTP`, success branch | Info | `user_id`, `first_login` |
| Refresh token rotated | `Refresh`, success branch | Info | `user_id`, `family_id` |
| Refresh token reuse detected | `Refresh`, revoked-family branch | **Warn** | `family_id` |
| Disabled-account login attempt | `Refresh` / `RequireAuth`, disabled-account branch | Warn | `user_id` |

**Never log**: the OTP code, the raw JWT, the raw refresh token, the full
phone number — same discipline already documented inline in
`otp_refresh.go` ("Never log the code itself — only that one was sent, and
to whom."). No `piiredact`-style deny-list scrubber is being added for
this — there's no shared module anymore to put one in, and the actual
discipline is "don't pass the field in the first place," enforced by code
review, same as the existing OTP-code rule already is.

## 7. What this explicitly does NOT include

- No log shipping to any external service — stdout only, consumed by
  whatever the deploy platform does with container stdout (`kubectl logs`,
  etc.), per `backend/README.md`'s current "each service logs directly"
  stance.
- No OTel tracing — unchanged from `logger-mechanism-lld.md` §6's reasoning;
  still not justified at this scale.
- No per-field PII redaction layer — see §6 above.
- No change to `internal/apierror`'s existing behavior — this reads
  `apierror.GetRequestID`, it doesn't modify it.

## 8. Testing plan

1. **`logging.New` level parsing**: valid level strings (`"debug"`,
   `"warn"`, ...) parse correctly; an invalid one returns an error rather
   than silently defaulting.
2. **`FromContext` nil-safety**: calling it on a bare `context.Background()`
   (no `WithLogger` ever called) returns a usable, non-nil `*zap.Logger`
   (a no-op one) — proves handler unit tests never need to wire a logger to
   avoid a panic (mirrors §3's reasoning).
3. **Middleware request-ID propagation**: a request through
   `apierror.RequestIDMiddleware` → `logging.Middleware` produces a logger
   (retrievable via `FromContext` inside a downstream handler stub) whose
   `request_id` field matches the response's `X-Request-ID` header —
   same assertion shape as `logger-mechanism-lld.md` §7.1, now against the
   real implementation instead of a planned one.
4. **Health-check paths excluded**: a request to `/healthz` produces no
   access-log line (assert via a `zaptest`/observer core attached in the
   test, not real stdout).
5. **Existing handler tests unaffected**: `otp_refresh_test.go`'s existing
   tests (which call `s.SendOTP`/`s.Refresh` directly via
   `servertest.DoJSON`, never through the router/middleware chain) keep
   passing unmodified — proves the new business-event log calls inside
   those handlers degrade to the no-op logger safely, never erroring or
   panicking a test that set up no logger at all.

## 9. Addendum: centralizing lookup on `*Server`, and a Gin gotcha found doing it

After §1–8 landed, every handler file still had to import both
`internal/logging` and `go.uber.org/zap` just to log. Added a `Logger
*zap.Logger` field to `server.Server` (set once in `main.go`) and a method,
`func (s *Server) Log(c *gin.Context) *zap.Logger`, that each handler file
calls instead: it prefers the request-scoped logger `logging.Middleware`
attached (via `logging.Lookup`, `FromContext`'s sibling that reports
whether a value was actually set, rather than silently defaulting), falls
back to `s.Logger` if that's unset, and falls back to a no-op logger if
neither is — never nil, same guarantee as before. This removed the
`internal/logging` import from `auth.go` and `otp_refresh.go` entirely;
they only need `zap` now, to build `zap.Field` arguments.

**Gotcha, worth recording**: the obvious-looking further simplification —
pass `c` (the `*gin.Context`) directly wherever a `context.Context` is
expected, instead of `c.Request.Context()`, on the theory that `*gin.Context`
has implemented the `context.Context` interface since Gin v1.7 — is **not
safe in this codebase** and was tried and reverted. Gin's own source
(`context.go`, `hasRequestContext()`) only makes `Value()`/`Deadline()`/
`Done()`/`Err()` delegate to the underlying request's context when the
engine has `ContextWithFallback: true` set; that defaults to `false`, and
this service's `gin.New()`/`gin.Default()` calls never set it. Trying the
shortcut broke two tests immediately (`logging.Lookup(c)` found nothing).
`c.Request.Context()` stays explicit everywhere in this package, not as a
style preference but because it's the only form that actually works here.
