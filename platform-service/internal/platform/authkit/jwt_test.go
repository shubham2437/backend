package authkit

import (
	"testing"
	"time"
)

func TestIssueAndParseAccessToken_RoundTrip(t *testing.T) {
	clock := FixedClock{T: time.Now()}
	token, err := IssueAccessToken(clock, "secret", "user-123", 7)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	claims, err := ParseAccessToken(clock, "secret", token)
	if err != nil {
		t.Fatalf("ParseAccessToken: %v", err)
	}
	if claims.UserID != "user-123" {
		t.Errorf("UserID = %q, want user-123", claims.UserID)
	}
	if claims.TokenVersion != 7 {
		t.Errorf("TokenVersion = %d, want 7", claims.TokenVersion)
	}
}

func TestParseAccessToken_WrongSecretRejected(t *testing.T) {
	clock := FixedClock{T: time.Now()}
	token, _ := IssueAccessToken(clock, "secret-a", "user-123", 0)

	if _, err := ParseAccessToken(clock, "secret-b", token); err == nil {
		t.Fatal("expected an error verifying with the wrong secret")
	}
}

// This is exactly the test that direct time.Now() calls made impossible —
// asserting "expired" deterministically, with no real waiting.
func TestParseAccessToken_ExpiredTokenRejected(t *testing.T) {
	issueTime := time.Now()
	issueClock := FixedClock{T: issueTime}
	token, err := IssueAccessToken(issueClock, "secret", "user-123", 0)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	// Fast-forward past the access token TTL without sleeping.
	laterClock := FixedClock{T: issueTime.Add(AccessTokenTTL + time.Minute)}
	if _, err := ParseAccessToken(laterClock, "secret", token); err == nil {
		t.Fatal("expected the token to be rejected as expired")
	}
}

func TestParseAccessToken_JustBeforeExpiryStillValid(t *testing.T) {
	issueTime := time.Now()
	issueClock := FixedClock{T: issueTime}
	token, err := IssueAccessToken(issueClock, "secret", "user-123", 0)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	almostExpired := FixedClock{T: issueTime.Add(AccessTokenTTL - time.Second)}
	if _, err := ParseAccessToken(almostExpired, "secret", token); err != nil {
		t.Fatalf("token should still be valid just before expiry: %v", err)
	}
}
