package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/auth/googleauth"
	"github.com/localbizconnect/platform-service/internal/notification"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// ---------------------------------------------------------------------------
// tests
// ---------------------------------------------------------------------------

func TestRegister(t *testing.T) {
	valid := RegisterType{Email: "New@Example.COM", Password: goodPassword, FullName: "New User"}

	runCases(t, "/register", []tc{
		{
			name: "success stores lower-cased user, otp and email job", body: valid, status: http.StatusCreated,
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				u := st.User("new@example.com")
				expect(t, u.Email != "", "user not stored with lower-cased email")
				expect(t, authkit.CheckPassword(u.PasswordHash.String, goodPassword), "password not stored hashed")
				otps := st.OtpsFor("new@example.com", otpPurposeVerifyEmail)
				expect(t, len(otps) == 1 && otps[0].UserID == u.ID, "want 1 otp for the new user, got %d", len(otps))
				expect(t, len(st.Jobs) == 1 && st.Jobs[0].JobType == notification.JobSendOTPEmail, "want one send_otp_email job, got %+v", st.Jobs)

				var p notification.SendOTPEmailPayload
				_ = json.Unmarshal(st.Jobs[0].Payload, &p)
				expect(t, p.To == "new@example.com", "job addressed to %q", p.To)
				expect(t, authkit.VerifyOTPCode(testOTPSecret, otpPurposeVerifyEmail, p.To, p.Code, otps[0].CodeHash),
					"emailed code does not match the stored hash")
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "missing fields", body: RegisterType{Email: "a@b.co"}, wantErr: "ErrInvalidInput"},
		{name: "invalid email", body: RegisterType{Email: "nope", Password: goodPassword, FullName: "New User"}, wantErr: "ErrInvalidInput"},
		{name: "password lacks special character", body: RegisterType{Email: "a@b.co", Password: "Password123", FullName: "New User"}, wantErr: "ErrInvalidInput"},
		{name: "password lacks uppercase", body: RegisterType{Email: "a@b.co", Password: "password1!", FullName: "New User"}, wantErr: "ErrInvalidInput"},
		{
			name: "duplicate email", body: valid, wantErr: "ErrEmailAlreadyRegistered",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddUser(t, "new@example.com", nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Users) == 1 && len(st.Otps) == 0 && len(st.Jobs) == 0, "duplicate must not create anything")
			},
		},
		{
			name: "otp insert fails: user rolled back", body: valid, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.FailOn["CreateOTPCode"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Users) == 0, "user survived a failed transaction")
			},
		},
		{
			name: "job enqueue fails: user and otp rolled back", body: valid, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.FailOn["EnqueueJob"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Users) == 0 && len(st.Otps) == 0, "partial register survived: %d users, %d otps", len(st.Users), len(st.Otps))
			},
		},
		{
			name: "unexpected db error", body: valid, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.FailOn["RegisterUser"] = errBoom
				return nil
			},
		},
	})
}

func TestLogin(t *testing.T) {
	const email = "user@example.com"
	good := LoginType{Email: "User@Example.com", Password: goodPassword}
	withUser := func(mod func(*db.User)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			st.AddUser(t, email, mod)
			return nil
		}
	}

	runCases(t, "/login", []tc{
		{
			name: "success returns tokens and starts a session", body: good, setup: withUser(nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				a := decodeAuth(t, data)
				expect(t, a.AccessToken != "" && a.RefreshToken != "", "missing tokens: %+v", a)
				expect(t, a.User.Email == email, "wrong user in response: %+v", a.User)
				expect(t, len(st.Sessions) == 1 && bytes.Equal(st.Sessions[0].RefreshTokenHash, tokenHash(a.RefreshToken)),
					"session not stored under the returned refresh token")
				expect(t, st.User(email).LastLoginAt.Valid, "last_login_at not recorded")
				claims, err := authkit.ParseAccessToken(st.Clock, testJWTSecret, a.AccessToken)
				expect(t, err == nil && claims.UserID == a.User.ID, "access token does not identify the user")
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "invalid email", body: LoginType{Email: "x", Password: goodPassword}, wantErr: "ErrInvalidInput"},
		{name: "unknown email", body: good, wantErr: "ErrUnauthorized"},
		{name: "wrong password", body: LoginType{Email: email, Password: "Wr0ng!Password"}, setup: withUser(nil), wantErr: "ErrUnauthorized"},
		{
			name: "account without a password", body: good, wantErr: "ErrUnauthorized",
			setup: withUser(func(u *db.User) { u.PasswordHash = pgtype.Text{} }),
		},
		{name: "disabled account", body: good, wantErr: "ErrAccountDisabled", setup: withUser(func(u *db.User) { u.Status = "suspended" })},
		{
			name: "unverified email", body: good, wantErr: "ErrEmailNotVerified",
			setup: withUser(func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }),
		},
		{
			name: "unverified email is hidden from a wrong password", wantErr: "ErrUnauthorized",
			body:  LoginType{Email: email, Password: "Wr0ng!Password"},
			setup: withUser(func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }),
		},
		{
			name: "session insert fails", body: good, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddUser(t, email, nil)
				st.FailOn["CreateUserSession"] = errBoom
				return nil
			},
		},
		{
			name: "lookup fails", body: good, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.FailOn["GetUserByEmail"] = errBoom
				return nil
			},
		},
	})
}

func TestVerifyEmail(t *testing.T) {
	const email = "user@example.com"
	unverified := func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }
	// seed creates an unverified user plus one OTP (customised by mod).
	seed := func(code string, mod func(*db.OtpCode)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			u := st.AddUser(t, email, unverified)
			st.AddOTP(u, otpPurposeVerifyEmail, code, mod)
			return nil
		}
	}
	body := func(code string) VerifyEmailType { return VerifyEmailType{Email: email, Code: code} }

	runCases(t, "/verify-email", []tc{
		{
			name: "correct code verifies and consumes the otp", body: VerifyEmailType{Email: "User@Example.com", Code: "123456"},
			setup: seed("123456", nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, strings.Contains(string(data), `"verified":true`), "unexpected data %s", data)
				expect(t, st.User(email).EmailVerifiedAt.Valid, "email not marked verified")
				o := st.OtpsFor(email, otpPurposeVerifyEmail)[0]
				expect(t, o.ConsumedAt.Valid && o.ConsumedReason.String == "verified" && o.Attempts == 1, "otp state %+v", o)
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "code of wrong length", body: body("12345"), wantErr: "ErrInvalidInput"},
		{name: "no otp exists", body: body("123456"), wantErr: "ErrOTPInvalid"},
		{
			name: "wrong code counts an attempt and keeps the otp live", body: body("000000"), setup: seed("123456", nil),
			wantErr: "ErrOTPInvalid",
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				o := st.OtpsFor(email, otpPurposeVerifyEmail)[0]
				expect(t, o.Attempts == 1 && !o.ConsumedAt.Valid, "attempt must persist, otp stay live: %+v", o)
				expect(t, !st.User(email).EmailVerifiedAt.Valid, "wrong code verified the email")
			},
		},
		{
			name: "wrong code on the last attempt burns the otp", body: body("000000"), wantErr: "ErrOTPInvalid",
			setup: seed("123456", func(o *db.OtpCode) { o.Attempts = 4 }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				o := st.OtpsFor(email, otpPurposeVerifyEmail)[0]
				expect(t, o.Attempts == 5 && o.ConsumedReason.String == "max_attempts", "otp state %+v", o)
			},
		},
		{
			name: "attempt cap already reached", body: body("123456"), wantErr: "ErrOTPMaxAttempts",
			setup: seed("123456", func(o *db.OtpCode) { o.Attempts = 5 }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, !st.User(email).EmailVerifiedAt.Valid, "correct code accepted past the cap")
			},
		},
		{
			name: "expired otp", body: body("123456"), wantErr: "ErrOTPExpired",
			setup: seed("123456", func(o *db.OtpCode) {
				o.ExpiresAt = pgtype.Timestamptz{Time: o.CreatedAt.Time.Add(time.Minute), Valid: true}
			}),
		},
		{
			name: "already consumed otp", body: body("123456"), wantErr: "ErrOTPInvalid",
			setup: seed("123456", func(o *db.OtpCode) {
				o.ConsumedAt = o.CreatedAt
				o.ConsumedReason = pgtype.Text{String: "verified", Valid: true}
			}),
		},
		{
			name: "only the newest code counts", body: body("111111"), wantErr: "ErrOTPInvalid",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposeVerifyEmail, "111111", func(o *db.OtpCode) { o.CreatedAt = st.Ts(-4 * time.Minute) })
				st.AddOTP(u, otpPurposeVerifyEmail, "222222", nil)
				return nil
			},
		},
		{
			name: "a password-reset code cannot verify an email", body: body("123456"), wantErr: "ErrOTPInvalid",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposePasswordReset, "123456", nil)
				return nil
			},
		},
		{
			name: "marking verified fails: attempt and consume roll back", body: body("123456"), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				seed("123456", nil)(t, st)
				st.FailOn["SetEmailVerified"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				o := st.OtpsFor(email, otpPurposeVerifyEmail)[0]
				expect(t, o.Attempts == 0 && !o.ConsumedAt.Valid, "partial verification survived: %+v", o)
			},
		},
		{
			name: "attempt increment fails", body: body("123456"), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				seed("123456", nil)(t, st)
				st.FailOn["IncrementOTPAttempts"] = errBoom
				return nil
			},
		},
		{
			name: "otp lookup fails", body: body("123456"), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.FailOn["GetLatestOTPCode"] = errBoom
				return nil
			},
		},
	})
}

func TestResendVerificationEmail(t *testing.T) {
	const email = "user@example.com"
	body := ResendVerificationEmailType{Email: "User@Example.com"}
	unverified := func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }
	noNewMail := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		expect(t, len(st.Jobs) == 0, "no email should be queued, got %d jobs", len(st.Jobs))
	}

	runCases(t, "/resend-verification-email", []tc{
		{
			name: "success supersedes the old code and queues a new email", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposeVerifyEmail, "123456", nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				otps := st.OtpsFor(email, otpPurposeVerifyEmail)
				expect(t, len(otps) == 2, "want old + new otp, got %d", len(otps))
				expect(t, otps[0].ConsumedReason.String == "superseded", "old otp not superseded: %+v", otps[0])
				expect(t, !otps[1].ConsumedAt.Valid, "new otp must be live")
				expect(t, len(st.Jobs) == 1 && st.Jobs[0].JobType == notification.JobSendOTPEmail, "jobs: %+v", st.Jobs)
			},
		},
		{
			name: "first code for a user with none yet", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string { st.AddUser(t, email, unverified); return nil },
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.OtpsFor(email, otpPurposeVerifyEmail)) == 1 && len(st.Jobs) == 1, "otp/job not created")
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "unknown email answers the same, sends nothing", body: body, check: noNewMail},
		{
			name: "already verified answers the same, sends nothing", body: body, check: noNewMail,
			setup: func(t *testing.T, st *fakeStore) map[string]string { st.AddUser(t, email, nil); return nil },
		},
		{
			name: "hourly cap reached", body: body, wantErr: "ErrRateLimited",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				for i := 0; i < authkit.OTPRateLimit; i++ {
					st.AddOTP(u, otpPurposeVerifyEmail, "123456", func(o *db.OtpCode) { o.CreatedAt = st.Ts(-10 * time.Minute) })
				}
				return nil
			},
			check: noNewMail,
		},
		{
			name: "minimum gap between sends", body: body, wantErr: "ErrRateLimited",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposeVerifyEmail, "123456", func(o *db.OtpCode) { o.CreatedAt = st.Ts(-5 * time.Second) })
				return nil
			},
			check: noNewMail,
		},
		{
			name: "new otp insert fails: old code stays live", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposeVerifyEmail, "123456", nil)
				st.FailOn["CreateOTPCode"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, !st.OtpsFor(email, otpPurposeVerifyEmail)[0].ConsumedAt.Valid, "old code was retired without a replacement")
			},
		},
		{
			name: "enqueue fails: supersede and new otp roll back", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, unverified)
				st.AddOTP(u, otpPurposeVerifyEmail, "123456", nil)
				st.FailOn["EnqueueJob"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				otps := st.OtpsFor(email, otpPurposeVerifyEmail)
				expect(t, len(otps) == 1 && !otps[0].ConsumedAt.Valid, "partial resend survived: %+v", otps)
			},
		},
		{
			name: "lookup fails", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string { st.FailOn["GetUserByEmail"] = errBoom; return nil },
		},
	})
}

func TestRefresh(t *testing.T) {
	const (
		email = "user@example.com"
		raw   = "raw-refresh-token"
	)
	body := RefreshType{RefreshToken: raw}
	withSession := func(userMod func(*db.User), sessMod func(*db.UserSession)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			u := st.AddUser(t, email, userMod)
			st.AddSession(u, raw, sessMod)
			return nil
		}
	}

	runCases(t, "/refresh", []tc{
		{
			name: "success rotates the refresh token", body: body, setup: withSession(nil, nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				a := decodeAuth(t, data)
				expect(t, a.AccessToken != "" && a.RefreshToken != "" && a.RefreshToken != raw, "tokens not rotated: %+v", a)
				s := st.Sessions[0]
				expect(t, bytes.Equal(s.RefreshTokenHash, tokenHash(a.RefreshToken)), "session holds the wrong current token")
				expect(t, bytes.Equal(s.PreviousTokenHash, tokenHash(raw)), "old token not kept for reuse detection")
				expect(t, s.ExpiresAt.Time.Equal(st.Clock.T.Add(authkit.RefreshTokenTTL)), "sliding expiry not extended: %v", s.ExpiresAt.Time)
			},
		},
		{
			name: "expiry is capped at the absolute limit", body: body,
			setup: withSession(nil, func(s *db.UserSession) {
				s.ExpiresAt = pgtype.Timestamptz{Time: time.Date(2026, 1, 19, 12, 0, 0, 0, time.UTC), Valid: true}
				s.AbsoluteExpiresAt = pgtype.Timestamptz{Time: time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC), Valid: true}
			}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.Sessions[0].ExpiresAt.Time.Equal(st.Sessions[0].AbsoluteExpiresAt.Time), "expiry exceeds absolute limit: %v", st.Sessions[0].ExpiresAt.Time)
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "missing token", body: RefreshType{}, wantErr: "ErrInvalidInput"},
		{name: "unknown token", body: body, wantErr: "ErrInvalidToken"},
		{
			name: "revoked session", body: body, wantErr: "ErrSessionRevoked",
			setup: withSession(nil, func(s *db.UserSession) { s.RevokedAt = s.CreatedAt }),
		},
		{
			name: "reused (already rotated) token revokes the session", body: body, wantErr: "ErrSessionRevoked",
			setup: withSession(nil, func(s *db.UserSession) {
				s.PreviousTokenHash = s.RefreshTokenHash
				s.RefreshTokenHash = tokenHash("the-current-token")
			}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				s := st.Sessions[0]
				expect(t, s.RevokedAt.Valid && s.RevokeReason.String == "token_reuse", "session not revoked for reuse: %+v", s)
			},
		},
		{
			name: "idle-expired session", body: body, wantErr: "ErrRefreshTokenExpired",
			setup: withSession(nil, func(s *db.UserSession) {
				s.ExpiresAt = pgtype.Timestamptz{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}
			}),
		},
		{
			name: "absolute-expired session", body: body, wantErr: "ErrRefreshTokenExpired",
			setup: withSession(nil, func(s *db.UserSession) {
				s.AbsoluteExpiresAt = pgtype.Timestamptz{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}
			}),
		},
		{name: "disabled account", body: body, wantErr: "ErrAccountDisabled", setup: withSession(func(u *db.User) { u.Status = "suspended" }, nil)},
		{
			name: "session of a deleted user", body: body, wantErr: "ErrSessionRevoked",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				st.AddSession(u, raw, nil)
				st.Users = nil
				return nil
			},
		},
		{
			name: "session revoked between lookup and rotate", body: body, wantErr: "ErrSessionRevoked",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				withSession(nil, nil)(t, st)
				st.FailOn["RotateUserSession"] = pgx.ErrNoRows
				return nil
			},
		},
		{
			name: "rotate fails", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				withSession(nil, nil)(t, st)
				st.FailOn["RotateUserSession"] = errBoom
				return nil
			},
		},
	})
}

func TestLogout(t *testing.T) {
	const (
		email = "user@example.com"
		raw   = "raw-refresh-token"
	)
	body := LogoutType{RefreshToken: raw}
	withSession := func(mod func(*db.UserSession)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			st.AddSession(st.AddUser(t, email, nil), raw, mod)
			return nil
		}
	}
	loggedOut := func(t *testing.T, _ *fakeStore, data json.RawMessage) {
		expect(t, strings.Contains(string(data), `"logged_out":true`), "unexpected data %s", data)
	}

	runCases(t, "/logout", []tc{
		{
			name: "revokes the session", body: body, setup: withSession(nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				loggedOut(t, st, data)
				s := st.Sessions[0]
				expect(t, s.RevokedAt.Valid && s.RevokeReason.String == "logout", "session not revoked: %+v", s)
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "unknown token still succeeds", body: body, check: loggedOut},
		{
			name: "already revoked session still succeeds", body: body,
			setup: withSession(func(s *db.UserSession) {
				s.RevokedAt = s.CreatedAt
				s.RevokeReason = pgtype.Text{String: "logout_all", Valid: true}
			}),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				loggedOut(t, st, data)
				expect(t, st.Sessions[0].RevokeReason.String == "logout_all", "revoke reason was overwritten")
			},
		},
		{
			name: "a rotated (stale) token cannot log the session out", body: body,
			setup: withSession(func(s *db.UserSession) {
				s.PreviousTokenHash = s.RefreshTokenHash
				s.RefreshTokenHash = tokenHash("the-current-token")
			}),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				loggedOut(t, st, data)
				expect(t, !st.Sessions[0].RevokedAt.Valid, "stale token revoked the session")
			},
		},
		{
			name: "revoke fails", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				withSession(nil)(t, st)
				st.FailOn["RevokeUserSession"] = errBoom
				return nil
			},
		},
	})
}

func TestChangePassword(t *testing.T) {
	const email = "user@example.com"
	body := ChangePasswordType{CurrentPassword: goodPassword, NewPassword: newPassword}
	// seed makes a user with one live session and returns a valid bearer header.
	seed := func(mod func(*db.User)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			u := st.AddUser(t, email, mod)
			st.AddSession(u, "old-session", nil)
			return st.Bearer(u)
		}
	}
	unchanged := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		u := st.User(email)
		expect(t, authkit.CheckPassword(u.PasswordHash.String, goodPassword) && u.TokenVersion == 0, "password or token_version changed")
		expect(t, !st.Sessions[0].RevokedAt.Valid, "sessions were revoked")
	}

	runCases(t, "/change-password", []tc{
		{
			name: "success rotates credentials, revokes old sessions, issues a new one", body: body, setup: seed(nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				u := st.User(email)
				expect(t, authkit.CheckPassword(u.PasswordHash.String, newPassword), "new password not stored")
				expect(t, u.TokenVersion == 1, "token_version = %d, want 1", u.TokenVersion)
				old := st.Sessions[0]
				expect(t, old.RevokedAt.Valid && old.RevokeReason.String == "password_change", "old session not revoked: %+v", old)

				a := decodeAuth(t, data)
				claims, err := authkit.ParseAccessToken(st.Clock, testJWTSecret, a.AccessToken)
				expect(t, err == nil && claims.TokenVersion == 1, "new access token must carry the bumped token_version")
				expect(t, len(st.Sessions) == 2 && !st.Sessions[1].RevokedAt.Valid, "no fresh session issued")
			},
		},
		{
			name: "success even if issuing the new session fails", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := seed(nil)(t, st)
				st.FailOn["CreateUserSession"] = errBoom
				return h
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, strings.Contains(string(data), `"password_changed":true`), "unexpected data %s", data)
				expect(t, authkit.CheckPassword(st.User(email).PasswordHash.String, newPassword), "password not changed")
			},
		},
		{name: "no authorization header", body: body, wantErr: "ErrUnauthorized"},
		{
			name: "authorization is not a bearer token", body: body, wantErr: "ErrUnauthorized",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				return map[string]string{"Authorization": "Basic abc"}
			},
		},
		{
			name: "garbage token", body: body, wantErr: "ErrInvalidToken",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				return map[string]string{"Authorization": "Bearer garbage"}
			},
		},
		{
			name: "token signed with another secret", body: body, wantErr: "ErrInvalidToken",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				tok, _ := authkit.IssueAccessToken(st.Clock, "other-secret", authkit.FormatUUID(u.ID.Bytes), 0)
				return map[string]string{"Authorization": "Bearer " + tok}
			},
		},
		{
			name: "token of a user that no longer exists", body: body, wantErr: "ErrInvalidToken",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := st.Bearer(st.AddUser(t, email, nil))
				st.Users = nil
				return h
			},
		},
		{
			name: "token invalidated by a token_version bump", body: body, wantErr: "ErrSessionRevoked",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				h := st.Bearer(u)
				st.Users[0].TokenVersion = 1
				return h
			},
		},
		{name: "disabled account", body: body, wantErr: "ErrAccountDisabled", setup: seed(func(u *db.User) { u.Status = "suspended" })},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput", setup: seed(nil)},
		{
			name: "wrong current password", wantErr: "ErrUnauthorized", setup: seed(nil), check: unchanged,
			body: ChangePasswordType{CurrentPassword: "Wr0ng!Password", NewPassword: newPassword},
		},
		{
			name: "account without a password", body: body, wantErr: "ErrUnauthorized",
			setup: seed(func(u *db.User) { u.PasswordHash = pgtype.Text{} }),
		},
		{
			name: "new password equals the current one", wantErr: "ErrInvalidInput", setup: seed(nil), check: unchanged,
			body: ChangePasswordType{CurrentPassword: goodPassword, NewPassword: goodPassword},
		},
		{
			name: "new password too weak", wantErr: "ErrInvalidInput", setup: seed(nil), check: unchanged,
			body: ChangePasswordType{CurrentPassword: goodPassword, NewPassword: "alllowercase1!"},
		},
		{
			name: "setting the password fails", body: body, wantErr: "ErrInternalError", check: unchanged,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := seed(nil)(t, st)
				st.FailOn["SetPassword"] = errBoom
				return h
			},
		},
		{
			name: "revoking sessions fails: password change rolls back", body: body, wantErr: "ErrInternalError", check: unchanged,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := seed(nil)(t, st)
				st.FailOn["RevokeAllUserSessions"] = errBoom
				return h
			},
		},
	})
}

func TestForgotPassword(t *testing.T) {
	const email = "user@example.com"
	body := ForgotPasswordType{Email: "User@Example.com"}
	sentReply := func(t *testing.T, _ *fakeStore, data json.RawMessage) {
		expect(t, strings.Contains(string(data), "if the account exists"), "reply must be the generic message, got %s", data)
	}
	silent := func(t *testing.T, st *fakeStore, data json.RawMessage) {
		sentReply(t, st, data)
		expect(t, len(st.Jobs) == 0, "nothing should be sent, got %d jobs", len(st.Jobs))
	}
	withUser := func(mod func(*db.User)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string { st.AddUser(t, email, mod); return nil }
	}

	runCases(t, "/forgot-password", []tc{
		{
			name: "success creates a reset otp and queues the reset email", body: body, setup: withUser(nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				sentReply(t, st, data)
				otps := st.OtpsFor(email, otpPurposePasswordReset)
				expect(t, len(otps) == 1 && !otps[0].ConsumedAt.Valid, "want one live reset otp, got %+v", otps)
				expect(t, len(st.Jobs) == 1 && st.Jobs[0].JobType == notification.JobSendPasswordResetEmail, "jobs: %+v", st.Jobs)

				var p notification.SendOTPEmailPayload
				_ = json.Unmarshal(st.Jobs[0].Payload, &p)
				expect(t, p.To == email && authkit.VerifyOTPCode(testOTPSecret, otpPurposePasswordReset, email, p.Code, otps[0].CodeHash),
					"emailed code does not match the stored hash")
			},
		},
		{
			name: "supersedes an earlier unused code", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddOTP(st.AddUser(t, email, nil), otpPurposePasswordReset, "123456", nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				otps := st.OtpsFor(email, otpPurposePasswordReset)
				expect(t, len(otps) == 2 && otps[0].ConsumedReason.String == "superseded" && !otps[1].ConsumedAt.Valid, "otps: %+v", otps)
			},
		},
		{
			name: "works for an unverified email too", body: body,
			setup: withUser(func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Jobs) == 1, "no reset email queued")
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "invalid email", body: ForgotPasswordType{Email: "x"}, wantErr: "ErrInvalidInput"},
		{name: "unknown email gets the same reply and no email", body: body, check: silent},
		{name: "disabled account gets the same reply and no email", body: body, check: silent, setup: withUser(func(u *db.User) { u.Status = "suspended" })},
		{
			name: "hourly cap is enforced silently", body: body, check: silent,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				for i := 0; i < authkit.OTPRateLimit; i++ {
					st.AddOTP(u, otpPurposePasswordReset, "123456", func(o *db.OtpCode) { o.CreatedAt = st.Ts(-10 * time.Minute) })
				}
				return nil
			},
		},
		{
			name: "minimum gap is enforced silently", body: body, check: silent,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddOTP(st.AddUser(t, email, nil), otpPurposePasswordReset, "123456", func(o *db.OtpCode) { o.CreatedAt = st.Ts(-5 * time.Second) })
				return nil
			},
		},
		{
			name: "enqueue fails: supersede rolls back", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddOTP(st.AddUser(t, email, nil), otpPurposePasswordReset, "123456", nil)
				st.FailOn["EnqueueJob"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				otps := st.OtpsFor(email, otpPurposePasswordReset)
				expect(t, len(otps) == 1 && !otps[0].ConsumedAt.Valid, "partial forgot-password survived: %+v", otps)
			},
		},
		{
			name: "lookup fails", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string { st.FailOn["GetUserByEmail"] = errBoom; return nil },
		},
	})
}

func TestResetPassword(t *testing.T) {
	const email = "user@example.com"
	body := func(code, pw string) ResetPasswordType {
		return ResetPasswordType{Email: email, Code: code, NewPassword: pw}
	}
	// seed makes a user with a live session and one reset OTP (code 123456).
	seed := func(userMod func(*db.User), otpMod func(*db.OtpCode)) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			u := st.AddUser(t, email, userMod)
			st.AddSession(u, "old-session", nil)
			st.AddOTP(u, otpPurposePasswordReset, "123456", otpMod)
			return nil
		}
	}
	passwordUnchanged := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		u := st.User(email)
		expect(t, authkit.CheckPassword(u.PasswordHash.String, goodPassword) && u.TokenVersion == 0, "password or token_version changed")
		expect(t, !st.Sessions[0].RevokedAt.Valid, "sessions were revoked")
	}

	runCases(t, "/reset-password", []tc{
		{
			name: "success sets the password, revokes sessions, consumes the code", body: body("123456", newPassword), setup: seed(nil, nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, strings.Contains(string(data), `"password_reset":true`), "unexpected data %s", data)
				u := st.User(email)
				expect(t, authkit.CheckPassword(u.PasswordHash.String, newPassword) && u.TokenVersion == 1, "password/token_version not updated")
				expect(t, st.Sessions[0].RevokedAt.Valid && st.Sessions[0].RevokeReason.String == "password_change", "session not revoked")
				o := st.OtpsFor(email, otpPurposePasswordReset)[0]
				expect(t, o.ConsumedAt.Valid && o.ConsumedReason.String == "verified", "otp not consumed: %+v", o)
			},
		},
		{
			name: "success also verifies a previously unverified email", body: body("123456", newPassword),
			setup: seed(func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} }, nil),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).EmailVerifiedAt.Valid, "email not marked verified")
			},
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "code of wrong length", body: body("123", newPassword), wantErr: "ErrInvalidInput"},
		{
			name: "weak new password is rejected before the code is spent", body: body("123456", "alllowercase1!"), wantErr: "ErrInvalidInput",
			setup: seed(nil, nil),
			check: func(t *testing.T, st *fakeStore, d json.RawMessage) {
				passwordUnchanged(t, st, d)
				expect(t, st.OtpsFor(email, otpPurposePasswordReset)[0].Attempts == 0, "attempt counted for a request that never checked the code")
			},
		},
		{name: "no reset code exists", body: body("123456", newPassword), wantErr: "ErrOTPInvalid"},
		{
			name: "wrong code counts an attempt, password untouched", body: body("000000", newPassword), wantErr: "ErrOTPInvalid", setup: seed(nil, nil),
			check: func(t *testing.T, st *fakeStore, d json.RawMessage) {
				passwordUnchanged(t, st, d)
				o := st.OtpsFor(email, otpPurposePasswordReset)[0]
				expect(t, o.Attempts == 1 && !o.ConsumedAt.Valid, "attempt must persist: %+v", o)
			},
		},
		{
			name: "wrong code on the last attempt burns the otp", body: body("000000", newPassword), wantErr: "ErrOTPInvalid",
			setup: seed(nil, func(o *db.OtpCode) { o.Attempts = 4 }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.OtpsFor(email, otpPurposePasswordReset)[0].ConsumedReason.String == "max_attempts", "otp not burned")
			},
		},
		{
			name: "attempt cap already reached", body: body("123456", newPassword), wantErr: "ErrOTPMaxAttempts",
			setup: seed(nil, func(o *db.OtpCode) { o.Attempts = 5 }), check: passwordUnchanged,
		},
		{
			name: "expired code", body: body("123456", newPassword), wantErr: "ErrOTPExpired", check: passwordUnchanged,
			setup: seed(nil, func(o *db.OtpCode) {
				o.ExpiresAt = pgtype.Timestamptz{Time: o.CreatedAt.Time.Add(time.Minute), Valid: true}
			}),
		},
		{
			name: "code can only be used once", body: body("123456", newPassword), wantErr: "ErrOTPInvalid", check: passwordUnchanged,
			setup: seed(nil, func(o *db.OtpCode) {
				o.ConsumedAt = o.CreatedAt
				o.ConsumedReason = pgtype.Text{String: "verified", Valid: true}
			}),
		},
		{
			name: "an email-verification code cannot reset a password", body: body("123456", newPassword), wantErr: "ErrOTPInvalid",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				st.AddSession(u, "old-session", nil)
				st.AddOTP(u, otpPurposeVerifyEmail, "123456", nil)
				return nil
			},
			check: passwordUnchanged,
		},
		{
			name: "setting the password fails: consume and attempt roll back", body: body("123456", newPassword), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				seed(nil, nil)(t, st)
				st.FailOn["SetPassword"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, d json.RawMessage) {
				passwordUnchanged(t, st, d)
				o := st.OtpsFor(email, otpPurposePasswordReset)[0]
				expect(t, o.Attempts == 0 && !o.ConsumedAt.Valid, "partial reset survived: %+v", o)
			},
		},
		{
			name: "revoking sessions fails: password change rolls back", body: body("123456", newPassword), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				seed(nil, nil)(t, st)
				st.FailOn["RevokeAllUserSessions"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, d json.RawMessage) {
				passwordUnchanged(t, st, d)
				expect(t, !st.OtpsFor(email, otpPurposePasswordReset)[0].ConsumedAt.Valid, "otp consumed by a failed reset")
			},
		},
		{
			name: "marking the email verified fails: whole reset rolls back", body: body("123456", newPassword), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				seed(nil, nil)(t, st)
				st.FailOn["SetEmailVerified"] = errBoom
				return nil
			},
			check: passwordUnchanged,
		},
	})
}

func TestGoogleLogin(t *testing.T) {
	const (
		email = "user@example.com"
		sub   = "google-sub-123"
	)
	body := GoogleLoginType{IDToken: "any-token"}
	verified := googleauth.Claims{Subject: sub, Email: email, EmailVerified: true, Name: "Gina Google"}
	// claims sets what the fake verifier will return.
	claims := func(c googleauth.Claims) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string { st.GoogleClaims = c; return nil }
	}
	isNew := func(t *testing.T, data json.RawMessage, want bool) {
		t.Helper()
		var r struct {
			IsNewUser bool `json:"is_new_user"`
		}
		_ = json.Unmarshal(data, &r)
		expect(t, r.IsNewUser == want, "is_new_user = %v, want %v", r.IsNewUser, want)
	}
	// link seeds an existing Google link for the given user.
	link := func(st *fakeStore, u db.User, s string) {
		st.Oauth = append(st.Oauth, db.OauthAccount{
			ID: st.NewID(), UserID: u.ID, Provider: providerGoogle, ProviderUserID: s, CreatedAt: st.Ts(-time.Hour),
		})
	}
	noAccountsChanged := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		expect(t, len(st.Oauth) == 0 || len(st.Sessions) == 0, "a rejected sign-in must not start a session")
		expect(t, len(st.Sessions) == 0, "session created: %d", len(st.Sessions))
	}

	runCases(t, "/google", []tc{
		{
			name: "new user is created verified and password-less", body: body, setup: claims(verified),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				u := st.User(email)
				expect(t, u.FullName == "Gina Google" && u.EmailVerifiedAt.Valid && !u.PasswordHash.Valid, "user = %+v", u)
				expect(t, len(st.Oauth) == 1 && st.Oauth[0].ProviderUserID == sub && st.Oauth[0].UserID == u.ID, "oauth link: %+v", st.Oauth)
				expect(t, len(st.Otps) == 0 && len(st.Jobs) == 0, "Google sign-up must not send a verification email")
				isNew(t, data, true)

				a := decodeAuth(t, data)
				expect(t, a.User.Email == email && a.AccessToken != "" && a.RefreshToken != "", "response: %+v", a)
				expect(t, len(st.Sessions) == 1 && bytes.Equal(st.Sessions[0].RefreshTokenHash, tokenHash(a.RefreshToken)), "session not stored")
				expect(t, st.User(email).LastLoginAt.Valid, "last_login_at not recorded")
			},
		},
		{
			name: "missing name falls back to the email's local part",
			body: body, setup: claims(googleauth.Claims{Subject: sub, Email: email, EmailVerified: true}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).FullName == "user", "full_name = %q", st.User(email).FullName)
			},
		},
		{
			name: "over-long name is clipped to the column limit", body: body,
			setup: claims(googleauth.Claims{Subject: sub, Email: email, EmailVerified: true, Name: strings.Repeat("é", 150)}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len([]rune(st.User(email).FullName)) == 100, "full_name has %d chars", len([]rune(st.User(email).FullName)))
			},
		},
		{
			name: "already-linked Google account just signs in", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				link(st, st.AddUser(t, email, func(u *db.User) { u.PasswordHash = pgtype.Text{} }), sub)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				isNew(t, data, false)
				expect(t, len(st.Users) == 1 && len(st.Oauth) == 1 && len(st.Sessions) == 1, "users=%d oauth=%d sessions=%d", len(st.Users), len(st.Oauth), len(st.Sessions))
				expect(t, st.Oauth[0].LastLoginAt.Time.After(st.Oauth[0].CreatedAt.Time), "link's last_login_at not touched")
			},
		},
		{
			name: "linked account is found by sub even if the Google email changed", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: "renamed@example.com", EmailVerified: true}
				link(st, st.AddUser(t, email, nil), sub)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				a := decodeAuth(t, data)
				expect(t, a.User.Email == email && len(st.Users) == 1, "signed in as %q (users=%d)", a.User.Email, len(st.Users))
			},
		},
		{
			name: "verified email matches a password account: linked, password kept", body: body, setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				st.AddUser(t, email, nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				isNew(t, data, false)
				u := st.User(email)
				expect(t, len(st.Users) == 1 && len(st.Oauth) == 1 && st.Oauth[0].UserID == u.ID, "not linked to the existing user")
				expect(t, authkit.CheckPassword(u.PasswordHash.String, goodPassword) && u.TokenVersion == 0, "a verified account's password must survive linking")
			},
		},
		{
			name: "pre-registered unverified account: attacker's password and sessions are wiped", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				u := st.AddUser(t, email, func(u *db.User) { u.EmailVerifiedAt = pgtype.Timestamptz{} })
				st.AddSession(u, "attacker-session", nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				u := st.User(email)
				expect(t, !u.PasswordHash.Valid, "the squatter's password survived")
				expect(t, u.EmailVerifiedAt.Valid && u.TokenVersion == 1, "verified=%v token_version=%d", u.EmailVerifiedAt.Valid, u.TokenVersion)
				expect(t, st.Sessions[0].RevokedAt.Valid, "the squatter's session survived")
				expect(t, len(st.Oauth) == 1, "not linked")
				isNew(t, data, false)
			},
		},
		{
			name: "linked account that is disabled", body: body, wantErr: "ErrAccountDisabled", check: noAccountsChanged,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				link(st, st.AddUser(t, email, func(u *db.User) { u.Status = "disabled" }), sub)
				return nil
			},
		},
		{
			name: "disabled account matched by email is not linked", body: body, wantErr: "ErrAccountDisabled",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				st.AddUser(t, email, func(u *db.User) { u.Status = "disabled" })
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Oauth) == 0 && len(st.Sessions) == 0, "disabled account got linked or a session")
			},
		},
		{
			name: "account already linked to a different Google account", body: body, wantErr: "ErrUnauthorized",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				link(st, st.AddUser(t, email, nil), "some-other-sub")
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Oauth) == 1 && st.Oauth[0].ProviderUserID == "some-other-sub", "existing link was altered")
			},
		},
		{
			name: "concurrent first sign-in: the retry links the winner's account", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				st.FailOn["RegisterUser"] = &pgconn.PgError{Code: "23505"} // lose the insert race once
				st.OnRollback = func() {
					delete(st.FailOn, "RegisterUser")
					st.OnRollback = nil
					st.AddUser(t, email, nil) // the other request committed this meanwhile
				}
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, len(st.Users) == 1 && len(st.Oauth) == 1 && len(st.Sessions) == 1, "users=%d oauth=%d sessions=%d", len(st.Users), len(st.Oauth), len(st.Sessions))
				isNew(t, data, false)
			},
		},
		{
			name: "Google says the email is not verified", body: body, wantErr: "ErrGoogleEmailUnverified",
			setup: claims(googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Users) == 0 && len(st.Oauth) == 0, "an unverified Google email created an account")
			},
		},
		{
			name: "rejected id token", body: body, wantErr: "ErrInvalidToken",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleErr = googleauth.ErrInvalidToken
				return nil
			},
		},
		{
			name: "Google keys unreachable is a server error, not a bad token", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string { st.GoogleErr = errBoom; return nil },
		},
		{
			name: "new user gets the Google avatar", body: body,
			setup: claims(googleauth.Claims{Subject: sub, Email: email, EmailVerified: true, Name: "Gina", Picture: "https://lh3.example/a.png"}),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, st.User(email).AvatarUrl.String == "https://lh3.example/a.png", "avatar not stored")
				expect(t, decodeAuth(t, data).User.AvatarURL == "https://lh3.example/a.png", "avatar missing from the response")
			},
		},
		{
			name: "returning user's avatar is refreshed", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: true, Picture: "https://lh3.example/new.png"}
				link(st, st.AddUser(t, email, func(u *db.User) { u.AvatarUrl = pgtype.Text{String: "https://lh3.example/old.png", Valid: true} }), sub)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				expect(t, st.User(email).AvatarUrl.String == "https://lh3.example/new.png", "avatar not refreshed")
				expect(t, decodeAuth(t, data).User.AvatarURL == "https://lh3.example/new.png", "new avatar missing from the response")
			},
		},
		{
			name: "no picture from Google leaves the avatar alone", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				link(st, st.AddUser(t, email, func(u *db.User) { u.AvatarUrl = pgtype.Text{String: "https://keep.example/a.png", Valid: true} }), sub)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).AvatarUrl.String == "https://keep.example/a.png", "avatar was cleared")
			},
		},
		{
			name: "unverified Google email + password account: asks for the password, links nothing", body: body, wantErr: "ErrLinkRequiresPassword",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}
				st.AddUser(t, email, nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Oauth) == 0 && len(st.Sessions) == 0, "linked or signed in without the password")
			},
		},
		{
			name: "unverified Google email + correct password: linked, account untouched",
			body: GoogleLoginType{IDToken: "any-token", Password: goodPassword},
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}
				st.AddUser(t, email, nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				isNew(t, data, false)
				u := st.User(email)
				expect(t, len(st.Oauth) == 1 && st.Oauth[0].UserID == u.ID && len(st.Sessions) == 1, "oauth=%d sessions=%d", len(st.Oauth), len(st.Sessions))
				expect(t, authkit.CheckPassword(u.PasswordHash.String, goodPassword) && u.TokenVersion == 0, "password flow must be left intact")
			},
		},
		{
			name: "unverified Google email + wrong password", wantErr: "ErrUnauthorized",
			body: GoogleLoginType{IDToken: "any-token", Password: "Wr0ng!Password"},
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}
				st.AddUser(t, email, nil)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Oauth) == 0 && len(st.Sessions) == 0, "linked with a wrong password")
			},
		},
		{
			name: "unverified Google email + an account with no password", body: body, wantErr: "ErrGoogleEmailUnverified",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}
				st.AddUser(t, email, func(u *db.User) { u.PasswordHash = pgtype.Text{} })
				return nil
			},
		},
		{
			name: "returning user is signed in even if Google now reports the email unverified", body: body,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = googleauth.Claims{Subject: sub, Email: email, EmailVerified: false}
				link(st, st.AddUser(t, email, nil), sub)
				return nil
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) { isNew(t, data, false) },
		},
		{name: "malformed json", body: "{", wantErr: "ErrInvalidInput"},
		{name: "missing id_token", body: GoogleLoginType{}, wantErr: "ErrInvalidInput"},
		{
			name: "link insert fails: new user rolled back", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				st.FailOn["CreateOAuthAccount"] = errBoom
				return nil
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Users) == 0, "user survived a failed transaction")
			},
		},
		{
			name: "session insert fails", body: body, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.GoogleClaims = verified
				st.FailOn["CreateUserSession"] = errBoom
				return nil
			},
		},
	})
}
