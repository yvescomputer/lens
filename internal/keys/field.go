package keys

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
)

const fieldVersion = 1

// Seal encrypts a secret database field with AES-256-GCM. The context says where the value
// lives, for example "monitor/mon_123/webhook"; Open only succeeds with the same context, so
// a ciphertext cannot be moved to another row.
func (r *Ring) Seal(context string, plaintext []byte) ([]byte, error) {
	a, err := fieldAEAD(r.field)
	if err != nil {
		return nil, err
	}
	return a.Seal([]byte{fieldVersion}, nil, plaintext, []byte(context)), nil
}

// Open decrypts a value made by Seal with the same context.
func (r *Ring) Open(context string, sealed []byte) ([]byte, error) {
	if len(sealed) == 0 || sealed[0] != fieldVersion {
		return nil, errors.New("encrypted field is malformed")
	}
	a, err := fieldAEAD(r.field)
	if err != nil {
		return nil, err
	}
	p, err := a.Open(nil, nil, sealed[1:], []byte(context))
	if err != nil {
		return nil, errors.New("encrypted field does not decrypt: wrong key, context or damaged data")
	}
	return p, nil
}

func fieldAEAD(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}
