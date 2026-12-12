package authkit

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math/big"
	"time"
)

const (
	OTPLength     = 6
	OTPTTL        = 5 * time.Minute
	OTPMinGap     = 30 * time.Second
	OTPRateWindow = time.Hour
	OTPRateLimit  = 5
)

// GenerateOTPCode returns a random OTPLength-digit numeric code, e.g. "042817".
// Leading zeros are intentional — a fixed-width numeric code, not a number.
func GenerateOTPCode() (string, error) {
	max := big.NewInt(1)
	for i := 0; i < OTPLength; i++ {
		max.Mul(max, big.NewInt(10))
	}
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", OTPLength, n.Int64()), nil
}

// HashOTPCode is HMAC-SHA256(secret, purpose|destination|code), matching the
// otp_codes.code_hash column's documented format. Only the hash is ever
// stored — the raw code is never persisted or logged.
func HashOTPCode(secret, purpose, destination, code string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(purpose + "|" + destination + "|" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyOTPCode does a constant-time comparison so response timing can't
// leak how many hash bytes matched.
func VerifyOTPCode(secret, purpose, destination, code, storedHash string) bool {
	computed := HashOTPCode(secret, purpose, destination, code)
	return subtle.ConstantTimeCompare([]byte(computed), []byte(storedHash)) == 1
}
