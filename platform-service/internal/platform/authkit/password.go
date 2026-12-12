package authkit

import (
	"sync"

	"golang.org/x/crypto/bcrypt"
)

const (
	// passwordCost is the bcrypt work factor. 12 targets roughly 250-500ms
	// per hash on server hardware; benchmark on the real deployment and
	// raise it if hashing is faster than that.
	passwordCost = 12

	// MaxPasswordBytes is bcrypt's input limit. It is measured in bytes,
	// not characters: a multi-byte UTF-8 password hits it sooner.
	MaxPasswordBytes = 72
)

// ErrPasswordTooLong is returned instead of letting bcrypt silently
// truncate or fail. Handlers should validate length first (see
// validator.ValidatePassword) and answer 400, never let this become a 500.
var ErrPasswordTooLong = bcrypt.ErrPasswordTooLong

// HashPassword returns a salted bcrypt hash suitable for users.password_hash.
func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	b, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CheckPassword reports whether password matches the stored bcrypt hash.
func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// NeedsRehash reports whether a stored hash was made with a lower cost than
// the current passwordCost (or is unparseable). After a successful login,
// re-hash the plaintext with HashPassword and save it to upgrade lazily.
func NeedsRehash(hash string) bool {
	c, err := bcrypt.Cost([]byte(hash))
	return err != nil || c < passwordCost
}

var (
	dummyHashOnce sync.Once
	dummyHash     string
)

// BurnPasswordCheck spends the same time as a real CheckPassword against a
// throwaway hash. Call it when the account doesn't exist (or has no
// password) so response time doesn't reveal which accounts are registered.
func BurnPasswordCheck(password string) {
	dummyHashOnce.Do(func() {
		dummyHash, _ = HashPassword("dummy-password")
	})
	CheckPassword(dummyHash, password)
}
