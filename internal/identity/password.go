package identity

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	minPassword = 12
	maxPassword = 256
)

type argonParams struct {
	memoryKiB, time uint32
	threads         uint8
}

var defaultArgon = argonParams{memoryKiB: 64 << 10, time: 3, threads: 2}

// hasher runs Argon2id with a cap on parallel runs, so a burst of logins cannot exhaust memory.
type hasher struct {
	pepper []byte
	params argonParams
	slots  chan struct{}
	queue  chan struct{}
	// dummy is verified when an account does not exist, so that takes as long as a wrong password.
	dummy string
}

func newHasher(pepper []byte, p argonParams) *hasher {
	h := &hasher{pepper: pepper, params: p,
		slots: make(chan struct{}, min(max(runtime.GOMAXPROCS(0)/2, 2), 8)),
		queue: make(chan struct{}, 128),
	}
	h.dummy = h.encode(newSecret(""), h.params)
	return h
}

func (h *hasher) run(ctx context.Context, fn func()) error {
	busy := core.Errorf(503, "busy", "Too many sign-ins at once.", "Retry in a few seconds.")
	select {
	case h.queue <- struct{}{}:
		defer func() { <-h.queue }()
	default:
		return busy
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-ctx.Done():
		return busy
	}
	fn()
	return nil
}

func (h *hasher) key(password string, salt []byte, p argonParams) []byte {
	m := hmac.New(sha256.New, h.pepper)
	m.Write([]byte(password))
	return argon2.IDKey(m.Sum(nil), salt, p.time, p.memoryKiB, p.threads, 32)
}

func (h *hasher) encode(password string, p argonParams) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	b64 := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memoryKiB, p.time, p.threads, b64(salt), b64(h.key(password, salt, p)))
}

func (h *hasher) hash(ctx context.Context, password string) (out string, err error) {
	err = h.run(ctx, func() { out = h.encode(password, h.params) })
	return out, err
}

// verify compares in constant time. An empty or unreadable hash costs the same and never matches.
func (h *hasher) verify(ctx context.Context, encoded, password string) (ok, outdated bool, err error) {
	p, salt, want, valid := parseHash(encoded)
	if !valid {
		p, salt, want, _ = parseHash(h.dummy)
	}
	err = h.run(ctx, func() {
		ok = subtle.ConstantTimeCompare(h.key(password, salt, p), want) == 1 && valid
	})
	return ok, ok && p != h.params, err
}

func parseHash(s string) (p argonParams, salt, key []byte, ok bool) {
	f := strings.Split(s, "$")
	if len(f) != 6 || f[1] != "argon2id" || f[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, nil, nil, false
	}
	if n, err := fmt.Sscanf(f[3], "m=%d,t=%d,p=%d", &p.memoryKiB, &p.time, &p.threads); n != 3 || err != nil {
		return p, nil, nil, false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(f[4])
	key, err2 := base64.RawStdEncoding.DecodeString(f[5])
	return p, salt, key, err1 == nil && err2 == nil && len(key) == 32
}

// See gen_common.go for the format and where the list comes from.
//
//go:embed common.bin
var commonHashes []byte

func isCommon(p string) bool {
	const width = 5
	h := sha256.Sum256([]byte(p))
	n := len(commonHashes) / width
	i := sort.Search(n, func(i int) bool { return bytes.Compare(commonHashes[i*width:(i+1)*width], h[:width]) >= 0 })
	return i < n && bytes.Equal(commonHashes[i*width:(i+1)*width], h[:width])
}

// checkNewPassword enforces length and refuses what guessing tools try first. There are no
// composition rules: they make passwords worse.
func checkNewPassword(password, email string) error {
	weak := func(msg string) error {
		return core.Errorf(400, "weak_password", msg, "Use at least 12 characters. A few random words work well.")
	}
	switch n := utf8.RuneCountInString(password); {
	case !utf8.ValidString(password):
		return weak("The password is not valid text.")
	case n < minPassword:
		return weak(fmt.Sprintf("The password is too short: %d characters, at least %d are needed.", n, minPassword))
	case len(password) > maxPassword:
		return core.Errorf(400, "weak_password", "The password is too long.", "Use at most 256 bytes.")
	}
	low := strings.ToLower(password)
	distinct := map[rune]bool{}
	for _, r := range low {
		distinct[r] = true
	}
	// "Password2026!!!" is the common word "password" with decoration.
	base := strings.TrimFunc(low, func(r rune) bool { return r < 'a' || r > 'z' })
	if isCommon(low) || isCommon(base) || len(distinct) < 5 {
		return weak("This password is one of the first that attackers try.")
	}
	local, _, _ := strings.Cut(email, "@")
	if email != "" && (low == email || (len(local) >= 4 && base == local)) {
		return weak("The password must not be your email address.")
	}
	return nil
}
