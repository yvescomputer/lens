// Package sigv4 signs requests to AWS and to object storage that speaks its protocol.
package sigv4

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type Credentials struct{ AccessKey, SecretKey, SessionToken string }

// Sign adds AWS Signature Version 4 headers to r. bodySum is the SHA-256 of the body. It signs
// every header already set, so call it last. The path must be one that needs no escaping,
// because S3 has rules of its own for that.
func Sign(r *http.Request, bodySum [32]byte, c Credentials, region, service string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", stamp)
	if c.SessionToken != "" {
		r.Header.Set("X-Amz-Security-Token", c.SessionToken)
	}
	headers := map[string]string{"host": r.URL.Host}
	names := []string{"host"}
	for k, v := range r.Header {
		n := strings.ToLower(k)
		names = append(names, n)
		headers[n] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
	}
	slices.Sort(names)
	var canonical strings.Builder
	for _, n := range names {
		canonical.WriteString(n + ":" + headers[n] + "\n")
	}
	signed := strings.Join(names, ";")
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	request := strings.Join([]string{r.Method, path, canonicalQuery(r.URL.Query()), canonical.String(), signed, hex.EncodeToString(bodySum[:])}, "\n")

	day := stamp[:8]
	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + sha256Hex([]byte(request))
	key := []byte("AWS4" + c.SecretKey)
	for _, part := range []string{day, region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.AccessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+hex.EncodeToString(hmacSHA256(key, toSign)))
}

func canonicalQuery(q url.Values) string {
	// Encode sorts by key; AWS wants %20 instead of +.
	return strings.ReplaceAll(q.Encode(), "+", "%20")
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}
