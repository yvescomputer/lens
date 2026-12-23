package keys

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// An archive is a stream encrypted for the owner of a root key file:
//
//	magic, uint16 length, wrapped file key, then chunks of 1 MiB sealed with AES-256-GCM.
//
// The nonce of a chunk is its number plus a flag on the last one, so chunks cannot be
// reordered, dropped or cut off without Open noticing.
const (
	archiveMagic = "LENSBK1\n"
	archiveKeyID = "archive"
	archiveChunk = 1 << 20
	archiveTag   = 16
)

func archiveAEAD(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func archiveNonce(n uint64, last bool) []byte {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[3:11], n)
	if last {
		nonce[11] = 1
	}
	return nonce
}

type archiveWriter struct {
	w    io.Writer
	aead cipher.AEAD
	buf  []byte
	n    uint64
	err  error
}

// SealArchive returns a writer that encrypts to w. Close writes the last chunk and does not close w.
func SealArchive(rootKeyFile string, w io.Writer) (io.WriteCloser, error) {
	root, err := loadWrapper(rootKeyFile)
	if err != nil {
		return nil, err
	}
	key := make([]byte, keySize)
	_, _ = rand.Read(key)
	wrapped, err := root.wrap(archiveKeyID, key)
	if err != nil {
		return nil, err
	}
	aead, err := archiveAEAD(key)
	if err != nil {
		return nil, err
	}
	head := binary.BigEndian.AppendUint16([]byte(archiveMagic), uint16(len(wrapped)))
	if _, err := w.Write(append(head, wrapped...)); err != nil {
		return nil, err
	}
	return &archiveWriter{w: w, aead: aead, buf: make([]byte, 0, archiveChunk+archiveTag)}, nil
}

func (a *archiveWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 && a.err == nil {
		if len(a.buf) == archiveChunk { // only now is it certain that this chunk is not the last
			a.flush(false)
		}
		n := min(len(p), archiveChunk-len(a.buf))
		a.buf = append(a.buf, p[:n]...)
		p = p[n:]
	}
	return total - len(p), a.err
}

func (a *archiveWriter) flush(last bool) {
	if a.err == nil {
		_, a.err = a.w.Write(a.aead.Seal(a.buf[:0], archiveNonce(a.n, last), a.buf, nil))
	}
	a.n++
	a.buf = a.buf[:0]
}

func (a *archiveWriter) Close() error {
	if a.err != nil {
		return a.err
	}
	a.flush(true)
	err := a.err
	a.err = errors.New("the archive is closed")
	return err
}

type archiveReader struct {
	r     *bufio.Reader
	aead  cipher.AEAD
	chunk []byte
	plain []byte
	n     uint64
	done  bool
}

// OpenArchive decrypts what SealArchive wrote. Data is returned only after it is authenticated.
// A stream that was cut short ends with an error and not with io.EOF.
func OpenArchive(rootKeyFile string, r io.Reader) (io.Reader, error) {
	root, err := loadWrapper(rootKeyFile)
	if err != nil {
		return nil, err
	}
	head := make([]byte, len(archiveMagic)+2)
	if _, err := io.ReadFull(r, head); err != nil || !bytes.HasPrefix(head, []byte(archiveMagic)) {
		return nil, errors.New("this is not a Lens backup")
	}
	wrapped := make([]byte, binary.BigEndian.Uint16(head[len(archiveMagic):]))
	if _, err := io.ReadFull(r, wrapped); err != nil {
		return nil, fmt.Errorf("the backup is damaged: %w", err)
	}
	key, err := root.unwrap(archiveKeyID, wrapped)
	if err != nil {
		return nil, errors.New("the backup was made with another root key, or it is damaged")
	}
	aead, err := archiveAEAD(key)
	if err != nil {
		return nil, err
	}
	return &archiveReader{r: bufio.NewReaderSize(r, 64<<10), aead: aead, chunk: make([]byte, archiveChunk+archiveTag)}, nil
}

func (a *archiveReader) Read(p []byte) (int, error) {
	for len(a.plain) == 0 {
		if a.done {
			return 0, io.EOF
		}
		n, err := io.ReadFull(a.r, a.chunk)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if _, err := a.r.Peek(1); errors.Is(err, io.EOF) {
			a.done = true
		}
		if a.plain, err = a.aead.Open(a.chunk[:0], archiveNonce(a.n, a.done), a.chunk[:n], nil); err != nil {
			return 0, errors.New("the backup is damaged or incomplete")
		}
		a.n++
	}
	n := copy(p, a.plain)
	a.plain = a.plain[n:]
	return n, nil
}
