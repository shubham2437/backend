package apierror

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// ValidationErrorDetail is one field-level validation failure inside
// ErrorBody.Details.
type ValidationErrorDetail struct {
	Field string `json:"field"`
	Issue string `json:"issue"`
}

// SuccessMessage is an optional info/warning message alongside success data.
type SuccessMessage struct {
	Type     string `json:"type"` // "info" | "warning"
	External string `json:"external"`
}

// SuccessEnvelope is the shape every successful response is wrapped in.
type SuccessEnvelope struct {
	Status       string           `json:"status"` // always "success"
	Data         interface{}      `json:"data"`   // never omitted: null or object
	Messages     []SuccessMessage `json:"messages"`
	Code         string           `json:"code"`          // LBC-2XXX
	StandardCode string           `json:"standard_code"` // "OK" | "Created" | "Accepted"
	RequestID    string           `json:"request_id"`
	Timestamp    string           `json:"timestamp"`
}

// ErrorBody is the error payload inside ErrorEnvelope.
type ErrorBody struct {
	External string                  `json:"external"` // user-facing message, never leaks internals
	Code     string                  `json:"code"`     // stable string enum, e.g. "InvalidInput"
	Details  []ValidationErrorDetail `json:"details"`  // never null: [] when empty
}

// ErrorEnvelope is the shape every error response is wrapped in.
type ErrorEnvelope struct {
	Status    string    `json:"status"` // always "error"
	Error     ErrorBody `json:"error"`
	Code      string    `json:"code"` // LBC-4XXX / LBC-5XXX
	RequestID string    `json:"request_id"`
	Timestamp string    `json:"timestamp"`
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// RespondWithSuccess sends a 200 OK response in the unified envelope.
func RespondWithSuccess(c *gin.Context, dsqCode, standardCode string, data interface{}, messages ...SuccessMessage) {
	if messages == nil {
		messages = []SuccessMessage{}
	}
	c.JSON(http.StatusOK, SuccessEnvelope{
		Status:       "success",
		Data:         data,
		Messages:     messages,
		Code:         dsqCode,
		StandardCode: standardCode,
		RequestID:    GetRequestID(c),
		Timestamp:    nowRFC3339(),
	})
}

// RespondWithSuccessCreated sends a 201 Created response.
func RespondWithSuccessCreated(c *gin.Context, dsqCode string, data interface{}) {
	c.JSON(http.StatusCreated, SuccessEnvelope{
		Status:       "success",
		Data:         data,
		Messages:     []SuccessMessage{},
		Code:         dsqCode,
		StandardCode: "Created",
		RequestID:    GetRequestID(c),
		Timestamp:    nowRFC3339(),
	})
}

// RespondWithSuccessAccepted sends a 202 Accepted response (async work).
func RespondWithSuccessAccepted(c *gin.Context, dsqCode string, data interface{}) {
	c.JSON(http.StatusAccepted, SuccessEnvelope{
		Status:       "success",
		Data:         data,
		Messages:     []SuccessMessage{},
		Code:         dsqCode,
		StandardCode: "Accepted",
		RequestID:    GetRequestID(c),
		Timestamp:    nowRFC3339(),
	})
}

// RespondWithErrorEnvelope sends a custom error with full control over every
// field — the deliberate one-off escape hatch for a case none of the
// registry-driven helpers fit. Prefer RespondWithAPIError for anything that
// recurs.
func RespondWithErrorEnvelope(c *gin.Context, statusCode int, standardCode, dsqCode, external string, details ...ValidationErrorDetail) {
	if details == nil {
		details = []ValidationErrorDetail{}
	}
	c.JSON(statusCode, ErrorEnvelope{
		Status:    "error",
		Error:     ErrorBody{External: external, Code: standardCode, Details: details},
		Code:      dsqCode,
		RequestID: GetRequestID(c),
		Timestamp: nowRFC3339(),
	})
}

// RespondWithInternalError sends a 500 with a generic, never-leaks-internals
// message. Also the fallback when RespondWithAPIError is given an unknown key.
func RespondWithInternalError(c *gin.Context, msg string) {
	if msg == "" {
		msg = "An internal error occurred. Please try again later."
	}
	RespondWithErrorEnvelope(c, http.StatusInternalServerError, "InternalServer", LBC5000InternalServer, msg)
}
