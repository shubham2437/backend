package apierror

// LBC-XXXX codes: numbered, one per HTTP-status-and-subtype, for
// dashboards/logs/SLA tracking ("how many LBC-4290s this week"). Client code
// should branch on ErrorBody.Code (a small stable string enum, see
// error_definitions.go), not these — see docs/error-handling-lld.md §3.
const (
	// 2xxx Success
	LBC2000OK       = "LBC-2000"
	LBC2010Created  = "LBC-2010"
	LBC2020Accepted = "LBC-2020"

	// 4xxx Client errors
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

// ErrorKeyToCode maps ErrorRegistry keys (error_definitions.go) to LBC codes.
// Every ErrorRegistry key must have an entry here — enforced by
// TestErrorRegistryCompleteness in error_definitions_test.go.
var ErrorKeyToCode = map[string]string{
	"ErrInvalidInput":           LBC4000InvalidInput,
	"ErrInvalidPhone":           LBC4000InvalidInput,
	"ErrEmailAlreadyRegistered": LBC4090Conflict,
	"ErrOTPInvalid":             LBC4000InvalidInput,
	"ErrOTPExpired":             LBC4000InvalidInput,
	"ErrOTPMaxAttempts":         LBC4290RateLimited,
	"ErrRateLimited":            LBC4290RateLimited,
	"ErrUnauthorized":           LBC4010Unauthorized,
	"ErrInvalidToken":           LBC4010Unauthorized,
	"ErrSessionRevoked":         LBC4010Unauthorized,
	"ErrRefreshTokenExpired":    LBC4010Unauthorized,
	"ErrAccountDisabled":        LBC4030Forbidden,
	"ErrEmailNotVerified":       LBC4030Forbidden,
	"ErrGoogleEmailUnverified":  LBC4030Forbidden,
	"ErrLinkRequiresPassword":   LBC4090Conflict,
	"ErrNotFound":               LBC4040NotFound,
	"ErrForbidden":              LBC4030Forbidden,
	"ErrConflict":               LBC4090Conflict,
	"ErrInsufficientStock":      LBC4090Conflict,
	"ErrBusinessAlreadyExists":  LBC4090Conflict,
	"ErrPhoneInUse":             LBC4090Conflict,
	"ErrGSTINInUse":             LBC4090Conflict,
	"ErrInternalError":          LBC5000InternalServer,
}
