// Package objecttest is object storage in memory, for tests.
package objecttest

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/objects"
	"github.com/yvescomputer/lens/internal/sigv4"
)

const (
	bucket = "lens-logs"
	region = "eu-test-1"
	access = "access"
	secret = "secret"
)

type version struct {
	id   string
	data []byte // nil hides the object
}

// Server checks signatures and checksums as a real service does.
type Server struct {
	URL       string
	Versioned bool // keep what is deleted without naming its version, as Backblaze B2 does

	mu    sync.Mutex
	files map[string][]version
	calls map[string]int
	next  int
	fail  func(method, key string) int
}

func New(t testing.TB) *Server {
	s := &Server{files: map[string][]version{}, calls: map[string]int{}}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	s.URL = h.URL
	return s
}

func Config(url string) objects.Config {
	return objects.Config{Endpoint: url, Bucket: bucket, Region: region, AccessKey: access, SecretKey: secret}
}

func Bucket(t testing.TB, url string) *objects.Bucket {
	t.Helper()
	b, err := objects.New(Config(url))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Fail sets a function that returns the status to fail a request with, or 0 to let it pass.
func (s *Server) Fail(f func(method, key string) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = f
}

// Down makes every request fail, or none.
func (s *Server) Down(down bool) {
	s.Fail(func(string, string) int {
		if down {
			return http.StatusServiceUnavailable
		}
		return 0
	})
}

// Calls returns how many requests of a method came in.
func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}

// Keys lists the visible objects.
func (s *Server) Keys() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, vs := range s.files {
		if vs[len(vs)-1].data != nil {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// Kept counts the versions with content, hidden ones too: what one has to pay for.
func (s *Server) Kept() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, vs := range s.files {
		for _, v := range vs {
			if v.data != nil {
				n++
			}
		}
	}
	return n
}

// Change edits the stored content of an object. nil removes it.
func (s *Server) Change(key string, f func([]byte) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs := s.files[key]
	if vs == nil {
		panic("no object " + key)
	}
	last := &vs[len(vs)-1]
	if last.data = f(slices.Clone(last.data)); last.data == nil {
		delete(s.files, key)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, code string) {
		w.WriteHeader(status)
		if status >= 400 {
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>test</Message></Error>`, code)
		}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[r.Method]++
	if s.fail != nil {
		if status := s.fail(r.Method, key); status != 0 {
			answer(status, "ServiceUnavailable")
			return
		}
	}
	if !signed(r, body) {
		answer(http.StatusForbidden, "SignatureDoesNotMatch")
		return
	}
	if name != bucket {
		answer(http.StatusNotFound, "NoSuchBucket")
		return
	}
	id, vs := r.URL.Query().Get("versionId"), s.files[key]
	switch r.Method {
	case http.MethodPut:
		if sum := md5.Sum(body); r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
			answer(http.StatusBadRequest, "BadDigest")
			return
		}
		if !s.Versioned {
			vs = nil
		}
		s.next++
		v := version{id: fmt.Sprintf("4_z+%d", s.next), data: append([]byte{}, body...)}
		s.files[key] = append(vs, v)
		if s.Versioned {
			w.Header().Set("X-Amz-Version-Id", v.id)
		}
	case http.MethodGet:
		if vs == nil || vs[len(vs)-1].data == nil {
			answer(http.StatusNotFound, "NoSuchKey")
			return
		}
		_, _ = w.Write(vs[len(vs)-1].data)
	case http.MethodDelete:
		switch {
		case id != "":
			vs = slices.DeleteFunc(vs, func(v version) bool { return v.id == id })
		case s.Versioned && vs != nil:
			vs = append(vs, version{id: "hidden"})
		default:
			vs = nil
		}
		if s.files[key] = vs; len(vs) == 0 {
			delete(s.files, key)
		}
		answer(http.StatusNoContent, "")
	default:
		answer(http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func signed(r *http.Request, body []byte) bool {
	sum := sha256.Sum256(body)
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil || time.Since(at).Abs() > 15*time.Minute || r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
		return false
	}
	auth := r.Header.Get("Authorization")
	_, list, _ := strings.Cut(auth, "SignedHeaders=")
	list, _, _ = strings.Cut(list, ",")
	again, err := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	if err != nil {
		return false
	}
	for _, h := range strings.Split(list, ";") {
		if h != "host" {
			again.Header.Set(h, r.Header.Get(h))
		}
	}
	sigv4.Sign(again, sum, sigv4.Credentials{AccessKey: access, SecretKey: secret}, region, "s3", at)
	return again.Header.Get("Authorization") == auth
}
