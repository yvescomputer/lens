package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/yvescomputer/lens/internal/identity"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/objects"
	"github.com/yvescomputer/lens/internal/store"
)

type config struct {
	data, rootKeyFile, listen, origin string
	tlsCert, tlsKey                   string
	signups                           string
	unlimitedEmails, trustedProxies   []string
	mailMode, mailFrom                string
	awsRegion, sesConfigurationSet    string
	freeIngestBytes, maxDiskBytes     int64
	freeRetentionDays, freeDatasets   int
	queryMemoryMB, queryThreads       int
	bucket                            *objects.Bucket // nil without object storage
	localBytes                        int64
	stripeKey, stripeWebhookSecret    string
	stripeURL                         string // tests only
}

func loadConfig() (config, error) {
	var errs []error
	text := func(key, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	number := func(key string, fallback, low float64) float64 {
		s := text(key, "")
		if s == "" {
			return fallback
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || n < low || n > 1e9 {
			errs = append(errs, fmt.Errorf("%s=%q must be a number of at least %v", key, s, low))
			return fallback
		}
		return n
	}
	list := func(key string) []string {
		return strings.FieldsFunc(os.Getenv(key), func(r rune) bool { return r == ',' || r == ' ' })
	}
	c := config{
		data:                text("LENS_DATA", "data"),
		listen:              text("LENS_LISTEN", "127.0.0.1:8080"),
		origin:              strings.TrimRight(text("LENS_ORIGIN", "http://localhost:8080"), "/"),
		tlsCert:             text("LENS_TLS_CERT", ""),
		tlsKey:              text("LENS_TLS_KEY", ""),
		signups:             text("LENS_SIGNUPS", "open"),
		unlimitedEmails:     list("LENS_UNLIMITED_EMAILS"),
		trustedProxies:      list("LENS_TRUSTED_PROXIES"),
		mailMode:            text("LENS_MAIL_MODE", "log"),
		mailFrom:            text("LENS_MAIL_FROM", ""),
		awsRegion:           text("AWS_REGION", ""),
		sesConfigurationSet: text("LENS_SES_CONFIGURATION_SET", ""),
		freeIngestBytes:     int64(number("LENS_FREE_INGEST_GB", 5, 0) * 1e9),
		freeRetentionDays:   int(number("LENS_FREE_RETENTION_DAYS", 30, 1)),
		freeDatasets:        int(number("LENS_FREE_DATASETS", 20, 1)),
		maxDiskBytes:        int64(number("LENS_MAX_DISK_GB", 60, 0) * 1e9),
		stripeKey:           text("LENS_STRIPE_KEY", ""),
		stripeWebhookSecret: text("LENS_STRIPE_WEBHOOK_SECRET", ""),
		queryMemoryMB:       int(number("LENS_QUERY_MEMORY_MB", 2048, 64)),
		queryThreads:        int(number("LENS_QUERY_THREADS", float64(max(1, runtime.GOMAXPROCS(0)/2)), 1)),
	}
	c.rootKeyFile = text("LENS_ROOT_KEY_FILE", "")
	if c.rootKeyFile == "" {
		errs = append(errs, errors.New("LENS_ROOT_KEY_FILE is not set; create a key with: lensd keygen <file>"))
	} else if inside(c.data, c.rootKeyFile) {
		errs = append(errs, errors.New("LENS_ROOT_KEY_FILE must be outside LENS_DATA, or a copy of the data would include its key"))
	}
	if (c.stripeKey == "") != (c.stripeWebhookSecret == "") {
		errs = append(errs, errors.New("LENS_STRIPE_KEY and LENS_STRIPE_WEBHOOK_SECRET belong together"))
	}
	s3 := objects.Config{
		Endpoint: text("LENS_S3_ENDPOINT", ""), Bucket: text("LENS_S3_BUCKET", ""), Region: text("LENS_S3_REGION", "auto"),
		AccessKey: text("LENS_S3_ACCESS_KEY", ""), SecretKey: text("LENS_S3_SECRET_KEY", ""),
	}
	if s3.Endpoint+s3.Bucket+s3.AccessKey+s3.SecretKey != "" {
		var err error
		if c.bucket, err = objects.New(s3); err != nil {
			errs = append(errs, fmt.Errorf("LENS_S3_ENDPOINT, LENS_S3_BUCKET, LENS_S3_REGION, LENS_S3_ACCESS_KEY and LENS_S3_SECRET_KEY belong together: %w", err))
		}
		if c.localBytes = int64(number("LENS_LOCAL_GB", 20, 1) * 1e9); c.maxDiskBytes > 0 && c.localBytes > c.maxDiskBytes/2 {
			errs = append(errs, errors.New("LENS_LOCAL_GB can be at most half of LENS_MAX_DISK_GB, so that there is room for new logs while the object storage is down"))
		}
	}
	if (c.tlsCert == "") != (c.tlsKey == "") {
		errs = append(errs, errors.New("LENS_TLS_CERT and LENS_TLS_KEY belong together"))
	}
	return c, errors.Join(errs...)
}

func inside(dir, file string) bool {
	d, err1 := filepath.Abs(dir)
	f, err2 := filepath.Abs(file)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(d, f)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (c config) metaDB() string { return filepath.Join(c.data, metaFile) }

func (c config) identity(db *store.DB, ring *keys.Ring) identity.Config {
	return identity.Config{
		DB: db, Keys: ring, Origin: c.origin, Signups: c.signups, UnlimitedEmails: c.unlimitedEmails, TrustedProxies: c.trustedProxies,
		MailMode: c.mailMode, MailFrom: c.mailFrom, AWSRegion: c.awsRegion, SESConfigurationSet: c.sesConfigurationSet,
	}
}
