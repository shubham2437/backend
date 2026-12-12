package authkit

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHashPassword_RoundTrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if hash == "correct horse battery staple" {
		t.Fatal("hash must not equal plaintext")
	}
	if !CheckPassword(hash, "correct horse battery staple") {
		t.Fatal("expected password to match")
	}
	if CheckPassword(hash, "wrong") {
		t.Fatal("wrong password must not match")
	}
	if NeedsRehash(hash) {
		t.Fatal("a fresh hash must not need rehashing")
	}
}

func TestHashPassword_RejectsOver72Bytes(t *testing.T) {
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordBytes)); err != nil {
		t.Fatalf("72 bytes should be accepted: %v", err)
	}
	// 37 two-byte runes = 74 bytes but only 37 characters.
	if _, err := HashPassword(strings.Repeat("é", 37)); !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("want ErrPasswordTooLong for 74 bytes, got %v", err)
	}
}

func TestNeedsRehash_LowCostAndGarbage(t *testing.T) {
	low, err := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if !NeedsRehash(string(low)) {
		t.Fatal("low-cost hash must need rehashing")
	}
	if !NeedsRehash("not-a-hash") {
		t.Fatal("unparseable hash must need rehashing")
	}
}
