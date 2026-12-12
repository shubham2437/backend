package apierror

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// ErrorDefinition describes one registered error for RespondWithAPIError.
type ErrorDefinition struct {
	Code        string // stable string enum -> ErrorBody.Code
	DefaultMsg  string
	HTTPStatus  int
	AllowCustom bool // true = a call site may override DefaultMsg
}

// ErrorRegistry holds one entry per distinct failure this service can
// actually produce — audited from every response call site in
// otp.go/refresh.go/middleware_auth.go/me.go. Add a new entry when a new
// distinct failure appears; reuse an existing one for another instance of
// the same kind of failure (see internal/http/README.md's "adding a new
// error kind" section... this package took over that role, see
// docs/error-handling-lld.md's note on the import-cycle deviation).
var ErrorRegistry = map[string]ErrorDefinition{
	"ErrInvalidInput": {
		Code: "InvalidInput", DefaultMsg: "Invalid request",
		HTTPStatus: http.StatusBadRequest, AllowCustom: true,
	},
	"ErrInvalidPhone": {
		Code: "InvalidInput", DefaultMsg: "a valid E.164 phone number is required",
		HTTPStatus: http.StatusBadRequest, AllowCustom: false,
	},

	"ErrEmailAlreadyRegistered": {
		Code: "Conflict", DefaultMsg: "an account with this email already exists",
		HTTPStatus: http.StatusConflict, AllowCustom: false,
	},

	// OTP — names match a sibling production repo's own registry on
	// purpose: same problem domain, no reason to invent different names.
	"ErrOTPInvalid": {
		Code: "InvalidInput", DefaultMsg: "Invalid OTP",
		HTTPStatus: http.StatusBadRequest, AllowCustom: false,
	},
	"ErrOTPExpired": {
		Code: "InvalidInput", DefaultMsg: "OTP has expired",
		HTTPStatus: http.StatusBadRequest, AllowCustom: false,
	},
	"ErrOTPMaxAttempts": {
		Code: "TooManyRequests", DefaultMsg: "Maximum OTP attempts exceeded",
		HTTPStatus: http.StatusTooManyRequests, AllowCustom: false,
	},
	// Covers both the 5/hour send cap and the 30s min-gap, distinguished by
	// a custom message per call site.
	"ErrRateLimited": {
		Code: "RateLimited", DefaultMsg: "Rate limit exceeded, try again later",
		HTTPStatus: http.StatusTooManyRequests, AllowCustom: true,
	},

	// Auth / session
	"ErrUnauthorized": {
		Code: "Unauthorized", DefaultMsg: "Authentication required",
		HTTPStatus: http.StatusUnauthorized, AllowCustom: true,
	},
	"ErrInvalidToken": {
		Code: "InvalidToken", DefaultMsg: "Invalid or expired token",
		HTTPStatus: http.StatusUnauthorized, AllowCustom: false,
	},
	// Reuse-detection on a refresh token AND a token_version bump both land
	// here — both mean "this session is dead, log in again," and a client
	// doesn't need to tell them apart.
	"ErrSessionRevoked": {
		Code: "SessionRevoked", DefaultMsg: "session revoked, please log in again",
		HTTPStatus: http.StatusUnauthorized, AllowCustom: false,
	},
	"ErrRefreshTokenExpired": {
		Code: "InvalidToken", DefaultMsg: "refresh token expired",
		HTTPStatus: http.StatusUnauthorized, AllowCustom: false,
	},
	"ErrAccountDisabled": {
		Code: "Forbidden", DefaultMsg: "account disabled",
		HTTPStatus: http.StatusForbidden, AllowCustom: false,
	},

	// Google sign-in: the ID token is fine but Google itself hasn't verified
	// the address, so we can't treat it as proof of mailbox ownership.
	"ErrGoogleEmailUnverified": {
		Code: "Forbidden", DefaultMsg: "your Google account's email is not verified",
		HTTPStatus: http.StatusForbidden, AllowCustom: false,
	},

	// Google says its email is unverified, but a password account with that
	// email exists: link only after the account's own password is confirmed.
	"ErrLinkRequiresPassword": {
		Code: "LinkRequiresPassword", DefaultMsg: "an account with this email already exists; enter its password to link Google",
		HTTPStatus: http.StatusConflict, AllowCustom: false,
	},

	"ErrNotFound": {
		Code: "NotFound", DefaultMsg: "not found",
		HTTPStatus: http.StatusNotFound, AllowCustom: true,
	},
	"ErrBusinessAlreadyExists": {
		Code: "Conflict", DefaultMsg: "a business is already registered for this account",
		HTTPStatus: http.StatusConflict, AllowCustom: false,
	},
	"ErrPhoneInUse": {
		Code: "Conflict", DefaultMsg: "this mobile number is already linked to another account",
		HTTPStatus: http.StatusConflict, AllowCustom: false,
	},
	"ErrGSTINInUse": {
		Code: "Conflict", DefaultMsg: "this GSTIN is already registered",
		HTTPStatus: http.StatusConflict, AllowCustom: false,
	},

	// Seller-side modules (store / catalog / inventory).
	"ErrForbidden": {
		Code: "Forbidden", DefaultMsg: "you do not have access to this resource",
		HTTPStatus: http.StatusForbidden, AllowCustom: true,
	},
	// A state or uniqueness conflict the caller can fix (duplicate SKU, stock
	// already set, deleting something still in use). The message says which.
	"ErrConflict": {
		Code: "Conflict", DefaultMsg: "the request conflicts with the current state",
		HTTPStatus: http.StatusConflict, AllowCustom: true,
	},
	"ErrInsufficientStock": {
		Code: "InsufficientStock", DefaultMsg: "not enough available stock",
		HTTPStatus: http.StatusConflict, AllowCustom: true,
	},

	"ErrEmailNotVerified": {
		Code: "EmailNotVerified", DefaultMsg: "email not verified, please verify your email to log in",
		HTTPStatus: http.StatusForbidden, AllowCustom: false,
	},

	// System — never leak the real DB/driver error externally.
	"ErrInternalError": {
		Code: "InternalServer", DefaultMsg: "An internal error occurred. Please try again later.",
		HTTPStatus: http.StatusInternalServerError, AllowCustom: false,
	},
}

// RespondWithAPIError sends an error response by ErrorRegistry key.
// customMsg[0], only honored when the registry entry has AllowCustom: true,
// overrides DefaultMsg for this one call site.
func RespondWithAPIError(c *gin.Context, key string, customMsg ...string) {
	def, ok := ErrorRegistry[key]
	if !ok {
		// An unregistered key is a bug in the calling code, not a runtime
		// condition — fail loud (500, generic message) rather than silently
		// guessing a status code.
		RespondWithInternalError(c, "")
		return
	}

	external := def.DefaultMsg
	if len(customMsg) > 0 && def.AllowCustom && customMsg[0] != "" {
		external = customMsg[0]
	}

	code, ok := ErrorKeyToCode[key]
	if !ok {
		code = LBC5000InternalServer
	}

	c.JSON(def.HTTPStatus, ErrorEnvelope{
		Status:    "error",
		Error:     ErrorBody{External: external, Code: def.Code, Details: []ValidationErrorDetail{}},
		Code:      code,
		RequestID: GetRequestID(c),
		Timestamp: nowRFC3339(),
	})
}
