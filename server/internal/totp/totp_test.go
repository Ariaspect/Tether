package totp

import (
	"testing"
	"time"
)

func TestRFC6238SHA1(t *testing.T) {
	secret := []byte("12345678901234567890")
	// RFC 6238 Appendix B results truncated to six digits.
	for _, tc := range []struct {
		unix int64
		code string
	}{{59, "287082"}, {1111111109, "081804"}, {20000000000, "353130"}} {
		now := time.Unix(tc.unix, 0)
		for _, skew := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
			step, ok := Match(secret, tc.code, now.Add(skew))
			if !ok || step != tc.unix/30 {
				t.Errorf("Match(%v, skew %v) = (%v, %v)", now, skew, step, ok)
			}
		}
		if _, ok := Match(secret, tc.code, now.Add(60*time.Second)); ok {
			t.Errorf("accepted an expired code at %v", now)
		}
	}
}
