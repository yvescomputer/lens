package core

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"strings"
	"time"
)

var idEnc = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// NewID returns a lowercase, time-sortable id such as "usr_01k...". Safe in paths and URLs.
func NewID(prefix string) string { return NewIDAt(prefix, time.Now()) }

func NewIDAt(prefix string, t time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(t.UnixMilli())<<16)
	_, _ = rand.Read(b[6:])
	s := strings.ToLower(idEnc.EncodeToString(b[:]))
	if prefix == "" {
		return s
	}
	return prefix + "_" + s
}
