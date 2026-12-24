// Command lensd is the Lens server: API, MCP, web app and docs on one origin.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/yvescomputer/lens/internal/billing"
	"github.com/yvescomputer/lens/internal/identity"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/store"
)

// version is set by release builds with -ldflags "-X main.version=v1.2.3".
var version = ""

const usage = `Usage: lensd [command]

  serve                              run the server (default)
  keygen <file>                      create a root key file
  user create --email <address> [--name <name>] [--password-stdin]
                                     create a verified account
  check-bucket                       try the object storage of the LENS_S3 settings
  backup <file>                      write an encrypted snapshot while the server runs, "-" for stdout
  backup --to-bucket                 write it to the object storage, which keeps the last 14 days
  restore <file>                     unpack a snapshot into an empty LENS_DATA, "-" for stdin
  rotate-key <new file>              move every key to a new root key; stop the server first
  stripe-setup                       create the paid plans in the Stripe account of LENS_STRIPE_KEY
  healthcheck                        exit 0 when the server at LENS_LISTEN is healthy
  version                            print the version

Settings come from the environment. See docs/site/self-hosting.md.
`

func main() {
	syscall.Umask(0o077) // every file belongs to this user alone
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if args[0] == "serve" && len(args) == 1 {
		context.AfterFunc(ctx, stop) // a second signal ends the process at once
		if err := serve(ctx); err != nil {
			slog.Error("lensd stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := command(ctx, args, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "lensd:", err)
		if errors.Is(err, errUsage) {
			fmt.Fprint(os.Stderr, "\n", usage)
			os.Exit(2)
		}
		os.Exit(1)
	}
}

var errUsage = errors.New("unknown command or wrong arguments")

func command(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	switch name := args[0]; {
	case name == "keygen" && len(args) == 2:
		if err := keys.Generate(args[1]); err != nil {
			return err
		}
		fmt.Fprintf(out, "Wrote a new root key to %s. Keep a copy somewhere safe: without it the logs cannot be read.\n", args[1])
		return nil
	case name == "user" && len(args) >= 2 && args[1] == "create":
		return createUser(ctx, args[2:], in, out)
	case name == "check-bucket" && len(args) == 1:
		return checkBucket(ctx, out)
	case name == "backup" && len(args) == 2 && args[1] == "--to-bucket":
		return backupToBucket(ctx, time.Now(), out)
	case name == "backup" && len(args) == 2:
		return backupTo(ctx, args[1], out)
	case name == "restore" && len(args) == 2:
		return restoreFrom(ctx, args[1], in)
	case name == "rotate-key" && len(args) == 2:
		return rotateKey(ctx, args[1], out)
	case name == "stripe-setup" && len(args) == 1:
		key, origin := strings.TrimSpace(os.Getenv("LENS_STRIPE_KEY")), strings.TrimRight(strings.TrimSpace(os.Getenv("LENS_ORIGIN")), "/")
		if key == "" || !strings.HasPrefix(origin, "https://") {
			return errors.New("set LENS_STRIPE_KEY and the public LENS_ORIGIN, such as https://lens.example.com")
		}
		return billing.Setup(ctx, &billing.Stripe{Key: key}, origin, out)
	case name == "healthcheck" && len(args) == 1:
		return healthcheck(ctx)
	case (name == "version" || name == "--version") && len(args) == 1:
		fmt.Fprintln(out, buildVersion())
		return nil
	case (name == "help" || name == "-h" || name == "--help") && len(args) == 1:
		fmt.Fprint(out, usage)
		return nil
	}
	return errUsage
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return "dev-" + s.Value[:12]
			}
		}
	}
	return "dev"
}

func createUser(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	f := flag.NewFlagSet("user create", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	email := f.String("email", "", "")
	name := f.String("name", "", "")
	fromStdin := f.Bool("password-stdin", false, "")
	if err := f.Parse(args); err != nil || *email == "" || f.NArg() > 0 {
		return errUsage
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	password, err := readPassword(in, *fromStdin)
	if err != nil {
		return err
	}
	db, ring, err := openMeta(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	ic := cfg.identity(db, ring)
	// Only a running server can erase the data of deleted orgs. Refusing leaves that job to it.
	ic.OnOrgDeleted = func(context.Context, string) error { return errors.New("left to the server") }
	users, err := identity.New(ic)
	if err != nil {
		return err
	}
	defer users.Close()
	userID, orgID, err := users.CreateVerifiedUser(ctx, *email, *name, password)
	if err != nil {
		return explain(err)
	}
	fmt.Fprintf(out, "Created %s with user %s and org %s. Sign in at %s/login.\n", *email, userID, orgID, cfg.origin)
	return nil
}

func readPassword(in io.Reader, fromStdin bool) (string, error) {
	if fromStdin {
		b, err := io.ReadAll(io.LimitReader(in, 4096))
		return strings.TrimRight(string(b), "\r\n"), err
	}
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return "", errors.New("there is no terminal to ask for the password; pipe it in with --password-stdin")
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	first, err := ask("Password (at least 12 characters): ")
	if err != nil {
		return "", err
	}
	if second, err := ask("Again: "); err != nil || second != first {
		return "", errors.Join(err, errors.New("the passwords do not match"))
	}
	return first, nil
}

func rotateKey(ctx context.Context, newFile string, out io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if inside(cfg.data, newFile) {
		return errors.New("the new key file must be outside LENS_DATA")
	}
	unlock, err := lockData(cfg.data)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := store.Open(cfg.metaDB())
	if err != nil {
		return err
	}
	defer db.Close()
	if err := keys.Rotate(ctx, db, cfg.rootKeyFile, newFile); err != nil {
		return err
	}
	fmt.Fprintf(out, "All keys now belong to %s. Set LENS_ROOT_KEY_FILE to it and start the server. Older backups still need the old key.\n", newFile)
	return nil
}
