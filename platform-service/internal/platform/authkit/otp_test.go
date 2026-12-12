package authkit

import "testing"

func TestGenerateOTPCode_IsFixedWidthNumeric(t *testing.T) {
	for i := 0; i < 20; i++ {
		code, err := GenerateOTPCode()
		if err != nil {
			t.Fatalf("GenerateOTPCode: %v", err)
		}
		if len(code) != OTPLength {
			t.Fatalf("code %q has length %d, want %d", code, len(code), OTPLength)
		}
		for _, r := range code {
			if r < '0' || r > '9' {
				t.Fatalf("code %q contains a non-digit", code)
			}
		}
	}
}

func TestHashOTPCode_DeterministicAndBoundToInputs(t *testing.T) {
	h1 := HashOTPCode("secret", "phone_login", "+919999999999", "123456")
	h2 := HashOTPCode("secret", "phone_login", "+919999999999", "123456")
	if h1 != h2 {
		t.Fatal("same inputs produced different hashes")
	}

	cases := []string{
		HashOTPCode("different-secret", "phone_login", "+919999999999", "123456"),
		HashOTPCode("secret", "verify_email", "+919999999999", "123456"),
		HashOTPCode("secret", "phone_login", "+918888888888", "123456"),
		HashOTPCode("secret", "phone_login", "+919999999999", "654321"),
	}
	for _, c := range cases {
		if c == h1 {
			t.Fatal("changing an input did not change the hash")
		}
	}
}

func TestVerifyOTPCode(t *testing.T) {
	hash := HashOTPCode("secret", "phone_login", "+919999999999", "123456")

	if !VerifyOTPCode("secret", "phone_login", "+919999999999", "123456", hash) {
		t.Error("correct code failed to verify")
	}
	if VerifyOTPCode("secret", "phone_login", "+919999999999", "000000", hash) {
		t.Error("wrong code verified successfully")
	}
}
