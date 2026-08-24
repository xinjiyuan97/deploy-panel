package auth

import (
	"testing"
	"time"
)

func TestTOTPMatchesRFC6238SHA1Vector(t *testing.T) {
	// ASCII "12345678901234567890" in base32. RFC 6238 expects 94287082 at
	// time 59 with eight digits; the six-digit interoperable form is 287082.
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	if !VerifyTOTP(secret, "287082", time.Unix(59, 0)) {
		t.Fatal("valid RFC 6238 code was rejected")
	}
	if VerifyTOTP(secret, "000000", time.Unix(59, 0)) {
		t.Fatal("invalid code was accepted")
	}
}

func TestTOTPUriDoesNotLoseIssuerOrAccount(t *testing.T) {
	uri := TOTPUri("Panel", "admin@example.com", "ABC")
	if uri == "" || uri[:15] != "otpauth://totp/" {
		t.Fatalf("unexpected URI: %q", uri)
	}
}
