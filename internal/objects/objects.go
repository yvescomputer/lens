// Package objects keeps files in object storage that speaks the S3 protocol, such as
// Backblaze B2, Cloudflare R2, Hetzner, OVHcloud, AWS or MinIO.
package objects

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/sigv4"
)

// ErrMissing means that the storage answered and has no such object. Every other failure,
// such as a missing bucket, says nothing about the object.
var ErrMissing = errors.New("the object does not exist")

const (
	attempts    = 4
	slowest     = 256 << 10 // bytes a second below which a transfer counts as stuck
	parallelism = 64
)

type Config struct {
	Endpoint             string // https://s3.eu-central-003.backblazeb2.com
	Bucket, Region       string
	AccessKey, SecretKey string
}

type Bucket struct {
	base   string
	cfg    Config
	client *http.Client
}

var bucketShape = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{1,61}[a-zA-Z0-9]$`)

func New(cfg Config) (*Bucket, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("the storage endpoint %q must look like https://s3.example.com", cfg.Endpoint)
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback() && !ip.IsPrivate())) {
		return nil, fmt.Errorf("the storage endpoint %q must use https, or http on a private address", cfg.Endpoint)
	}
	if !bucketShape.MatchString(cfg.Bucket) {
		return nil, fmt.Errorf("%q is not a bucket name", cfg.Bucket)
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" || cfg.Region == "" {
		return nil, errors.New("the object storage needs a region, an access key and a secret key")
	}
	// One connection for each transfer: HTTP/2 would put all of them on one.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &Bucket{base: u.String() + "/" + cfg.Bucket + "/", cfg: cfg, client: &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			MaxIdleConnsPerHost:   parallelism,
			IdleConnTimeout:       90 * time.Second,
			Protocols:             protocols,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Object is what is known about a stored file.
type Object struct {
	SHA256 []byte
	// Version is needed to really delete an object from a bucket that keeps old versions. It is
	// "" when the bucket keeps none, or when a lost answer may have left more than one.
	Version string
}

// Put stores a file. The storage checks the content against the signed checksums, so success
// means that it has every byte.
func (b *Bucket) Put(ctx context.Context, key, path string) (Object, error) {
	f, err := os.Open(path)
	if err != nil {
		return Object{}, err
	}
	defer f.Close()
	sha, sum := sha256.New(), md5.New()
	size, err := io.Copy(io.MultiWriter(sha, sum), f)
	if err != nil {
		return Object{}, err
	}
	out, tries := Object{SHA256: sha.Sum(nil)}, 0
	err = b.retry(ctx, size, func(ctx context.Context) error {
		tries++
		r, err := http.NewRequestWithContext(ctx, http.MethodPut, b.base+key, io.NewSectionReader(f, 0, size))
		if err != nil {
			return err
		}
		if r.ContentLength = size; size == 0 {
			r.Body = http.NoBody
		}
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum.Sum(nil)))
		res, err := b.do(r, [32]byte(out.SHA256))
		if err != nil {
			return err
		}
		if tries == 1 {
			out.Version = res.Header.Get("X-Amz-Version-Id")
		}
		return drain(res)
	})
	return out, err
}

// Get writes an object to dst, from its start. It fails unless the content is the one that was stored.
func (b *Bucket) Get(ctx context.Context, key string, dst *os.File, size int64, sum []byte) error {
	return b.retry(ctx, size, func(ctx context.Context) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+key, nil)
		if err != nil {
			return err
		}
		res, err := b.do(r, sha256.Sum256(nil))
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if _, err := dst.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := dst.Truncate(0); err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(res.Body, size+1))
		if err != nil {
			return err
		}
		if n != size || !bytes.Equal(h.Sum(nil), sum) {
			return errors.New("the storage returned other content than was stored")
		}
		return nil
	})
}

// Delete removes an object. Removing one that does not exist is a success.
func (b *Bucket) Delete(ctx context.Context, key, version string) error {
	err := b.retry(ctx, 0, func(ctx context.Context) error {
		u := b.base + key
		if version != "" { // without it, a bucket with versions only hides the object
			u += "?versionId=" + url.QueryEscape(version)
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
		if err != nil {
			return err
		}
		res, err := b.do(r, sha256.Sum256(nil))
		if err != nil {
			return err
		}
		return drain(res)
	})
	if errors.Is(err, ErrMissing) {
		return nil
	}
	return err
}

// Check stores, reads and deletes a small object, which tries every permission that Lens
// needs. It reports whether the bucket keeps old versions.
func (b *Bucket) Check(ctx context.Context, key string) (versions bool, err error) {
	f, err := os.CreateTemp("", "lens-check-")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	size, err := f.WriteString("Lens checks that it can use this bucket.\n")
	if err != nil {
		return false, err
	}
	o, err := b.Put(ctx, key, f.Name())
	if err != nil {
		return false, fmt.Errorf("write: %w", err)
	}
	if err := b.Get(ctx, key, f, int64(size), o.SHA256); err != nil {
		return false, fmt.Errorf("read: %w", err)
	}
	if err := b.Delete(ctx, key, o.Version); err != nil {
		return false, fmt.Errorf("delete: %w", err)
	}
	return o.Version != "", nil
}

func (b *Bucket) do(r *http.Request, body [32]byte) (*http.Response, error) {
	r.Header.Set("User-Agent", "lens")
	r.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(body[:]))
	sigv4.Sign(r, body, sigv4.Credentials{AccessKey: b.cfg.AccessKey, SecretKey: b.cfg.SecretKey}, b.cfg.Region, "s3", time.Now())
	res, err := b.client.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 == 2 {
		return res, nil
	}
	defer res.Body.Close()
	e := &Error{Status: res.StatusCode}
	text, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
	_ = xml.Unmarshal(text, e)
	if e.Code == "NoSuchKey" || e.Code == "NoSuchVersion" {
		return nil, ErrMissing
	}
	return nil, e
}

// Error is an answer of the storage that is not a success.
type Error struct {
	Status  int    `xml:"-"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *Error) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the storage answered %d %s %s", e.Status, e.Code, e.Message))
}

func (e *Error) passing() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout || e.Code == "RequestTimeout"
}

func drain(res *http.Response) error {
	_, err := io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	return errors.Join(err, res.Body.Close())
}

// retry repeats what may work the next time. Storage services answer 503 now and then in
// normal operation and expect that.
func (b *Bucket) retry(ctx context.Context, size int64, fn func(context.Context) error) error {
	limit := 90*time.Second + time.Duration(size/slowest)*time.Second
	for n := 1; ; n++ {
		once, cancel := context.WithTimeout(ctx, limit)
		err := fn(once)
		cancel()
		var known *Error
		if err == nil || ctx.Err() != nil || n == attempts || errors.Is(err, ErrMissing) || errors.As(err, &known) && !known.passing() {
			return err
		}
		select {
		case <-time.After(time.Duration(100<<n+rand.IntN(100)) * time.Millisecond):
		case <-ctx.Done():
			return err
		}
	}
}
