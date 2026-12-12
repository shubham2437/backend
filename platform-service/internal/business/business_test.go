package business

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

const (
	validGSTIN  = "22AAAAA0000A1Z5" // PAN AAAAA0000A
	validGSTIN2 = "29BBBBB1111B1Z6"
)

func goodAddress() AddressType {
	return AddressType{Line1: "12 MG Road", Landmark: "Near bus stand", City: "Pune", State: "Maharashtra", Pincode: "411001"}
}

func sellerReq() RegisterBusinessType {
	return RegisterBusinessType{Role: "seller", BusinessDetails: BusinessDetails{
		BusinessName: "ABC Distributors", GSTIN: validGSTIN, Phone: "98765 43210", Address: goodAddress(),
	}}
}

func buyerReq() RegisterBusinessType {
	return RegisterBusinessType{Role: "buyer", BusinessDetails: BusinessDetails{
		BusinessName: "Gupta General Store", OwnerName: "Ramesh Gupta", Phone: "9123456780", Address: goodAddress(),
	}}
}

// with returns r after applying mod (so cases can tweak one field).
func with(r RegisterBusinessType, mod func(*RegisterBusinessType)) RegisterBusinessType {
	mod(&r)
	return r
}

// signedIn seeds a user and returns their bearer header.
func signedIn(email string, mod func(*db.User)) func(*testing.T, *fakeStore) map[string]string {
	return func(t *testing.T, st *fakeStore) map[string]string { return st.Bearer(st.AddUser(t, email, mod)) }
}

func decodeMe(t *testing.T, data json.RawMessage) MeResponse {
	t.Helper()
	var m MeResponse
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode me: %v (%s)", err, data)
	}
	return m
}

// ---------------------------------------------------------------------------
// tests
// ---------------------------------------------------------------------------

func TestRegisterBusiness(t *testing.T) {
	const email = "owner@example.com"
	user := signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })

	untouched := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		t.Helper()
		expect(t, len(st.Businesses) == 0 && len(st.Addresses) == 0, "nothing should be created: %d businesses, %d addresses", len(st.Businesses), len(st.Addresses))
		u := st.User(email)
		expect(t, !u.Phone.Valid && u.FullName == "Account Holder", "the user was modified: %+v", u)
	}

	runCases(t, "/business", []tc{
		{
			name: "seller: business, address and phone saved; PAN derived", body: sellerReq(), setup: user, status: http.StatusCreated,
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				u := st.User(email)
				expect(t, len(st.Businesses) == 1 && len(st.Addresses) == 1, "want 1 business + 1 address")
				b := st.Businesses[0]
				expect(t, b.OwnerID == u.ID && b.BusinessType == "seller" && b.DisplayName == "ABC Distributors" && b.LegalName == "ABC Distributors", "business: %+v", b)
				expect(t, b.Gstin.String == validGSTIN && b.Pan.String == "AAAAA0000A", "gstin/pan: %q/%q", b.Gstin.String, b.Pan.String)
				expect(t, b.VerificationStatus == "pending", "new businesses start unverified")
				expect(t, b.BusinessPhone.String == "+919876543210" && u.Phone.String == "+919876543210", "phone must be on business and user as E.164")
				expect(t, !u.PhoneVerifiedAt.Valid, "a typed-in number is not verified")
				expect(t, u.FullName == "Account Holder", "a seller keeps the account name")
				a := st.Addresses[0]
				expect(t, a.IsPrimary && a.AddressType == "office" && a.City == "Pune" && a.Pincode == "411001" && a.Landmark.String == "Near bus stand", "address: %+v", a)

				m := decodeMe(t, data)
				expect(t, m.Business != nil && m.Business.Role == "seller" && m.Business.Address.City == "Pune", "response: %+v", m)
				expect(t, m.User.Phone == "+919876543210" && !m.User.PhoneVerified, "user in response: %+v", m.User)
			},
		},
		{
			name: "buyer: no GSTIN needed, owner name becomes the account name, shop address", body: buyerReq(), setup: user, status: http.StatusCreated,
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				u := st.User(email)
				b := st.Businesses[0]
				expect(t, b.BusinessType == "buyer" && !b.Gstin.Valid && !b.Pan.Valid, "business: %+v", b)
				expect(t, u.FullName == "Ramesh Gupta" && u.Phone.String == "+919123456780", "user: %+v", u)
				expect(t, st.Addresses[0].AddressType == "shop", "retail addresses are 'shop', got %q", st.Addresses[0].AddressType)
				expect(t, decodeMe(t, data).User.FullName == "Ramesh Gupta", "response has the new name")
			},
		},
		{
			name: "GSTIN is accepted in lower case and spaces", status: http.StatusCreated, setup: user,
			body: with(sellerReq(), func(r *RegisterBusinessType) { r.GSTIN = "  22aaaaa0000a1z5 " }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.Businesses[0].Gstin.String == validGSTIN, "gstin = %q", st.Businesses[0].Gstin.String)
			},
		},
		{
			name: "international +E.164 number is kept", status: http.StatusCreated, setup: user,
			body: with(buyerReq(), func(r *RegisterBusinessType) { r.Phone = "+14155552671" }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).Phone.String == "+14155552671", "phone = %q", st.User(email).Phone.String)
			},
		},
		{name: "no authorization", body: sellerReq(), wantErr: "ErrUnauthorized"},
		{name: "malformed json", body: "{", setup: user, wantErr: "ErrInvalidInput", check: untouched},
		{name: "old role names are rejected", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Role = "wholesaler" })},
		{name: "missing role", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Role = "" })},
		{name: "business name too short", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.BusinessName = "A" })},
		{name: "seller without GSTIN", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(sellerReq(), func(r *RegisterBusinessType) { r.GSTIN = "" })},
		{name: "malformed GSTIN", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(sellerReq(), func(r *RegisterBusinessType) { r.GSTIN = "22AAAAA0000A1Z" })},
		{name: "buyer with a malformed GSTIN", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.GSTIN = "not-a-gstin" })},
		{name: "missing phone", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Phone = "" })},
		{name: "phone that is not a mobile number", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Phone = "12345" })},
		{name: "indian number starting below 6", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Phone = "5123456789" })},
		{name: "missing address line", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Address.Line1 = "" })},
		{name: "missing city", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Address.City = "" })},
		{name: "missing state", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Address.State = "" })},
		{name: "pincode with 5 digits", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Address.Pincode = "41100" })},
		{name: "pincode starting with 0", setup: user, wantErr: "ErrInvalidInput", check: untouched, body: with(buyerReq(), func(r *RegisterBusinessType) { r.Address.Pincode = "011001" })},
		{
			name: "one business per account: a second registration is refused and changes nothing", wantErr: "ErrBusinessAlreadyExists",
			body: with(buyerReq(), func(r *RegisterBusinessType) { r.Phone = "9000000001" }),
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				st.AddBusiness(t, u, "seller", validGSTIN, nil)
				return st.Bearer(u)
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Businesses) == 1 && st.Businesses[0].BusinessType == "seller", "the original business must be untouched")
				expect(t, !st.User(email).Phone.Valid, "the user's phone must not change on a refused registration")
			},
		},
		{
			name: "mobile number already on another account", body: sellerReq(), wantErr: "ErrPhoneInUse",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddUser(t, "someone@example.com", func(u *db.User) { u.Phone = nullText("+919876543210") })
				return signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })(t, st)
			},
			check: untouched,
		},
		{
			name: "re-using your own mobile number is fine", body: sellerReq(), status: http.StatusCreated,
			setup: signedIn(email, func(u *db.User) {
				u.Phone = nullText("+919876543210")
				u.PhoneVerifiedAt = pgtype.Timestamptz{Time: u.EmailVerifiedAt.Time, Valid: true}
			}),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).PhoneVerifiedAt.Valid, "an unchanged number keeps its verified status")
			},
		},
		{
			name: "GSTIN already registered by another business: the phone update rolls back", body: sellerReq(), wantErr: "ErrGSTINInUse",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				other := st.AddUser(t, "other@example.com", nil)
				st.AddBusiness(t, other, "seller", validGSTIN, nil)
				return signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })(t, st)
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Businesses) == 1, "only the other business should exist")
				expect(t, !st.User(email).Phone.Valid, "the phone was saved even though the business failed")
			},
		},
		{
			name: "address insert fails: business and phone roll back", body: sellerReq(), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })(t, st)
				st.FailOn["CreatePrimaryBusinessAddress"] = errBoom
				return h
			},
			check: untouched,
		},
		{
			name: "business insert fails: phone rolls back", body: sellerReq(), wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })(t, st)
				st.FailOn["CreateBusiness"] = errBoom
				return h
			},
			check: untouched,
		},
		{
			name: "lost the race for the one-business-per-owner index", body: sellerReq(), wantErr: "ErrBusinessAlreadyExists",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := signedIn(email, func(u *db.User) { u.FullName = "Account Holder" })(t, st)
				st.FailOn["CreateBusiness"] = uniqueViolation("businesses_one_per_owner_idx")
				return h
			},
			check: untouched,
		},
	})
}

func TestGetMe(t *testing.T) {
	const email = "owner@example.com"
	runCases(t, "/me", []tc{
		{
			name: "no business yet: business is null", method: http.MethodGet, setup: signedIn(email, nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				m := decodeMe(t, data)
				expect(t, m.User.Email == email && m.Business == nil, "me = %+v", m)
				expect(t, strings.Contains(string(data), `"business":null`), "business must be an explicit null, got %s", data)
			},
		},
		{
			name: "returns the business with its address and phone", method: http.MethodGet,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, func(u *db.User) { u.Phone = nullText("+919000000000") })
				st.AddBusiness(t, u, "buyer", "", nil)
				return st.Bearer(u)
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				m := decodeMe(t, data)
				expect(t, m.Business != nil && m.Business.Role == "buyer" && m.Business.Address != nil && m.Business.Address.City == "Delhi", "me = %+v", m)
				expect(t, m.User.Phone == "+919000000000", "phone = %q", m.User.Phone)
			},
		},
		{name: "no authorization", method: http.MethodGet, wantErr: "ErrUnauthorized"},
		{
			name: "lookup fails", method: http.MethodGet, wantErr: "ErrInternalError",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := signedIn(email, nil)(t, st)
				st.FailOn["GetBusinessByOwner"] = errBoom
				return h
			},
		},
	})
}

func TestGetBusiness(t *testing.T) {
	const email = "owner@example.com"
	runCases(t, "/business", []tc{
		{
			name: "returns the business", method: http.MethodGet,
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				u := st.AddUser(t, email, nil)
				st.AddBusiness(t, u, "seller", validGSTIN, nil)
				return st.Bearer(u)
			},
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				var b BusinessResponse
				_ = json.Unmarshal(data, &b)
				expect(t, b.Role == "seller" && b.GSTIN == validGSTIN && b.VerificationStatus == "pending" && b.Address != nil, "business = %+v", b)
			},
		},
		{name: "none registered: 404", method: http.MethodGet, setup: signedIn(email, nil), wantErr: "ErrNotFound"},
		{name: "no authorization", method: http.MethodGet, wantErr: "ErrUnauthorized"},
		{
			name: "one user cannot read another's business", method: http.MethodGet, wantErr: "ErrNotFound",
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				other := st.AddUser(t, "other@example.com", nil)
				st.AddBusiness(t, other, "seller", validGSTIN, nil)
				return signedIn(email, nil)(t, st)
			},
		},
	})
}

func TestUpdateBusiness(t *testing.T) {
	const email = "owner@example.com"
	update := func(mod func(*BusinessDetails)) UpdateBusinessType {
		d := BusinessDetails{BusinessName: "New Name Traders", GSTIN: validGSTIN, Phone: "9876543211", Address: AddressType{
			Line1: "99 New Lane", City: "Mumbai", State: "Maharashtra", Pincode: "400001",
		}}
		if mod != nil {
			mod(&d)
		}
		return UpdateBusinessType{BusinessDetails: d}
	}
	// existing seller with a GSTIN and the given verification state.
	existing := func(verified bool) func(*testing.T, *fakeStore) map[string]string {
		return func(t *testing.T, st *fakeStore) map[string]string {
			u := st.AddUser(t, email, nil)
			st.AddBusiness(t, u, "seller", validGSTIN, func(b *db.Business) {
				if verified {
					b.VerificationStatus, b.VerifiedAt = "verified", u.EmailVerifiedAt
				}
			})
			return st.Bearer(u)
		}
	}
	unchanged := func(t *testing.T, st *fakeStore, _ json.RawMessage) {
		t.Helper()
		b := st.Businesses[0]
		expect(t, b.DisplayName == "Old Name" && st.Addresses[0].City == "Delhi" && st.User(email).Phone.String == "", "a failed update changed data: %+v / %+v", b, st.Addresses[0])
	}

	runCases(t, "/business", []tc{
		{
			name: "updates name, phone and address; role stays", method: http.MethodPut, setup: existing(false), body: update(nil),
			check: func(t *testing.T, st *fakeStore, data json.RawMessage) {
				b := st.Businesses[0]
				expect(t, b.DisplayName == "New Name Traders" && b.LegalName == "New Name Traders" && b.BusinessType == "seller", "business: %+v", b)
				expect(t, b.BusinessPhone.String == "+919876543211" && st.User(email).Phone.String == "+919876543211", "phone must update on both")
				a := st.Addresses[0]
				expect(t, a.Line1 == "99 New Lane" && a.City == "Mumbai" && a.Pincode == "400001", "address: %+v", a)
				expect(t, len(st.Addresses) == 1, "the primary address must be edited, not duplicated")
				m := decodeMe(t, data)
				expect(t, m.Business.BusinessName == "New Name Traders" && m.Business.Address.City == "Mumbai", "response: %+v", m)
			},
		},
		{
			name: "keeping the same GSTIN keeps the verification", method: http.MethodPut, setup: existing(true), body: update(nil),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.Businesses[0].VerificationStatus == "verified", "status = %q", st.Businesses[0].VerificationStatus)
			},
		},
		{
			name: "changing the GSTIN sends a verified business back to pending", method: http.MethodPut, setup: existing(true),
			body: update(func(d *BusinessDetails) { d.GSTIN = validGSTIN2 }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				b := st.Businesses[0]
				expect(t, b.VerificationStatus == "pending" && !b.VerifiedAt.Valid && b.Gstin.String == validGSTIN2 && b.Pan.String == "BBBBB1111B", "business: %+v", b)
			},
		},
		{
			name: "owner name is optional and updates the account name when given", method: http.MethodPut, setup: existing(false),
			body: update(func(d *BusinessDetails) { d.OwnerName = "New Owner" }),
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, st.User(email).FullName == "New Owner", "full_name = %q", st.User(email).FullName)
			},
		},
		{name: "no authorization", method: http.MethodPut, body: update(nil), wantErr: "ErrUnauthorized"},
		{name: "no business to update: 404", method: http.MethodPut, setup: signedIn(email, nil), body: update(nil), wantErr: "ErrNotFound"},
		{name: "malformed json", method: http.MethodPut, setup: existing(false), body: "{", wantErr: "ErrInvalidInput", check: unchanged},
		{
			name: "a seller cannot drop the GSTIN", method: http.MethodPut, setup: existing(false), wantErr: "ErrInvalidInput", check: unchanged,
			body: update(func(d *BusinessDetails) { d.GSTIN = "" }),
		},
		{
			name: "invalid phone", method: http.MethodPut, setup: existing(false), wantErr: "ErrInvalidInput", check: unchanged,
			body: update(func(d *BusinessDetails) { d.Phone = "123" }),
		},
		{
			name: "invalid pincode", method: http.MethodPut, setup: existing(false), wantErr: "ErrInvalidInput", check: unchanged,
			body: update(func(d *BusinessDetails) { d.Address.Pincode = "12" }),
		},
		{
			name: "mobile number taken by another account: everything rolls back", method: http.MethodPut, wantErr: "ErrPhoneInUse", check: unchanged,
			body: update(nil),
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				st.AddUser(t, "someone@example.com", func(u *db.User) { u.Phone = nullText("+919876543211") })
				return existing(false)(t, st)
			},
		},
		{
			name: "GSTIN belongs to another business", method: http.MethodPut, wantErr: "ErrGSTINInUse", check: unchanged,
			body: update(func(d *BusinessDetails) { d.GSTIN = validGSTIN2 }),
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				other := st.AddUser(t, "other@example.com", nil)
				st.AddBusiness(t, other, "seller", validGSTIN2, nil)
				return existing(false)(t, st)
			},
		},
		{
			name: "address update fails: business and phone changes roll back", method: http.MethodPut, wantErr: "ErrInternalError", check: unchanged,
			body: update(nil),
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := existing(false)(t, st)
				st.FailOn["UpdatePrimaryBusinessAddress"] = errBoom
				return h
			},
		},
		{
			name: "a business with no primary address gets one", method: http.MethodPut, body: update(nil),
			setup: func(t *testing.T, st *fakeStore) map[string]string {
				h := existing(false)(t, st)
				st.Addresses = nil
				return h
			},
			check: func(t *testing.T, st *fakeStore, _ json.RawMessage) {
				expect(t, len(st.Addresses) == 1 && st.Addresses[0].IsPrimary && st.Addresses[0].City == "Mumbai", "addresses: %+v", st.Addresses)
			},
		},
	})
}
