package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yvescomputer/lens/internal/api"
	"github.com/yvescomputer/lens/internal/billing"
	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/engine"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/identity"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/mcp"
	"github.com/yvescomputer/lens/internal/monitor"
	"github.com/yvescomputer/lens/internal/store"
	"github.com/yvescomputer/lens/internal/webui"
)

const (
	shutdownTimeout = 25 * time.Second
	lockFile        = "lock"
)

// server owns every part and closes them in the right order.
type server struct {
	handler http.Handler
	mux     *http.ServeMux
	api     *api.API
	billing *billing.Service
	users   *identity.Service
	jobs    sync.WaitGroup
	stop    context.CancelFunc
	closers []func() error // run last to first
	once    sync.Once
	err     error
}

func openMeta(cfg config) (*store.DB, *keys.Ring, error) {
	if err := os.MkdirAll(cfg.data, 0o700); err != nil {
		return nil, nil, err
	}
	db, err := store.Open(cfg.metaDB())
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", cfg.metaDB(), err)
	}
	ring, err := keys.Open(cfg.rootKeyFile, db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return db, ring, nil
}

// lockData makes sure that only one server uses a data directory.
func lockData(dir string) (unlock func() error, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another lensd is using %s", dir)
	}
	return f.Close, nil
}

func newServer(cfg config) (_ *server, err error) {
	s := &server{stop: func() {}}
	defer func() {
		if err != nil {
			_ = s.close()
		}
	}()
	unlock, err := lockData(cfg.data)
	if err != nil {
		return nil, err
	}
	s.closers = append(s.closers, unlock)
	leftovers, _ := filepath.Glob(filepath.Join(cfg.data, backupPrefix+"*"))
	for _, dir := range leftovers { // of backups that were killed
		if err := os.RemoveAll(dir); err != nil {
			return nil, err
		}
	}
	db, ring, err := openMeta(cfg)
	if err != nil {
		return nil, err
	}
	s.closers = append(s.closers, db.Close)
	eo := engine.Options{
		Dir: cfg.data, Keys: ring, WALKey: ring.WALKey(), DB: db, MemoryMB: cfg.queryMemoryMB, Threads: cfg.queryThreads, Logger: slog.Default(),
	}
	if cfg.bucket != nil {
		eo.Remote, eo.LocalBytes = cfg.bucket, cfg.localBytes
	}
	eng, err := engine.Open(context.Background(), eo)
	if err != nil {
		return nil, fmt.Errorf("open the log storage: %w", err)
	}
	s.closers = append(s.closers, eng.Close)

	// Identity starts erasing deleted orgs right away, but the API that does it is built from
	// identity. Until then the erasure waits.
	ready := make(chan struct{})
	ic := cfg.identity(db, ring)
	ic.OnOrgDeleted = func(ctx context.Context, orgID string) error {
		select {
		case <-ready:
			// First, because the last bill needs the usage.
			if err := s.billing.DeleteOrg(ctx, orgID); err != nil {
				return err
			}
			return s.api.DeleteOrg(ctx, orgID)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	users, err := identity.New(ic)
	if err != nil {
		return nil, err
	}
	s.users = users
	s.closers = append(s.closers, func() error { users.Close(); return nil })

	monitors, err := monitor.New(monitor.Deps{DB: db, Engine: eng, Identity: users, Sealer: ring, SecretKey: ring.MAC("monitor/webhook"), Origin: cfg.origin})
	if err != nil {
		return nil, err
	}
	bd := billing.Deps{
		DB: db, Identity: users, WebhookSecret: cfg.stripeWebhookSecret, Origin: cfg.origin,
		Usage: func(ctx context.Context, orgID, period string) (int64, error) {
			return s.api.UsedBytes(ctx, orgID, period)
		},
		Changed: func(orgID string) { s.api.PlanChanged(orgID) },
	}
	var plan func(context.Context, string) (*core.Plan, error)
	if cfg.stripeKey != "" {
		bd.Stripe = &billing.Stripe{Key: cfg.stripeKey, BaseURL: cfg.stripeURL}
		plan = func(ctx context.Context, orgID string) (*core.Plan, error) { return s.billing.Limits(ctx, orgID) }
	}
	if s.billing, err = billing.New(bd); err != nil {
		return nil, err
	}
	s.api, err = api.New(api.Deps{
		Engine: eng, Identity: users, DB: db, Monitors: monitors, Unlimited: users.Unlimited, Plan: plan, ClientIP: users.ClientIP,
		Config: api.Config{FreeIngestBytes: cfg.freeIngestBytes, FreeRetentionDays: cfg.freeRetentionDays, FreeDatasets: cfg.freeDatasets, MaxDiskBytes: cfg.maxDiskBytes},
	})
	if err != nil {
		return nil, err
	}
	close(ready)
	s.closers = append(s.closers, s.api.Close)
	ui, err := webui.New(cfg.origin)
	if err != nil {
		return nil, err
	}
	s.mux = routes(s.api, users, s.billing, ui, mcp.New(mcp.Deps{API: s.api, Identity: users, Origin: cfg.origin, Version: buildVersion()}))
	s.handler = s.api.Handler(s.mux)

	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	s.jobs.Go(func() { monitors.Run(ctx) })
	s.jobs.Go(func() { s.api.Run(ctx) })
	s.jobs.Go(func() { s.billing.Run(ctx) })
	return s, nil
}

func routes(a *api.API, users core.Identity, bills *billing.Service, ui *webui.UI, mcpHandler http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	users.Routes(mux)
	bills.Routes(mux)
	a.Routes(mux)
	mux.Handle("/mcp", mcpHandler)
	ui.Routes(mux)
	return mux
}

// close stops the jobs and closes every part. The HTTP server must be down by then.
func (s *server) close() error {
	s.once.Do(func() {
		s.stop()
		s.jobs.Wait()
		for i := len(s.closers) - 1; i >= 0; i-- {
			s.err = errors.Join(s.err, s.closers[i]())
		}
	})
	return s.err
}

func serve(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	httpx.PublicOrigin = cfg.origin
	if cfg.mailMode == "log" && strings.HasPrefix(cfg.origin, "https://") {
		slog.Warn("LENS_MAIL_MODE is log: mails, including sign-in codes, are printed here and not sent")
	}
	s, err := newServer(cfg)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return errors.Join(err, s.close())
	}
	srv := httpServer(s.handler)
	failed := make(chan error, 1)
	go func() {
		if cfg.tlsCert != "" {
			failed <- srv.ServeTLS(l, cfg.tlsCert, cfg.tlsKey)
			return
		}
		failed <- srv.Serve(l)
	}()
	slog.Info("lensd is ready", "version", buildVersion(), "listen", l.Addr().String(), "origin", cfg.origin, "data", cfg.data)

	select {
	case err = <-failed:
		err = fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	s.api.CloseTails() // they would keep Shutdown waiting
	stopping, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if serr := srv.Shutdown(stopping); serr != nil {
		slog.Warn("some requests did not finish in time", "error", serr)
		_ = srv.Close()
	}
	return errors.Join(err, s.close())
}

func httpServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute, // 50 MB at about 4 Mbit/s
		WriteTimeout:      5 * time.Minute, // tails set their own
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(quietLog{}, "", 0),
		TLSConfig: &tls.Config{
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256},
		},
	}
}

// quietLog keeps net/http's lines about broken connections at debug level.
type quietLog struct{}

func (quietLog) Write(b []byte) (int, error) {
	slog.Debug("http", "message", strings.TrimSpace(string(b)))
	return len(b), nil
}

func healthcheck(ctx context.Context) error {
	cfg, _ := loadConfig() // only the listen address matters here
	host, port, err := net.SplitHostPort(cfg.listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/healthz"}
	client := &http.Client{Timeout: 8 * time.Second}
	if cfg.tlsCert != "" {
		u.Scheme = "https"
		// The certificate names the public host, not this address, and the answer holds nothing secret.
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("not healthy: %s", res.Status)
	}
	return nil
}

// explain turns an error meant for API callers into one line for the terminal.
func explain(err error) error {
	var e *core.Error
	if errors.As(err, &e) {
		return errors.New(strings.TrimSpace(e.Message + " " + e.Hint))
	}
	return err
}
