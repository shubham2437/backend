// Package testkit holds the in-memory db.Store and HTTP harness shared by
// the handler tests of the auth and business modules. It is a regular
// (non-_test) package on purpose: Go does not export _test.go code across
// packages, and both modules need the same fake. Only _test.go files import it.
//
// FakeStore's ExecTx snapshots state and restores it when the closure fails,
// so tests built on it also prove which writes are atomic. Methods the
// handlers never call are left to the embedded nil db.Querier and would panic
// if reached.
package testkit

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/auth/googleauth"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

func nullText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

const (
	TestJWTSecret = "test-jwt-secret"
	TestOTPSecret = "test-otp-secret"
	GoodPassword  = "Str0ng!Pass1"
	NewPassword   = "N3w!Passw0rd"
)

var errBoom = errors.New("boom")

// ---------------------------------------------------------------------------
// fake store
// ---------------------------------------------------------------------------

// FakeStore implements db.Store in memory. Methods the handlers never call
// are left to the embedded nil db.Querier and would panic if reached.
type FakeStore struct {
	db.Querier

	Clock    authkit.FixedClock
	Users    []db.User
	Otps     []db.OtpCode
	Sessions []db.UserSession
	Jobs     []db.EnqueueJobParams
	Oauth    []db.OauthAccount

	Businesses []db.Business
	Addresses  []db.BusinessAddress

	FailOn map[string]error // method name -> error to return
	NextID byte

	// What the fake Google verifier returns.
	GoogleClaims googleauth.Claims
	GoogleErr    error

	// Runs after a transaction rolls back: lets a test simulate another
	// request committing in the meantime (insert races).
	OnRollback func()
}

func NewFakeStore() *FakeStore {
	return &FakeStore{
		Clock:  authkit.FixedClock{T: time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)},
		FailOn: map[string]error{},
	}
}

func (f *FakeStore) NewID() pgtype.UUID {
	f.NextID++
	return pgtype.UUID{Bytes: [16]byte{15: f.NextID}, Valid: true}
}

func (f *FakeStore) Ts(d time.Duration) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: f.Clock.T.Add(d), Valid: true}
}

func (f *FakeStore) ExecTx(ctx context.Context, fn func(q db.Querier) error) error {
	users := append([]db.User(nil), f.Users...)
	otps := append([]db.OtpCode(nil), f.Otps...)
	sessions := append([]db.UserSession(nil), f.Sessions...)
	jobs := append([]db.EnqueueJobParams(nil), f.Jobs...)
	oauth := append([]db.OauthAccount(nil), f.Oauth...)
	businesses := append([]db.Business(nil), f.Businesses...)
	addresses := append([]db.BusinessAddress(nil), f.Addresses...)
	if err := fn(f); err != nil {
		f.Users, f.Otps, f.Sessions, f.Jobs, f.Oauth = users, otps, sessions, jobs, oauth
		f.Businesses, f.Addresses = businesses, addresses
		if f.OnRollback != nil {
			f.OnRollback()
		}
		return err
	}
	return nil
}

func (f *FakeStore) ExecTxWith(ctx context.Context, _ pgx.TxOptions, fn func(q db.Querier) error) error {
	return f.ExecTx(ctx, fn)
}

func (f *FakeStore) UserIdx(match func(db.User) bool) int {
	for i, u := range f.Users {
		if match(u) {
			return i
		}
	}
	return -1
}

func (f *FakeStore) OtpIdx(id pgtype.UUID) int {
	for i, o := range f.Otps {
		if o.ID == id {
			return i
		}
	}
	return -1
}

func (f *FakeStore) RegisterUser(_ context.Context, a db.RegisterUserParams) (db.User, error) {
	if err := f.FailOn["RegisterUser"]; err != nil {
		return db.User{}, err
	}
	if f.UserIdx(func(u db.User) bool { return u.Email == a.Email }) >= 0 {
		return db.User{}, &pgconn.PgError{Code: "23505"}
	}
	u := db.User{
		ID: f.NewID(), FullName: a.FullName, Email: a.Email, PasswordHash: a.PasswordHash,
		Status: "active", AccountType: "buyer", CreatedAt: f.Ts(0),
	}
	f.Users = append(f.Users, u)
	return u, nil
}

func (f *FakeStore) SetUserAvatar(_ context.Context, a db.SetUserAvatarParams) error {
	if i := f.UserIdx(func(u db.User) bool { return u.ID == a.ID }); i >= 0 {
		f.Users[i].AvatarUrl = a.AvatarUrl
	}
	return nil
}

func (f *FakeStore) GetOAuthAccount(_ context.Context, a db.GetOAuthAccountParams) (db.OauthAccount, error) {
	for _, o := range f.Oauth {
		if o.Provider == a.Provider && o.ProviderUserID == a.ProviderUserID &&
			f.UserIdx(func(u db.User) bool { return u.ID == o.UserID }) >= 0 {
			return o, nil
		}
	}
	return db.OauthAccount{}, pgx.ErrNoRows
}

func (f *FakeStore) CreateOAuthAccount(_ context.Context, a db.CreateOAuthAccountParams) (db.OauthAccount, error) {
	if err := f.FailOn["CreateOAuthAccount"]; err != nil {
		return db.OauthAccount{}, err
	}
	for i, o := range f.Oauth {
		if o.Provider == a.Provider && o.ProviderUserID == a.ProviderUserID { // upsert: takes over the identity
			f.Oauth[i].UserID, f.Oauth[i].Email, f.Oauth[i].LastLoginAt = a.UserID, a.Email, f.Ts(0)
			return f.Oauth[i], nil
		}
		if o.Provider == a.Provider && o.UserID == a.UserID { // UNIQUE (user_id, provider)
			return db.OauthAccount{}, &pgconn.PgError{Code: "23505"}
		}
	}
	o := db.OauthAccount{
		ID: f.NewID(), UserID: a.UserID, Provider: a.Provider, ProviderUserID: a.ProviderUserID,
		Email: a.Email, CreatedAt: f.Ts(0), LastLoginAt: f.Ts(0),
	}
	f.Oauth = append(f.Oauth, o)
	return o, nil
}

func (f *FakeStore) TouchOAuthAccount(_ context.Context, id pgtype.UUID) error {
	for i, o := range f.Oauth {
		if o.ID == id {
			f.Oauth[i].LastLoginAt = f.Ts(time.Minute) // distinguishable from creation time
		}
	}
	return nil
}

func (f *FakeStore) GetUserByEmail(_ context.Context, email string) (db.User, error) {
	if err := f.FailOn["GetUserByEmail"]; err != nil {
		return db.User{}, err
	}
	if i := f.UserIdx(func(u db.User) bool { return u.Email == email }); i >= 0 {
		return f.Users[i], nil
	}
	return db.User{}, pgx.ErrNoRows
}

func (f *FakeStore) GetUserByID(_ context.Context, id pgtype.UUID) (db.User, error) {
	if err := f.FailOn["GetUserByID"]; err != nil {
		return db.User{}, err
	}
	if i := f.UserIdx(func(u db.User) bool { return u.ID == id }); i >= 0 {
		return f.Users[i], nil
	}
	return db.User{}, pgx.ErrNoRows
}

func (f *FakeStore) UpdatePasswordHash(_ context.Context, a db.UpdatePasswordHashParams) error {
	if i := f.UserIdx(func(u db.User) bool { return u.ID == a.ID }); i >= 0 {
		f.Users[i].PasswordHash = a.PasswordHash
	}
	return nil
}

func (f *FakeStore) SetPassword(_ context.Context, a db.SetPasswordParams) error {
	if err := f.FailOn["SetPassword"]; err != nil {
		return err
	}
	if i := f.UserIdx(func(u db.User) bool { return u.ID == a.ID }); i >= 0 {
		f.Users[i].PasswordHash = a.PasswordHash
		f.Users[i].TokenVersion++
	}
	return nil
}

func (f *FakeStore) SetEmailVerified(_ context.Context, id pgtype.UUID) error {
	if err := f.FailOn["SetEmailVerified"]; err != nil {
		return err
	}
	if i := f.UserIdx(func(u db.User) bool { return u.ID == id }); i >= 0 {
		f.Users[i].EmailVerifiedAt = f.Ts(0)
	}
	return nil
}

func (f *FakeStore) RecordLoginSuccess(_ context.Context, id pgtype.UUID) error {
	if i := f.UserIdx(func(u db.User) bool { return u.ID == id }); i >= 0 {
		f.Users[i].LastLoginAt = f.Ts(0)
	}
	return nil
}

func (f *FakeStore) CreateOTPCode(_ context.Context, a db.CreateOTPCodeParams) (db.OtpCode, error) {
	if err := f.FailOn["CreateOTPCode"]; err != nil {
		return db.OtpCode{}, err
	}
	o := db.OtpCode{
		ID: f.NewID(), UserID: a.UserID, Channel: a.Channel, Destination: a.Destination,
		Purpose: a.Purpose, CodeHash: a.CodeHash, MaxAttempts: 5, ExpiresAt: a.ExpiresAt, CreatedAt: f.Ts(0),
	}
	f.Otps = append(f.Otps, o)
	return o, nil
}

func (f *FakeStore) GetLatestOTPCode(_ context.Context, a db.GetLatestOTPCodeParams) (db.OtpCode, error) {
	if err := f.FailOn["GetLatestOTPCode"]; err != nil {
		return db.OtpCode{}, err
	}
	for i := len(f.Otps) - 1; i >= 0; i-- {
		if o := f.Otps[i]; o.Destination == a.Destination && o.Purpose == a.Purpose {
			return o, nil
		}
	}
	return db.OtpCode{}, pgx.ErrNoRows
}

func (f *FakeStore) CountRecentOTPCodes(_ context.Context, a db.CountRecentOTPCodesParams) (int64, error) {
	var n int64
	for _, o := range f.Otps {
		if o.Destination == a.Destination && o.Purpose == a.Purpose && o.CreatedAt.Time.After(a.CreatedAt.Time) {
			n++
		}
	}
	return n, nil
}

func (f *FakeStore) IncrementOTPAttempts(_ context.Context, id pgtype.UUID) (db.OtpCode, error) {
	if err := f.FailOn["IncrementOTPAttempts"]; err != nil {
		return db.OtpCode{}, err
	}
	i := f.OtpIdx(id)
	if i < 0 {
		return db.OtpCode{}, pgx.ErrNoRows
	}
	f.Otps[i].Attempts++
	return f.Otps[i], nil
}

func (f *FakeStore) ConsumeOTPCode(_ context.Context, a db.ConsumeOTPCodeParams) error {
	if err := f.FailOn["ConsumeOTPCode"]; err != nil {
		return err
	}
	if i := f.OtpIdx(a.ID); i >= 0 {
		f.Otps[i].ConsumedAt = f.Ts(0)
		f.Otps[i].ConsumedReason = a.ConsumedReason
	}
	return nil
}

func (f *FakeStore) EnqueueJob(_ context.Context, a db.EnqueueJobParams) (db.Job, error) {
	if err := f.FailOn["EnqueueJob"]; err != nil {
		return db.Job{}, err
	}
	f.Jobs = append(f.Jobs, a)
	return db.Job{}, nil
}

func (f *FakeStore) CreateUserSession(_ context.Context, a db.CreateUserSessionParams) (db.UserSession, error) {
	if err := f.FailOn["CreateUserSession"]; err != nil {
		return db.UserSession{}, err
	}
	s := db.UserSession{
		ID: f.NewID(), UserID: a.UserID, RefreshTokenHash: a.RefreshTokenHash,
		ExpiresAt: a.ExpiresAt, AbsoluteExpiresAt: a.AbsoluteExpiresAt, CreatedAt: f.Ts(0),
	}
	f.Sessions = append(f.Sessions, s)
	return s, nil
}

func (f *FakeStore) GetUserSessionByHash(_ context.Context, h []byte) (db.UserSession, error) {
	for _, s := range f.Sessions {
		if bytes.Equal(s.RefreshTokenHash, h) || (s.PreviousTokenHash != nil && bytes.Equal(s.PreviousTokenHash, h)) {
			return s, nil
		}
	}
	return db.UserSession{}, pgx.ErrNoRows
}

func (f *FakeStore) RotateUserSession(_ context.Context, a db.RotateUserSessionParams) (db.UserSession, error) {
	if err := f.FailOn["RotateUserSession"]; err != nil {
		return db.UserSession{}, err
	}
	for i, s := range f.Sessions {
		if s.ID == a.ID && !s.RevokedAt.Valid {
			f.Sessions[i].PreviousTokenHash = s.RefreshTokenHash
			f.Sessions[i].RefreshTokenHash = a.RefreshTokenHash
			f.Sessions[i].ExpiresAt = a.ExpiresAt
			return f.Sessions[i], nil
		}
	}
	return db.UserSession{}, pgx.ErrNoRows
}

func (f *FakeStore) RevokeUserSession(_ context.Context, a db.RevokeUserSessionParams) error {
	if err := f.FailOn["RevokeUserSession"]; err != nil {
		return err
	}
	for i, s := range f.Sessions {
		if s.ID == a.ID && !s.RevokedAt.Valid {
			f.Sessions[i].RevokedAt = f.Ts(0)
			f.Sessions[i].RevokeReason = a.RevokeReason
		}
	}
	return nil
}

func (f *FakeStore) RevokeAllUserSessions(_ context.Context, a db.RevokeAllUserSessionsParams) error {
	if err := f.FailOn["RevokeAllUserSessions"]; err != nil {
		return err
	}
	for i, s := range f.Sessions {
		if s.UserID == a.UserID && !s.RevokedAt.Valid {
			f.Sessions[i].RevokedAt = f.Ts(0)
			f.Sessions[i].RevokeReason = a.RevokeReason
		}
	}
	return nil
}

// FakeVerifier returns whatever the test put on the store.
type FakeVerifier struct{ St *FakeStore }

func (v FakeVerifier) Verify(_ context.Context, _ string) (googleauth.Claims, error) {
	return v.St.GoogleClaims, v.St.GoogleErr
}

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

var (
	hashOnce   sync.Once
	cachedHash string
)

// goodPasswordHash hashes GoodPassword once; bcrypt at cost 12 is slow.
func goodPasswordHash(t *testing.T) string {
	t.Helper()
	hashOnce.Do(func() { cachedHash, _ = authkit.HashPassword(GoodPassword) })
	if cachedHash == "" {
		t.Fatal("could not hash fixture password")
	}
	return cachedHash
}

// addUser seeds an active, email-verified user with GoodPassword.
func (f *FakeStore) AddUser(t *testing.T, email string, mod func(*db.User)) db.User {
	t.Helper()
	u := db.User{
		ID: f.NewID(), FullName: "Test User", Email: email,
		PasswordHash:    pgtype.Text{String: goodPasswordHash(t), Valid: true},
		EmailVerifiedAt: f.Ts(-24 * time.Hour), Status: "active", AccountType: "buyer",
	}
	if mod != nil {
		mod(&u)
	}
	f.Users = append(f.Users, u)
	return u
}

// addOTP seeds a live, unconsumed OTP created 2 minutes ago.
func (f *FakeStore) AddOTP(u db.User, purpose, code string, mod func(*db.OtpCode)) db.OtpCode {
	o := db.OtpCode{
		ID: f.NewID(), UserID: u.ID, Channel: "email", Destination: u.Email, Purpose: purpose,
		CodeHash:    authkit.HashOTPCode(TestOTPSecret, purpose, u.Email, code),
		MaxAttempts: 5, ExpiresAt: f.Ts(3 * time.Minute), CreatedAt: f.Ts(-2 * time.Minute),
	}
	if mod != nil {
		mod(&o)
	}
	f.Otps = append(f.Otps, o)
	return o
}

func TokenHash(raw string) []byte {
	b, _ := hex.DecodeString(authkit.HashRefreshToken(raw))
	return b
}

// addSession seeds a live session whose current refresh token is raw.
func (f *FakeStore) AddSession(u db.User, raw string, mod func(*db.UserSession)) db.UserSession {
	s := db.UserSession{
		ID: f.NewID(), UserID: u.ID, RefreshTokenHash: TokenHash(raw),
		ExpiresAt: f.Ts(10 * 24 * time.Hour), AbsoluteExpiresAt: f.Ts(80 * 24 * time.Hour),
		CreatedAt: f.Ts(-time.Hour),
	}
	if mod != nil {
		mod(&s)
	}
	f.Sessions = append(f.Sessions, s)
	return s
}

func (f *FakeStore) User(email string) db.User {
	if i := f.UserIdx(func(u db.User) bool { return u.Email == email }); i >= 0 {
		return f.Users[i]
	}
	return db.User{}
}

func (f *FakeStore) OtpsFor(email, purpose string) []db.OtpCode {
	var out []db.OtpCode
	for _, o := range f.Otps {
		if o.Destination == email && o.Purpose == purpose {
			out = append(out, o)
		}
	}
	return out
}

func (f *FakeStore) Bearer(u db.User) map[string]string {
	tok, _ := authkit.IssueAccessToken(f.Clock, TestJWTSecret, authkit.FormatUUID(u.ID.Bytes), u.TokenVersion)
	return map[string]string{"Authorization": "Bearer " + tok}
}

func UniqueViolation(constraint string) error {
	return &pgconn.PgError{Code: "23505", ConstraintName: constraint}
}

func (f *FakeStore) PhoneTaken(phone string, except pgtype.UUID) bool {
	return phone != "" && f.UserIdx(func(u db.User) bool { return u.Phone.String == phone && u.ID != except }) >= 0
}

func (f *FakeStore) UpdateUserContact(_ context.Context, a db.UpdateUserContactParams) (db.User, error) {
	if err := f.FailOn["UpdateUserContact"]; err != nil {
		return db.User{}, err
	}
	if f.PhoneTaken(a.Phone.String, a.ID) {
		return db.User{}, UniqueViolation("users_phone_unique_idx")
	}
	i := f.UserIdx(func(u db.User) bool { return u.ID == a.ID })
	if i < 0 {
		return db.User{}, pgx.ErrNoRows
	}
	if f.Users[i].Phone.String != a.Phone.String {
		f.Users[i].PhoneVerifiedAt = pgtype.Timestamptz{}
	}
	f.Users[i].FullName, f.Users[i].Phone = a.FullName, a.Phone
	return f.Users[i], nil
}

func (f *FakeStore) BizIdx(match func(db.Business) bool) int {
	for i, b := range f.Businesses {
		if match(b) {
			return i
		}
	}
	return -1
}

func (f *FakeStore) GetBusinessByOwner(_ context.Context, owner pgtype.UUID) (db.Business, error) {
	if err := f.FailOn["GetBusinessByOwner"]; err != nil {
		return db.Business{}, err
	}
	if i := f.BizIdx(func(b db.Business) bool { return b.OwnerID == owner }); i >= 0 {
		return f.Businesses[i], nil
	}
	return db.Business{}, pgx.ErrNoRows
}

func (f *FakeStore) CreateBusiness(_ context.Context, a db.CreateBusinessParams) (db.Business, error) {
	if err := f.FailOn["CreateBusiness"]; err != nil {
		return db.Business{}, err
	}
	if f.BizIdx(func(b db.Business) bool { return b.OwnerID == a.OwnerID }) >= 0 {
		return db.Business{}, UniqueViolation("businesses_one_per_owner_idx")
	}
	if a.Gstin.Valid && f.BizIdx(func(b db.Business) bool { return b.Gstin.String == a.Gstin.String }) >= 0 {
		return db.Business{}, UniqueViolation("businesses_gstin_unique_idx")
	}
	b := db.Business{
		ID: f.NewID(), OwnerID: a.OwnerID, BusinessType: a.BusinessType, LegalName: a.LegalName,
		DisplayName: a.DisplayName, Gstin: a.Gstin, Pan: a.Pan, BusinessPhone: a.BusinessPhone,
		VerificationStatus: "pending", Status: "active", CreatedAt: f.Ts(0),
	}
	f.Businesses = append(f.Businesses, b)
	return b, nil
}

func (f *FakeStore) UpdateBusiness(_ context.Context, a db.UpdateBusinessParams) (db.Business, error) {
	if err := f.FailOn["UpdateBusiness"]; err != nil {
		return db.Business{}, err
	}
	i := f.BizIdx(func(b db.Business) bool { return b.ID == a.ID })
	if i < 0 {
		return db.Business{}, pgx.ErrNoRows
	}
	if a.Gstin.Valid && f.BizIdx(func(b db.Business) bool { return b.ID != a.ID && b.Gstin.String == a.Gstin.String }) >= 0 {
		return db.Business{}, UniqueViolation("businesses_gstin_unique_idx")
	}
	b := &f.Businesses[i]
	if b.Gstin.String != a.Gstin.String { // a new GSTIN voids an earlier verification
		b.VerificationStatus, b.VerifiedAt = "pending", pgtype.Timestamptz{}
	}
	b.LegalName, b.DisplayName, b.Gstin, b.Pan, b.BusinessPhone = a.LegalName, a.DisplayName, a.Gstin, a.Pan, a.BusinessPhone
	return *b, nil
}

func (f *FakeStore) CreatePrimaryBusinessAddress(_ context.Context, a db.CreatePrimaryBusinessAddressParams) (db.BusinessAddress, error) {
	if err := f.FailOn["CreatePrimaryBusinessAddress"]; err != nil {
		return db.BusinessAddress{}, err
	}
	addr := db.BusinessAddress{
		ID: f.NewID(), BusinessID: a.BusinessID, AddressType: a.AddressType, Line1: a.Line1, Line2: a.Line2,
		Landmark: a.Landmark, City: a.City, State: a.State, Pincode: a.Pincode, CountryCode: "IN", IsPrimary: true,
	}
	f.Addresses = append(f.Addresses, addr)
	return addr, nil
}

func (f *FakeStore) GetPrimaryBusinessAddress(_ context.Context, biz pgtype.UUID) (db.BusinessAddress, error) {
	for _, a := range f.Addresses {
		if a.BusinessID == biz && a.IsPrimary {
			return a, nil
		}
	}
	return db.BusinessAddress{}, pgx.ErrNoRows
}

func (f *FakeStore) UpdatePrimaryBusinessAddress(_ context.Context, a db.UpdatePrimaryBusinessAddressParams) (db.BusinessAddress, error) {
	if err := f.FailOn["UpdatePrimaryBusinessAddress"]; err != nil {
		return db.BusinessAddress{}, err
	}
	for i, x := range f.Addresses {
		if x.BusinessID == a.BusinessID && x.IsPrimary {
			f.Addresses[i].Line1, f.Addresses[i].Line2, f.Addresses[i].Landmark = a.Line1, a.Line2, a.Landmark
			f.Addresses[i].City, f.Addresses[i].State, f.Addresses[i].Pincode = a.City, a.State, a.Pincode
			return f.Addresses[i], nil
		}
	}
	return db.BusinessAddress{}, pgx.ErrNoRows
}

// registered seeds a user who already has a business (+ primary address).
func (f *FakeStore) AddBusiness(t *testing.T, u db.User, role, gstin string, mod func(*db.Business)) db.Business {
	t.Helper()
	b := db.Business{
		ID: f.NewID(), OwnerID: u.ID, BusinessType: role, LegalName: "Old Name", DisplayName: "Old Name",
		BusinessPhone: nullText("+919000000000"), VerificationStatus: "pending", Status: "active",
	}
	if gstin != "" {
		b.Gstin, b.Pan = nullText(gstin), nullText(gstin[2:12])
	}
	if mod != nil {
		mod(&b)
	}
	f.Businesses = append(f.Businesses, b)
	f.Addresses = append(f.Addresses, db.BusinessAddress{
		ID: f.NewID(), BusinessID: b.ID, AddressType: "office", Line1: "Old Street 1", City: "Delhi",
		State: "Delhi", Pincode: "110001", CountryCode: "IN", IsPrimary: true,
	})
	return b
}
