package auth

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	playground "github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth/googleauth"
	"github.com/localbizconnect/platform-service/internal/notification"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/validator"
)

const (
	sessionAbsoluteTTL      = 90 * 24 * time.Hour
	otpPurposeVerifyEmail   = "verify_email"
	otpPurposePasswordReset = "password_reset"

	providerGoogle    = "google"
	maxFullNameChars  = 100  // users.full_name CHECK
	maxAvatarURLChars = 2048 // users.avatar_url CHECK

	errPasswordRules = "password must be 8-72 bytes with an uppercase letter, lowercase letter, number and special character"
)

// Result of the verify-email transaction (see VerifyEmail).
const (
	otpInvalid     = "invalid"
	otpExpired     = "expired"
	otpMaxAttempts = "max_attempts"
	otpVerified    = "verified"
)

func (s *Handler) Register(c *gin.Context) {
	logger := s.Log(c)

	var req RegisterType
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBindError(c, err)
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	hash, err := authkit.HashPassword(req.Password)
	if err != nil {
		logger.Error("hash password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// User, first OTP and email job commit together: either the account exists
	// with a code on its way, or nothing was created and a retry is safe.
	err = s.Query.ExecTx(c.Request.Context(), func(q db.Querier) error {
		user, err := q.RegisterUser(c.Request.Context(), db.RegisterUserParams{
			FullName:     req.FullName,
			Email:        req.Email,
			PasswordHash: pgtype.Text{String: hash, Valid: true},
		})
		if err != nil {
			return err
		}
		return s.sendVerificationEmail(c, q, user)
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
			apierror.RespondWithAPIError(c, "ErrEmailAlreadyRegistered")
			return
		}
		logger.Error("register user", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, "User registered successfully, verification email sent")
}

func (s *Handler) Login(c *gin.Context) {
	logger := s.Log(c)

	var req LoginType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	// Over-long passwords can never match a stored hash; reject without
	// spending a bcrypt round on attacker-controlled input.
	if len(req.Password) > authkit.MaxPasswordBytes {
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "invalid email or password")
		return
	}

	user, err := s.Query.GetUserByEmail(c.Request.Context(), req.Email)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Same work as a real check so timing doesn't reveal which emails exist.
		authkit.BurnPasswordCheck(req.Password)
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "invalid email or password")
		return
	case err != nil:
		logger.Error("get user by email", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// OTP-only users have no password: treat exactly like a wrong password.
	if !user.PasswordHash.Valid {
		authkit.BurnPasswordCheck(req.Password)
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "invalid email or password")
		return
	}
	if !authkit.CheckPassword(user.PasswordHash.String, req.Password) {
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "invalid email or password")
		return
	}
	if user.Status != "active" {
		apierror.RespondWithAPIError(c, "ErrAccountDisabled")
		return
	}
	// Checked after the password so an unverified email is only revealed to
	// someone who actually knows the password.
	if !user.EmailVerifiedAt.Valid {
		apierror.RespondWithAPIError(c, "ErrEmailNotVerified")
		return
	}

	// Lazy cost upgrade: we have the plaintext now, so re-hash if the
	// stored hash is below the current cost. Failure here must not block login.
	if authkit.NeedsRehash(user.PasswordHash.String) {
		if newHash, err := authkit.HashPassword(req.Password); err != nil {
			logger.Warn("rehash password", zap.Error(err))
		} else if err := s.Query.UpdatePasswordHash(c.Request.Context(), db.UpdatePasswordHashParams{
			ID:           user.ID,
			PasswordHash: pgtype.Text{String: newHash, Valid: true},
		}); err != nil {
			logger.Warn("save rehashed password", zap.Error(err))
		}
	}

	if err := s.Query.RecordLoginSuccess(c.Request.Context(), user.ID); err != nil {
		logger.Warn("record login success", zap.Error(err))
	}

	resp, err := s.startSession(c, user)
	if err != nil {
		logger.Error("start session", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// VerifyEmail checks the code emailed at registration and marks the user's
// email verified.
func (s *Handler) VerifyEmail(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req VerifyEmailType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	code := strings.TrimSpace(req.Code)

	// Counting the attempt, checking the code, consuming it and marking the
	// email verified are one transaction (see checkOTP for why a rejected code
	// still commits).
	outcome := otpInvalid
	err := s.Query.ExecTx(ctx, func(q db.Querier) error {
		res, otp, err := s.checkOTP(ctx, q, email, otpPurposeVerifyEmail, code)
		if err != nil {
			return err
		}
		outcome = res
		if res != otpVerified {
			return nil
		}
		return q.SetEmailVerified(ctx, otp.UserID)
	})
	if err != nil {
		logger.Error("verify email", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	switch outcome {
	case otpVerified:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"verified": true})
	case otpExpired:
		apierror.RespondWithAPIError(c, "ErrOTPExpired")
	case otpMaxAttempts:
		apierror.RespondWithAPIError(c, "ErrOTPMaxAttempts")
	default:
		apierror.RespondWithAPIError(c, "ErrOTPInvalid")
	}
}

// ResendVerificationEmail issues a fresh code for an unverified account. It
// answers the same way whether or not the email exists or is already
// verified, so it can't be used to discover registered emails; only the
// per-email send limits (5/hour, 30s apart) are reported.
func (s *Handler) ResendVerificationEmail(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req ResendVerificationEmailType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))

	respondSent := func() {
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{
			"message": "if the account exists and is unverified, a new code has been sent",
		})
	}

	user, err := s.Query.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		respondSent()
		return
	}
	if err != nil {
		logger.Error("get user by email", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if user.EmailVerifiedAt.Valid {
		respondSent()
		return
	}

	now := s.Clock.Now()
	sent, err := s.Query.CountRecentOTPCodes(ctx, db.CountRecentOTPCodesParams{
		Destination: email,
		Purpose:     otpPurposeVerifyEmail,
		CreatedAt:   pgtype.Timestamptz{Time: now.Add(-authkit.OTPRateWindow), Valid: true},
	})
	if err != nil {
		logger.Error("count recent otp codes", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if sent >= authkit.OTPRateLimit {
		apierror.RespondWithAPIError(c, "ErrRateLimited", "too many codes requested, try again later")
		return
	}

	// Retire the previous code (if still live) so only the newest one works,
	// and enforce the minimum gap between sends.
	prev, err := s.Query.GetLatestOTPCode(ctx, db.GetLatestOTPCodeParams{
		Destination: email,
		Purpose:     otpPurposeVerifyEmail,
	})
	hasPrev := err == nil
	if hasPrev && now.Sub(prev.CreatedAt.Time) < authkit.OTPMinGap {
		apierror.RespondWithAPIError(c, "ErrRateLimited", "please wait before requesting another code")
		return
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.Error("get latest otp", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// Superseding the old code, creating the new one and queueing the email
	// commit together, so a failure never leaves the user without a live code.
	err = s.Query.ExecTx(ctx, func(q db.Querier) error {
		if hasPrev && !prev.ConsumedAt.Valid {
			if err := q.ConsumeOTPCode(ctx, db.ConsumeOTPCodeParams{
				ID:             prev.ID,
				ConsumedReason: pgtype.Text{String: "superseded", Valid: true},
			}); err != nil {
				return err
			}
		}
		return s.sendVerificationEmail(c, q, user)
	})
	if err != nil {
		logger.Error("resend verification", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	respondSent()
}

// sendVerificationEmail queues a verify_email code for the user.
func (s *Handler) sendVerificationEmail(c *gin.Context, q db.Querier, user db.User) error {
	return s.sendOTPEmail(c, q, user, otpPurposeVerifyEmail, notification.JobSendOTPEmail)
}

// sendOTPEmail creates an OTP of the given purpose for the user, stores only
// its HMAC in otp_codes, and queues the email job, using q so the caller
// decides the transaction. Delivery happens in the worker, not in the
// request, so a slow SMTP server can't stall the API. The raw code only ever
// lives in the job payload.
func (s *Handler) sendOTPEmail(c *gin.Context, q db.Querier, user db.User, purpose, jobType string) error {
	ctx := c.Request.Context()

	code, err := authkit.GenerateOTPCode()
	if err != nil {
		return err
	}

	var ip *netip.Addr
	if addr, err := netip.ParseAddr(c.ClientIP()); err == nil {
		ip = &addr
	}

	if _, err := q.CreateOTPCode(ctx, db.CreateOTPCodeParams{
		UserID:      user.ID,
		Channel:     "email",
		Destination: user.Email, // already lower-cased; the table CHECK requires it
		Purpose:     purpose,
		CodeHash:    authkit.HashOTPCode(s.Config.OTPSecret, purpose, user.Email, code),
		ExpiresAt:   pgtype.Timestamptz{Time: s.Clock.Now().Add(authkit.OTPTTL), Valid: true},
		RequestIp:   ip,
	}); err != nil {
		return err
	}

	return notification.Enqueue(ctx, q, jobType, notification.SendOTPEmailPayload{
		To:   user.Email,
		Code: code,
	})
}

// checkOTP validates a submitted code against the newest OTP for
// email+purpose and, on a match, consumes it. Run it inside ExecTx with the
// follow-up writes.
//
// A rejected code returns a non-verified outcome with a nil error on
// purpose: the transaction must still commit the attempt count, or the cap
// would never apply. Only DB errors are returned, and they roll back.
func (s *Handler) checkOTP(ctx context.Context, q db.Querier, email, purpose, code string) (string, db.OtpCode, error) {
	otp, err := q.GetLatestOTPCode(ctx, db.GetLatestOTPCodeParams{Destination: email, Purpose: purpose})
	if errors.Is(err, pgx.ErrNoRows) {
		return otpInvalid, db.OtpCode{}, nil
	}
	if err != nil {
		return "", db.OtpCode{}, err
	}

	// Only the newest code counts, and only while it is unused, unexpired
	// and under its attempt cap.
	switch {
	case otp.ConsumedAt.Valid:
		return otpInvalid, otp, nil
	case s.Clock.Now().After(otp.ExpiresAt.Time):
		return otpExpired, otp, nil
	case otp.Attempts >= otp.MaxAttempts:
		return otpMaxAttempts, otp, nil
	}

	// The UPDATE takes the row lock, so concurrent guesses serialize here
	// and each sees its own attempt number.
	otp, err = q.IncrementOTPAttempts(ctx, otp.ID)
	if err != nil {
		return "", db.OtpCode{}, err
	}
	if otp.Attempts > otp.MaxAttempts { // lost the race for the last attempt
		return otpMaxAttempts, otp, nil
	}

	if !authkit.VerifyOTPCode(s.Config.OTPSecret, purpose, email, code, otp.CodeHash) {
		if otp.Attempts >= otp.MaxAttempts {
			err := q.ConsumeOTPCode(ctx, db.ConsumeOTPCodeParams{
				ID:             otp.ID,
				ConsumedReason: pgtype.Text{String: "max_attempts", Valid: true},
			})
			return otpInvalid, otp, err
		}
		return otpInvalid, otp, nil
	}

	err = q.ConsumeOTPCode(ctx, db.ConsumeOTPCodeParams{
		ID:             otp.ID,
		ConsumedReason: pgtype.Text{String: "verified", Valid: true},
	})
	if err != nil {
		return "", db.OtpCode{}, err
	}
	return otpVerified, otp, nil
}

// respondBindError answers a failed ShouldBindJSON: 400, with the password
// rules spelled out when it was the "password" tag that failed.
func respondBindError(c *gin.Context, err error) {
	var verrs playground.ValidationErrors
	if errors.As(err, &verrs) {
		for _, fe := range verrs {
			if fe.Tag() == validator.PasswordTag {
				apierror.RespondWithAPIError(c, "ErrInvalidInput", errPasswordRules)
				return
			}
		}
	}
	apierror.RespondWithAPIError(c, "ErrInvalidInput")
}

// respondOTPOutcome writes the error response for a non-verified checkOTP result.
func respondOTPOutcome(c *gin.Context, outcome string) {
	switch outcome {
	case otpExpired:
		apierror.RespondWithAPIError(c, "ErrOTPExpired")
	case otpMaxAttempts:
		apierror.RespondWithAPIError(c, "ErrOTPMaxAttempts")
	default:
		apierror.RespondWithAPIError(c, "ErrOTPInvalid")
	}
}

// ChangePassword changes the password of the signed-in user. Every session
// is revoked and every access token invalidated (token_version bump); the
// caller gets a fresh session so this device stays signed in.
func (s *Handler) ChangePassword(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	user, ok := UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return
	}

	var req ChangePasswordType
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBindError(c, err)
		return
	}
	if req.NewPassword == req.CurrentPassword {
		apierror.RespondWithAPIError(c, "ErrInvalidInput", "new password must be different from the current password")
		return
	}

	// Google-only (or OTP-only) accounts have no current password to prove;
	// forgot/reset-password is how they add one.
	if !user.PasswordHash.Valid {
		apierror.RespondWithAPIError(c, "ErrUnauthorized",
			"this account has no password yet; use forgot password to set one")
		return
	}
	if len(req.CurrentPassword) > authkit.MaxPasswordBytes ||
		!authkit.CheckPassword(user.PasswordHash.String, req.CurrentPassword) {
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "current password is incorrect")
		return
	}

	hash, err := authkit.HashPassword(req.NewPassword)
	if err != nil {
		logger.Error("hash password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	if err := s.setPasswordAndRevoke(ctx, user.ID, hash); err != nil {
		logger.Error("change password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// token_version moved, so re-read the user before issuing the new tokens.
	user, err = s.Query.GetUserByID(ctx, user.ID)
	if err == nil {
		var resp AuthResponse
		if resp, err = s.startSession(c, user); err == nil {
			apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
			return
		}
	}
	// The password is already changed; don't report failure for that.
	logger.Error("start session after password change", zap.Error(err))
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"password_changed": true})
}

// ForgotPassword emails a reset code. It answers identically whether or not
// the account exists, is rate-limited or is disabled, so it can't be used to
// discover registered emails (limits are enforced silently).
func (s *Handler) ForgotPassword(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req ForgotPasswordType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))

	respondSent := func() {
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{
			"message": "if the account exists, a password reset code has been sent",
		})
	}

	user, err := s.Query.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		respondSent()
		return
	}
	if err != nil {
		logger.Error("get user by email", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if user.Status != "active" {
		respondSent()
		return
	}

	now := s.Clock.Now()
	sent, err := s.Query.CountRecentOTPCodes(ctx, db.CountRecentOTPCodesParams{
		Destination: email,
		Purpose:     otpPurposePasswordReset,
		CreatedAt:   pgtype.Timestamptz{Time: now.Add(-authkit.OTPRateWindow), Valid: true},
	})
	if err != nil {
		logger.Error("count recent otp codes", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if sent >= authkit.OTPRateLimit {
		respondSent()
		return
	}

	prev, err := s.Query.GetLatestOTPCode(ctx, db.GetLatestOTPCodeParams{
		Destination: email,
		Purpose:     otpPurposePasswordReset,
	})
	hasPrev := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.Error("get latest otp", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if hasPrev && now.Sub(prev.CreatedAt.Time) < authkit.OTPMinGap {
		respondSent()
		return
	}

	// Retiring the old code, creating the new one and queueing the email
	// commit together, so a failure never leaves the user without a live code.
	err = s.Query.ExecTx(ctx, func(q db.Querier) error {
		if hasPrev && !prev.ConsumedAt.Valid {
			if err := q.ConsumeOTPCode(ctx, db.ConsumeOTPCodeParams{
				ID:             prev.ID,
				ConsumedReason: pgtype.Text{String: "superseded", Valid: true},
			}); err != nil {
				return err
			}
		}
		return s.sendOTPEmail(c, q, user, otpPurposePasswordReset, notification.JobSendPasswordResetEmail)
	})
	if err != nil {
		logger.Error("forgot password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	respondSent()
}

// ResetPassword sets a new password using the code from ForgotPassword. The
// code check, the password update and the session revocation are one
// transaction; a wrong code still commits its attempt count.
func (s *Handler) ResetPassword(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req ResetPasswordType
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBindError(c, err)
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	code := strings.TrimSpace(req.Code)

	hash, err := authkit.HashPassword(req.NewPassword)
	if err != nil {
		logger.Error("hash password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	outcome := otpInvalid
	err = s.Query.ExecTx(ctx, func(q db.Querier) error {
		res, otp, err := s.checkOTP(ctx, q, email, otpPurposePasswordReset, code)
		if err != nil {
			return err
		}
		outcome = res
		if res != otpVerified {
			return nil
		}
		if err := setPasswordAndRevoke(ctx, q, otp.UserID, hash); err != nil {
			return err
		}
		// Receiving the code proves control of the mailbox.
		return q.SetEmailVerified(ctx, otp.UserID)
	})
	if err != nil {
		logger.Error("reset password", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if outcome != otpVerified {
		respondOTPOutcome(c, outcome)
		return
	}

	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"password_reset": true})
}

// setPasswordAndRevoke stores the new hash (bumping token_version, which
// kills every access token) and revokes every refresh-token session. Both
// run on q, so call it inside ExecTx.
func setPasswordAndRevoke(ctx context.Context, q db.Querier, userID pgtype.UUID, hash string) error {
	if err := q.SetPassword(ctx, db.SetPasswordParams{
		ID:           userID,
		PasswordHash: pgtype.Text{String: hash, Valid: true},
	}); err != nil {
		return err
	}
	return q.RevokeAllUserSessions(ctx, db.RevokeAllUserSessionsParams{
		UserID:       userID,
		RevokeReason: pgtype.Text{String: "password_change", Valid: true},
	})
}

func (s *Handler) setPasswordAndRevoke(ctx context.Context, userID pgtype.UUID, hash string) error {
	return s.Query.ExecTx(ctx, func(q db.Querier) error {
		return setPasswordAndRevoke(ctx, q, userID, hash)
	})
}

// Refresh exchanges a valid refresh token for a new access token and a new
// refresh token (rotation). Presenting an already-rotated token revokes the
// whole session: that is the signal the token was stolen.
func (s *Handler) Refresh(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req RefreshType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}

	presented, err := hex.DecodeString(authkit.HashRefreshToken(req.RefreshToken))
	if err != nil {
		logger.Error("decode refresh hash", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	session, err := s.Query.GetUserSessionByHash(ctx, presented)
	if errors.Is(err, pgx.ErrNoRows) {
		apierror.RespondWithAPIError(c, "ErrInvalidToken")
		return
	}
	if err != nil {
		logger.Error("get session by hash", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	if session.RevokedAt.Valid || session.DeletedAt.Valid {
		apierror.RespondWithAPIError(c, "ErrSessionRevoked")
		return
	}

	// The token matched the previous slot, not the current one: it was already
	// rotated, so someone is replaying it. Kill the session.
	if !bytes.Equal(session.RefreshTokenHash, presented) {
		logger.Warn("refresh token reuse detected", zap.String("session_id", authkit.FormatUUID(session.ID.Bytes)))
		if err := s.Query.RevokeUserSession(ctx, db.RevokeUserSessionParams{
			ID:           session.ID,
			RevokeReason: pgtype.Text{String: "token_reuse", Valid: true},
		}); err != nil {
			logger.Error("revoke session on reuse", zap.Error(err))
			apierror.RespondWithAPIError(c, "ErrInternalError")
			return
		}
		apierror.RespondWithAPIError(c, "ErrSessionRevoked")
		return
	}

	now := s.Clock.Now()
	if now.After(session.ExpiresAt.Time) || now.After(session.AbsoluteExpiresAt.Time) {
		apierror.RespondWithAPIError(c, "ErrRefreshTokenExpired")
		return
	}

	user, err := s.Query.GetUserByID(ctx, session.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		apierror.RespondWithAPIError(c, "ErrSessionRevoked")
		return
	}
	if err != nil {
		logger.Error("get user by id", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if user.Status != "active" {
		apierror.RespondWithAPIError(c, "ErrAccountDisabled")
		return
	}

	userID := authkit.FormatUUID(user.ID.Bytes)
	access, err := authkit.IssueAccessToken(s.Clock, s.Config.JWTSecret, userID, user.TokenVersion)
	if err != nil {
		logger.Error("issue access token", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	rawRefresh, refreshHash, err := authkit.NewRefreshToken()
	if err != nil {
		logger.Error("new refresh token", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	newHash, err := hex.DecodeString(refreshHash)
	if err != nil {
		logger.Error("decode new refresh hash", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// Sliding expiry, capped by the session's hard limit (the table requires
	// expires_at <= absolute_expires_at).
	expiresAt := now.Add(authkit.RefreshTokenTTL)
	if expiresAt.After(session.AbsoluteExpiresAt.Time) {
		expiresAt = session.AbsoluteExpiresAt.Time
	}

	// The UPDATE only matches an unrevoked row; no row means the session was
	// revoked (e.g. logout) between the lookup and now.
	if _, err := s.Query.RotateUserSession(ctx, db.RotateUserSessionParams{
		ID:               session.ID,
		RefreshTokenHash: newHash,
		ExpiresAt:        pgtype.Timestamptz{Time: expiresAt, Valid: true},
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apierror.RespondWithAPIError(c, "ErrSessionRevoked")
			return
		}
		logger.Error("rotate session", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", AuthResponse{
		User:         NewUserResponse(userID, user),
		AccessToken:  access,
		RefreshToken: rawRefresh,
	})
}

// Logout revokes the session behind the given refresh token. It is
// idempotent: an unknown, stale or already-revoked token still gets a 200, so
// a client can always clear its local state.
func (s *Handler) Logout(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req LogoutType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}

	presented, err := hex.DecodeString(authkit.HashRefreshToken(req.RefreshToken))
	if err != nil {
		logger.Error("decode refresh hash", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	session, err := s.Query.GetUserSessionByHash(ctx, presented)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// nothing to revoke
	case err != nil:
		logger.Error("get session by hash", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	case !session.RevokedAt.Valid && bytes.Equal(session.RefreshTokenHash, presented):
		// Only the current token may log out; a rotated (stale) token must not.
		if err := s.Query.RevokeUserSession(ctx, db.RevokeUserSessionParams{
			ID:           session.ID,
			RevokeReason: pgtype.Text{String: "logout", Valid: true},
		}); err != nil {
			logger.Error("revoke session", zap.Error(err))
			apierror.RespondWithAPIError(c, "ErrInternalError")
			return
		}
	}

	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"logged_out": true})
}

// GoogleLogin signs in with a Google ID token. One endpoint covers every
// case, so there is no separate "register with Google":
//
//   - the Google account (sub) is already linked: load that user, refresh
//     last_login/avatar, start a session;
//   - not linked, and the email matches an existing account:
//   - Google reports the email verified: link it automatically;
//   - Google reports it unverified: don't auto-link, ask for the account's
//     password first (409 LinkRequiresPassword; resend with "password");
//   - not linked, no such account: create a password-less, email-verified one
//     (an unverified Google email can't create an account).
//
// Google's email_verified claim is what proves mailbox ownership, so no
// verification code is involved.
func (s *Handler) GoogleLogin(c *gin.Context) {
	logger := s.Log(c)
	ctx := c.Request.Context()

	var req GoogleLoginType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}

	claims, err := s.Google.Verify(ctx, req.IDToken)
	switch {
	case errors.Is(err, googleauth.ErrInvalidToken):
		logger.Warn("google id token rejected", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInvalidToken")
		return
	case err != nil:
		logger.Error("verify google id token", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}

	// A concurrent first sign-in for the same person can lose the insert race
	// (unique violation); the retry then finds the winner's rows.
	var res googleResolution
	for attempt := 0; attempt < 2; attempt++ {
		res, err = s.resolveGoogleUser(ctx, claims, req.Password)
		if !isUniqueViolation(err) {
			break
		}
	}
	if isUniqueViolation(err) {
		// Same email, but the account is already linked to a different Google account.
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "this account is linked to a different Google account")
		return
	}
	if err != nil {
		logger.Error("resolve google user", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	switch {
	case res.disabled:
		apierror.RespondWithAPIError(c, "ErrAccountDisabled")
		return
	case res.emailUnverified:
		apierror.RespondWithAPIError(c, "ErrGoogleEmailUnverified")
		return
	case res.needsPassword:
		apierror.RespondWithAPIError(c, "ErrLinkRequiresPassword")
		return
	case res.wrongPassword:
		apierror.RespondWithAPIError(c, "ErrUnauthorized", "incorrect password")
		return
	}

	if err := s.Query.RecordLoginSuccess(ctx, res.user.ID); err != nil {
		logger.Warn("record login success", zap.Error(err))
	}
	resp, err := s.startSession(c, res.user)
	if err != nil {
		logger.Error("start session", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", GoogleAuthResponse{AuthResponse: resp, IsNewUser: res.isNew})
}

// googleResolution is the outcome of resolveGoogleUser; at most one of the
// refusal flags is set, and user is only meaningful when none is.
type googleResolution struct {
	user  db.User
	isNew bool

	disabled        bool // account is not active
	emailUnverified bool // Google's email is unverified and there's nothing safe to link to
	needsPassword   bool // unverified Google email + existing password account: ask for it
	wrongPassword   bool // ... and the one supplied was wrong
}

// resolveGoogleUser finds, links or creates the user for a Google identity
// and refreshes its avatar, all in one transaction.
func (s *Handler) resolveGoogleUser(ctx context.Context, claims googleauth.Claims, password string) (googleResolution, error) {
	var res googleResolution
	err := s.Query.ExecTx(ctx, func(q db.Querier) error {
		res = googleResolution{}

		acct, err := q.GetOAuthAccount(ctx, db.GetOAuthAccountParams{Provider: providerGoogle, ProviderUserID: claims.Subject})
		if err == nil {
			// Returning Google user: the sub is the identity, whatever the email says now.
			user, err := q.GetUserByID(ctx, acct.UserID)
			if err != nil {
				return err
			}
			if user.Status != "active" {
				res.disabled = true
				return nil
			}
			if err := q.TouchOAuthAccount(ctx, acct.ID); err != nil {
				return err
			}
			res.user, err = refreshAvatar(ctx, q, user, claims.Picture)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// First time we see this Google account: match by email, or create.
		user, err := q.GetUserByEmail(ctx, claims.Email)
		switch {
		case err == nil:
			if user.Status != "active" {
				res.disabled = true
				return nil
			}
			if claims.EmailVerified {
				if !user.EmailVerifiedAt.Valid {
					// Someone may have pre-registered this address with a password they
					// chose, without ever proving they own it. Google just proved the
					// real owner does, so drop that password and every session it could
					// have.
					if err := q.SetPassword(ctx, db.SetPasswordParams{ID: user.ID}); err != nil {
						return err
					}
					if err := q.RevokeAllUserSessions(ctx, db.RevokeAllUserSessionsParams{
						UserID:       user.ID,
						RevokeReason: pgtype.Text{String: "password_change", Valid: true},
					}); err != nil {
						return err
					}
					if err := q.SetEmailVerified(ctx, user.ID); err != nil {
						return err
					}
				}
			} else {
				// Google doesn't vouch for this address, so it can't prove anything
				// about the existing account: only its own password can.
				switch {
				case !user.PasswordHash.Valid:
					res.emailUnverified = true
					return nil
				case password == "":
					res.needsPassword = true
					return nil
				case !authkit.CheckPassword(user.PasswordHash.String, password):
					res.wrongPassword = true
					return nil
				}
			}
		case errors.Is(err, pgx.ErrNoRows):
			if !claims.EmailVerified {
				res.emailUnverified = true
				return nil
			}
			user, err = q.RegisterUser(ctx, db.RegisterUserParams{
				FullName: googleFullName(claims),
				Email:    claims.Email,
				// no password: Google is the credential
			})
			if err != nil {
				return err
			}
			if err := q.SetEmailVerified(ctx, user.ID); err != nil {
				return err
			}
			res.isNew = true
		default:
			return err
		}

		if _, err := q.CreateOAuthAccount(ctx, db.CreateOAuthAccountParams{
			UserID:         user.ID,
			Provider:       providerGoogle,
			ProviderUserID: claims.Subject,
			Email:          pgtype.Text{String: claims.Email, Valid: true},
		}); err != nil {
			return err
		}

		// Re-read inside refreshAvatar's path: verified-at and token_version may have just changed.
		user, err = q.GetUserByID(ctx, user.ID)
		if err != nil {
			return err
		}
		res.user, err = refreshAvatar(ctx, q, user, claims.Picture)
		return err
	})
	return res, err
}

// refreshAvatar stores Google's current picture URL when it changed and
// returns the up-to-date user. An empty picture leaves the avatar alone.
func refreshAvatar(ctx context.Context, q db.Querier, user db.User, picture string) (db.User, error) {
	if picture == "" || len(picture) > maxAvatarURLChars || user.AvatarUrl.String == picture {
		return user, nil
	}
	if err := q.SetUserAvatar(ctx, db.SetUserAvatarParams{ID: user.ID, AvatarUrl: pgtype.Text{String: picture, Valid: true}}); err != nil {
		return db.User{}, err
	}
	user.AvatarUrl = pgtype.Text{String: picture, Valid: true}
	return user, nil
}

func NewUserResponse(id string, user db.User) UserResponse {
	return UserResponse{
		ID: id, Email: user.Email, FullName: user.FullName, AvatarURL: user.AvatarUrl.String,
		Phone: user.Phone.String, PhoneVerified: user.PhoneVerifiedAt.Valid,
	}
}

// googleFullName: Google's display name, else the email's local part,
// clipped to the column's 100-character limit.
func googleFullName(claims googleauth.Claims) string {
	name := strings.TrimSpace(claims.Name)
	if name == "" {
		name, _, _ = strings.Cut(claims.Email, "@")
	}
	if r := []rune(name); len(r) > maxFullNameChars {
		name = string(r[:maxFullNameChars])
	}
	return name
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// startSession issues an access token and a stored refresh-token session.
func (s *Handler) startSession(c *gin.Context, user db.User) (AuthResponse, error) {
	now := s.Clock.Now()
	userID := authkit.FormatUUID(user.ID.Bytes)

	access, err := authkit.IssueAccessToken(s.Clock, s.Config.JWTSecret, userID, user.TokenVersion)
	if err != nil {
		return AuthResponse{}, err
	}
	rawRefresh, refreshHash, err := authkit.NewRefreshToken()
	if err != nil {
		return AuthResponse{}, err
	}
	hashBytes, err := hex.DecodeString(refreshHash)
	if err != nil {
		return AuthResponse{}, err
	}

	var ip *netip.Addr
	if addr, err := netip.ParseAddr(c.ClientIP()); err == nil {
		ip = &addr
	}
	ua := c.GetHeader("User-Agent")
	if len(ua) > 500 {
		ua = ua[:500]
	}

	if _, err := s.Query.CreateUserSession(c.Request.Context(), db.CreateUserSessionParams{
		UserID:            user.ID,
		RefreshTokenHash:  hashBytes,
		IpAddress:         ip,
		UserAgent:         pgtype.Text{String: ua, Valid: ua != ""},
		ExpiresAt:         pgtype.Timestamptz{Time: now.Add(authkit.RefreshTokenTTL), Valid: true},
		AbsoluteExpiresAt: pgtype.Timestamptz{Time: now.Add(sessionAbsoluteTTL), Valid: true},
	}); err != nil {
		return AuthResponse{}, err
	}

	return AuthResponse{
		User:         NewUserResponse(userID, user),
		AccessToken:  access,
		RefreshToken: rawRefresh,
	}, nil
}
