package auth

import (
	"testing"
	"time"
)

// RFC 6238 Appendix B, SHA-1, secret "12345678901234567890".
func TestTOTPMatchesRFC6238(t *testing.T) {
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for _, tc := range []struct {
		unix int64
		want string // last 6 of the RFC's 8-digit values
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"},
	} {
		got, err := TOTPCode(secret, time.Unix(tc.unix, 0))
		if err != nil || got != tc.want {
			t.Errorf("T=%d: %s, %v; want %s", tc.unix, got, err, tc.want)
		}
	}
}

func TestCheckTOTPWindow(t *testing.T) {
	s, _ := NewTOTPSecret()
	now := time.Unix(1_800_000_000, 0)
	prev, _ := TOTPCode(s, now.Add(-30*time.Second))
	old, _ := TOTPCode(s, now.Add(-90*time.Second))
	if !CheckTOTP(s, prev, now) {
		t.Error("previous step rejected")
	}
	if CheckTOTP(s, old, now) {
		t.Error("code three steps old accepted")
	}
	if CheckTOTP(s, "12345", now) || CheckTOTP(s, "", now) {
		t.Error("malformed code accepted")
	}
	codes, _ := NewRecoveryCodes(8)
	if len(codes) != 8 || len(codes[0]) != 9 {
		t.Errorf("recovery codes %v", codes)
	}
}
