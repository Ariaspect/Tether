// Package totp implements six-digit RFC 6238 codes with a 30-second period.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

const SecretSize = 20

func NewSecret() []byte {
	secret := make([]byte, SecretSize)
	rand.Read(secret)
	return secret
}

func ProvisioningURI(username string, secret []byte) string {
	uri := url.URL{Scheme: "otpauth", Host: "totp", Path: "/Tether:" + username}
	uri.RawQuery = url.Values{
		"issuer": {"Tether"},
		"secret": {EncodeSecret(secret)},
	}.Encode()
	return uri.String()
}

func EncodeSecret(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

// Match returns the newest matching counter in the allowed clock-skew window.
// Callers must ensure that a counter is accepted only once.
func Match(secret []byte, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	step := now.Unix() / 30
	for _, counter := range [...]int64{step + 1, step, step - 1} {
		if counter >= 0 && hmac.Equal([]byte(code), []byte(at(secret, counter))) {
			return counter, true
		}
	}
	return 0, false
}

func at(secret []byte, counter int64) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], uint64(counter))
	mac := hmac.New(sha1.New, secret)
	mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	number := binary.BigEndian.Uint32(sum[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", number%1_000_000)
}
