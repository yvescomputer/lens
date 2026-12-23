package identity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

// RFC 6238 with the parameters every authenticator app supports: SHA-1, 30 s, 6 digits.
const totpPeriod = 30

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func newTOTPSecret() []byte {
	b := make([]byte, sha1.Size)
	_, _ = rand.Read(b)
	return b
}

func totpCode(secret []byte, step int64) string {
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(c[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(h[o:])&0x7fffffff%1_000_000)
}

// totpStep returns the time step code belongs to, allowing one step of clock drift each way.
// The caller must refuse steps that were already used.
func totpStep(secret []byte, code string, now time.Time) (step int64, ok bool) {
	at := now.Unix() / totpPeriod
	for s := at - 1; s <= at+1; s++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 {
			step, ok = s, true
		}
	}
	return step, ok
}

func totpURI(secret []byte, email string) string {
	q := url.Values{"secret": {totpEncoding.EncodeToString(secret)}, "issuer": {"Lens"}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/Lens:" + url.PathEscape(email) + "?" + q.Encode()
}
