package identity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math/big"
	"strings"
)

// Prefixes make leaked secrets easy to find for scanners and tell Authenticate what it got.
const (
	prefixAPIToken  = "lens_"
	prefixSession   = "lenss_"
	prefixAccess    = "lenso_"
	prefixRefresh   = "lensr_"
	prefixCode      = "lensa_"
	prefixDevice    = "lensd_"
	prefixChallenge = "lensc_"
	prefixReset     = "lensp_"
	prefixInvite    = "lensi_"
	prefixSetup     = "lenst_"
	prefixRequest   = "req_"
)

// newSecret returns prefix + 256 random bits as 43 base64url characters.
func newSecret(prefix string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// hashSecret is enough for 256-bit random values. Looking them up by hash also means no
// timing of a comparison can tell anything about the secret.
func hashSecret(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// hashShort protects values that are short enough to guess offline (codes, fingerprints).
func (s *Service) hashShort(parts ...string) []byte {
	m := hmac.New(sha256.New, s.shortKey)
	m.Write([]byte(strings.Join(parts, "\x00")))
	return m.Sum(nil)
}

func randomFrom(alphabet string, n int) string {
	b := make([]byte, n)
	size := big.NewInt(int64(len(alphabet)))
	for i := range b {
		k, _ := rand.Int(rand.Reader, size)
		b[i] = alphabet[k.Int64()]
	}
	return string(b)
}

const (
	digits = "0123456789"
	// No vowels and no lookalikes, so codes neither spell words nor get misread.
	userCodeAlphabet     = "BCDFGHJKLMNPQRSTVWXZ"
	recoveryCodeAlphabet = "23456789abcdefghjkmnpqrstuvwxyz"
)
