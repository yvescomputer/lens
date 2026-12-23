package engine

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The write-ahead log is a series of files. Each file has its own key, derived from the WAL
// key and a random salt, so a frame's position in the file is a nonce that never repeats.
// One commit is one frame followed by one fsync, which means only the last frame of a file
// can be torn. A frame that fails authentication but is followed by a valid one is damage.
//
//	file  = "LENSWAL1" salt[32] firstSeq[8] tag[16] frame*
//	tag   = authenticates the header, so that a wrong key is told apart from a torn frame
//	frame = length[4] AES-256-GCM(payload), additional data = sequence[8] length[4]

const (
	walMagic      = "LENSWAL1"
	walHeaderSize = len(walMagic) + 32 + 8
	walFileStart  = walHeaderSize + 16
	walMaxFile    = 64 << 20
	walMaxFrame   = 512 << 20
)

func walCipher(key, header []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, key, header, "lens wal file v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// headerTag returns the header followed by its tag. Its nonce is one no frame can reach.
func headerTag(aead cipher.AEAD, header []byte) []byte {
	return aead.Seal(slices.Clone(header), frameNonce(1<<64-1), nil, header)
}

func frameNonce(i uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], i)
	return n
}

func frameData(seq uint64, size uint32) []byte {
	b := binary.BigEndian.AppendUint64(nil, seq)
	return binary.BigEndian.AppendUint32(b, size)
}

// walFile is one log file and the last sequence each dataset has in it.
type walFile struct {
	path string
	size int64
	last map[string]uint64 // dataset id -> sequence
}

type wal struct {
	dir  string
	key  []byte
	next uint64 // sequence of the next frame

	f      *os.File
	aead   cipher.AEAD
	frames uint64 // frames in the current file
	cur    *walFile
	old    []*walFile
	buf    []byte
}

func (w *wal) open() error {
	header := make([]byte, walHeaderSize)
	copy(header, walMagic)
	_, _ = rand.Read(header[len(walMagic) : len(walMagic)+32])
	binary.BigEndian.PutUint64(header[len(walMagic)+32:], w.next)
	aead, err := walCipher(w.key, header)
	if err != nil {
		return err
	}
	path := filepath.Join(w.dir, fmt.Sprintf("%016x.wal", w.next))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(headerTag(aead, header)); err == nil {
		if err = f.Sync(); err == nil {
			err = syncDir(w.dir)
		}
	}
	if err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	w.f, w.aead, w.frames = f, aead, 0
	w.cur = &walFile{path: path, size: int64(walFileStart), last: map[string]uint64{}}
	return nil
}

// append writes one frame and returns its sequence once it is on disk.
func (w *wal) append(payload []byte, datasets []string) (uint64, error) {
	if w.f == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if len(payload) > walMaxFrame {
		return 0, errors.New("the batch is too large for the log")
	}
	size := uint32(len(payload) + w.aead.Overhead())
	w.buf = binary.BigEndian.AppendUint32(w.buf[:0], size)
	w.buf = w.aead.Seal(w.buf, frameNonce(w.frames), payload, frameData(w.next, size))
	n, err := w.f.Write(w.buf)
	if err == nil {
		err = w.f.Sync()
	}
	if err != nil {
		// Cut the failed frame off and continue in a new file: a second frame with the same
		// nonce must never exist, and after a failed fsync the file cannot be trusted.
		if n > 0 {
			_ = w.f.Truncate(w.cur.size)
		}
		_ = w.f.Sync()
		w.next++
		w.rotate()
		return 0, err
	}
	seq := w.next
	w.next++
	w.frames++
	w.cur.size += int64(len(w.buf))
	for _, d := range datasets {
		w.cur.last[d] = seq
	}
	if cap(w.buf) > 8<<20 {
		w.buf = nil
	}
	if w.cur.size >= walMaxFile {
		w.rotate()
	}
	return seq, nil
}

// rotate closes the current file. The next append opens a new one.
func (w *wal) rotate() {
	if w.f == nil {
		return
	}
	w.f.Close()
	w.old = append(w.old, w.cur)
	w.f, w.cur = nil, nil
}

// trim deletes files whose events are all in segments.
func (w *wal) trim(flushed func(dataset string) uint64) error {
	done := func(f *walFile) bool {
		for d, seq := range f.last {
			if flushed(d) < seq {
				return false
			}
		}
		return true
	}
	if w.cur != nil && w.frames > 0 && done(w.cur) {
		w.rotate()
	}
	var errs []error
	n := len(w.old)
	w.old = slices.DeleteFunc(w.old, func(f *walFile) bool {
		if !done(f) {
			return false
		}
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
			return false
		}
		return true
	})
	if len(w.old) != n {
		errs = append(errs, syncDir(w.dir))
	}
	return errors.Join(errs...)
}

func (w *wal) bytes() (n int64) {
	for _, f := range w.old {
		n += f.size
	}
	if w.cur != nil {
		n += w.cur.size
	}
	return n
}

// replay calls fn for every intact frame in order. damaged is called for a frame in the
// middle of a file that cannot be read; the frames after it are still used.
func (w *wal) replay(fn func(f *walFile, seq uint64, payload []byte) error, damaged func(path string, seq uint64)) error {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return err
	}
	for _, e := range entries { // ReadDir sorts by name, and names are sequences
		if !strings.HasSuffix(e.Name(), ".wal") {
			continue
		}
		// A file may hold no usable record at all, and its name must not be used again.
		if n, err := strconv.ParseUint(strings.TrimSuffix(e.Name(), ".wal"), 16, 64); err == nil {
			w.next = max(w.next, n+1)
		}
		wf := &walFile{path: filepath.Join(w.dir, e.Name()), last: map[string]uint64{}}
		if err := w.replayFile(wf, fn, damaged); err != nil {
			return err
		}
		w.old = append(w.old, wf)
	}
	return nil
}

func (w *wal) replayFile(wf *walFile, fn func(*walFile, uint64, []byte) error, damaged func(string, uint64)) error {
	data, err := os.ReadFile(wf.path)
	if err != nil {
		return err
	}
	wf.size = int64(len(data))
	if len(data) < walFileStart {
		return nil // crashed while creating the file, before any commit
	}
	start := data[:walFileStart]
	header := start[:walHeaderSize]
	if string(header[:len(walMagic)]) != walMagic {
		return fmt.Errorf("%s is not a Lens log file", wf.path)
	}
	aead, err := walCipher(w.key, header)
	if err != nil {
		return err
	}
	if !bytes.Equal(headerTag(aead, header), start) {
		return fmt.Errorf("%s was written with another key. Is this the right root key?", wf.path)
	}
	first := binary.BigEndian.Uint64(header[len(walMagic)+32:])
	w.next = max(w.next, first)
	var lost []uint64
	data = data[walFileStart:]
	for i := uint64(0); len(data) >= 4; i++ {
		seq := first + i
		w.next = max(w.next, seq+1)
		size := binary.BigEndian.Uint32(data)
		whole := int(size) >= aead.Overhead() && int(size) <= len(data)-4
		var payload []byte
		err := errTorn
		if whole {
			payload, err = aead.Open(nil, frameNonce(i), data[4:4+size], frameData(seq, size))
		}
		if err != nil {
			// The length may be what is damaged, so the next record is searched for.
			if next := nextFrame(aead, i+1, seq+1, data); next != nil {
				data = next
			} else if whole {
				data = data[4+size:]
			} else {
				break // the end of an unfinished write
			}
			lost = append(lost, seq)
			continue
		}
		data = data[4+size:]
		for _, s := range lost {
			damaged(wf.path, s)
		}
		lost = lost[:0]
		if err := fn(wf, seq, payload); err != nil {
			return err
		}
	}
	if len(lost) > 1 {
		// More than the one frame a crash can tear: refuse to run rather than drop events.
		return fmt.Errorf("%s: the last %d log records are damaged", wf.path, len(lost))
	}
	return nil
}

var errTorn = errors.New("unfinished record")

// nextFrame finds frame i in data when damage hides where it starts. A commit begins with the
// length and the letters of an org id, which one block of the key stream is enough to see, so
// only likely places are decrypted.
func nextFrame(aead cipher.AEAD, i, seq uint64, data []byte) []byte {
	stream := aead.Seal(nil, frameNonce(i), make([]byte, 16), nil)[:16]
	var text [16]byte
	for at := 4; at+4+len(text)+aead.Overhead() <= len(data); at++ {
		size := binary.BigEndian.Uint32(data[at:])
		if int(size) < len(text)+aead.Overhead() || int(size) > len(data)-at-4 {
			continue
		}
		subtle.XORBytes(text[:], data[at+4:], stream)
		if n := int(text[0]); n == 0 || !idShape.Match(text[1:1+min(n, 15)]) {
			continue
		}
		if _, err := aead.Open(nil, frameNonce(i), data[at+4:at+4+int(size)], frameData(seq, size)); err == nil {
			return data[at:]
		}
	}
	return nil
}

func (w *wal) close() error {
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.old, w.f, w.cur = append(w.old, w.cur), nil, nil
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Binary form of a commit: parts of (org, dataset, raw bytes, rows).

func appendText(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func appendRow(b []byte, r *row) []byte {
	b = binary.AppendVarint(b, r.time)
	for _, s := range [...]string{r.id, r.level, r.service, r.message, r.trace, r.span, r.attrs} {
		b = appendText(b, s)
	}
	return b
}

type reader struct {
	b   []byte
	bad bool
}

func (r *reader) uint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) int() int64 {
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) text() string {
	n := r.uint()
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

type part struct {
	org, dataset string
	raw          int64
	rows         []row
}

func decodeParts(payload []byte) ([]part, error) {
	r := &reader{b: payload}
	var out []part
	for len(r.b) > 0 && !r.bad {
		p := part{org: r.text(), dataset: r.text(), raw: r.int()}
		n := r.uint()
		if n > uint64(len(r.b)) {
			r.bad = true
			break
		}
		p.rows = make([]row, n)
		for i := range p.rows {
			x := &p.rows[i]
			x.time = r.int()
			for _, s := range []*string{&x.id, &x.level, &x.service, &x.message, &x.trace, &x.span, &x.attrs} {
				*s = r.text()
			}
		}
		out = append(out, p)
	}
	if r.bad {
		return nil, errors.New("a log record is malformed")
	}
	return out, nil
}

func appendVarint(b []byte, v int64) []byte   { return binary.AppendVarint(b, v) }
func appendUvarint(b []byte, v uint64) []byte { return binary.AppendUvarint(b, v) }
