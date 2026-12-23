// Command lens is the Lens command line client.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/yvescomputer/lens/internal/core"
)

// version is set by release builds with -ldflags "-X main.version=v1.2.3".
var version = ""

const defaultURL = "https://lens.yves.computer"

// Exit codes. They are part of the documented interface.
const (
	exitOK      = 0
	exitFailure = 1   // network trouble, server error, or a local error
	exitUsage   = 2   // wrong command, flag or argument
	exitAuth    = 3   // not logged in, or the token may not do this
	exitRequest = 4   // the server rejected the request: bad query, unknown dataset
	exitLimit   = 5   // rate limit or quota
	exitSignal  = 130 // interrupted
)

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

// app carries everything a command touches outside its arguments, so tests can replace it.
type app struct {
	in       io.Reader
	out, err io.Writer
	outTTY   bool
	errTTY   bool
	width    int
	getenv   func(string) string
	json     bool
	url      string
	token    string
	org      string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second Ctrl-C ends the program at once
	a := &app{in: os.Stdin, out: os.Stdout, err: os.Stderr, getenv: os.Getenv,
		outTTY: term.IsTerminal(int(os.Stdout.Fd())), errTTY: term.IsTerminal(int(os.Stderr.Fd())), width: 120}
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		a.width = w
	}
	os.Exit(a.run(ctx, os.Args[1:]))
}

func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.help(a.out)
		return exitOK
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		if len(rest) > 0 {
			if c := find(rest[0]); c != nil {
				a.commandHelp(a.out, c)
				return exitOK
			}
			return a.fail(usagef("unknown command %q", rest[0]))
		}
		a.help(a.out)
		return exitOK
	case "version", "-v", "--version":
		fmt.Fprintln(a.out, "lens "+buildVersion())
		return exitOK
	}
	c := find(name)
	if c == nil {
		return a.fail(usagef("unknown command %q%s", name, suggest(name)))
	}
	err := c.run(a, ctx, rest)
	if errors.Is(err, flag.ErrHelp) {
		a.commandHelp(a.out, c)
		return exitOK
	}
	if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)) {
		return exitSignal
	}
	return a.fail(err)
}

// fail prints err for people, or as {"error":{...}} with --json, and picks the exit code.
func (a *app) fail(err error) int {
	if err == nil {
		return exitOK
	}
	var seen reported
	var usage usageError
	if errors.As(err, &usage) {
		a.printError(&core.Error{Code: "usage", Message: usage.msg, Hint: "Run lens help."})
		return exitUsage
	}
	e := asError(err)
	if !errors.As(err, &seen) {
		a.printError(e)
	}
	switch {
	case e.Status == 429 || e.Status == 507 || slices.Contains([]string{"quota_exceeded", "dataset_limit", "limit_reached"}, e.Code):
		return exitLimit
	case e.Status == 401 || e.Status == 403:
		return exitAuth
	case e.Status >= 400 && e.Status < 500:
		return exitRequest
	}
	return exitFailure
}

func (a *app) printError(e *core.Error) {
	if a.json {
		writeJSON(a.err, map[string]any{"error": e})
		return
	}
	fmt.Fprintf(a.err, "%s %s\n", a.style(a.errTTY, red, "error:"), printable(e.Message))
	if e.Hint != "" {
		fmt.Fprintf(a.err, "%s %s\n", a.style(a.errTTY, dim, "hint: "), printable(e.Hint))
	}
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

type command struct {
	name     string
	args     string
	summary  string
	examples string
	subs     []string
	run      func(*app, context.Context, []string) error
	flags    func(*flag.FlagSet)
}

// commands is filled in init to avoid an initialisation cycle with help and completion.
var commands []*command

func find(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

func suggest(name string) string {
	for _, c := range commands {
		if strings.HasPrefix(c.name, name) || (len(name) > 2 && strings.HasPrefix(name, c.name[:3])) {
			return fmt.Sprintf(", did you mean %q?", c.name)
		}
	}
	return ""
}

func (a *app) help(w io.Writer) {
	fmt.Fprint(w, "lens: search and send logs from the terminal\n\nUsage: lens <command> [arguments] [flags]\n\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-11s %s\n", c.name, c.summary)
	}
	fmt.Fprint(w, `
Global flags, after the command:
  --json       JSON output (default when stdout is not a terminal)
  --url URL    server, default $LENS_URL or `+defaultURL+`

Environment: LENS_TOKEN, LENS_URL, LENS_ORG, NO_COLOR
Exit codes:  0 ok, 1 network or server failure, 2 usage, 3 not logged in or not allowed,
             4 request rejected (bad query, unknown dataset), 5 rate limit or quota, 130 interrupted

Run lens help <command> for flags and examples.
`)
}

func (a *app) commandHelp(w io.Writer, c *command) {
	fmt.Fprintf(w, "%s\n\nUsage: lens %s %s\n", c.summary, c.name, c.args)
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	if c.flags != nil {
		c.flags(fs)
	}
	n := 0
	fs.VisitAll(func(*flag.Flag) { n++ })
	if n > 0 {
		fmt.Fprint(w, "\nFlags:\n")
		fs.VisitAll(func(f *flag.Flag) {
			kind, usage := flag.UnquoteUsage(f)
			fmt.Fprintf(w, "  %-22s %s", strings.TrimSpace("--"+f.Name+" "+kind), usage)
			if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" && f.DefValue != "[]" {
				fmt.Fprintf(w, " (default %s)", f.DefValue)
			}
			fmt.Fprintln(w)
		})
	}
	if c.examples != "" {
		fmt.Fprintf(w, "\nExamples:\n%s\n", c.examples)
	}
}

// parse reads flags in any position, returns the other arguments and resolves the
// server, token and output mode. fs already holds the command's own flags.
func (a *app) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	fs.BoolVar(&a.json, "json", false, "")
	fs.StringVar(&a.url, "url", "", "")
	fs.StringVar(&a.org, "org", "", "")
	var pos, literal []string
	for i, s := range args {
		if s == "--" {
			args, literal = args[:i], args[i+1:]
			break
		}
	}
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usagef("%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	explicitJSON := false
	fs.Visit(func(f *flag.Flag) { explicitJSON = explicitJSON || f.Name == "json" })
	if !explicitJSON {
		a.json = !a.outTTY
	}
	if err := a.loadCredentials(); err != nil {
		return nil, err
	}
	return append(pos, literal...), nil
}
