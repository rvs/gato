// Package cli implements the gaggictl command line.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"gaggictl/gaggimate"
)

// Version is set at build time via -ldflags.
var Version = "dev"

// Exit codes.
const (
	ExitOK          = 0
	ExitFailure     = 1 // generic failure (network, device error)
	ExitUsage       = 2 // bad arguments
	ExitTimeout     = 3 // a wait/watch/request timed out
	ExitVerify      = 4 // command ran but the device did not reach the requested state
	ExitRefused     = 5 // safety refusal: missing --yes or precondition not met
	ExitInterrupted = 130
)

const defaultHost = "192.168.86.158"

// ExitError carries an exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func usageErr(f string, a ...any) error {
	return &ExitError{ExitUsage, fmt.Errorf(f, a...)}
}
func refuse(f string, a ...any) error {
	return &ExitError{ExitRefused, fmt.Errorf(f, a...)}
}
func verifyErr(f string, a ...any) error {
	return &ExitError{ExitVerify, fmt.Errorf(f, a...)}
}
func timeoutErr(f string, a ...any) error {
	return &ExitError{ExitTimeout, fmt.Errorf(f, a...)}
}

// App holds global options and I/O.
type App struct {
	Out, Err io.Writer
	In       io.Reader
	IsTTY    bool // stdin is interactive (enables confirm prompts)

	Host    string
	Timeout time.Duration
	JSON    bool
	Yes     bool
	Quiet   bool

	// PollInterval for HTTP polling loops (tests shorten it).
	PollInterval time.Duration
	// VerifyWait bounds how long state changes are polled for verification.
	VerifyWait time.Duration

	client *gaggimate.Client
}

type command struct {
	name    string
	summary string
	usage   string
	run     func(ctx context.Context, a *App, args []string) error
}

var commands []*command

func register(c *command) { commands = append(commands, c) }

func findCommand(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

// Run executes the CLI and returns an exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader, isTTY bool) int {
	return run(ctx, args, stdout, stderr, stdin, isTTY, 2*time.Second)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader, isTTY bool, poll time.Duration) int {
	a := &App{Out: stdout, Err: stderr, In: stdin, IsTTY: isTTY, PollInterval: poll, VerifyWait: 5 * time.Second}
	if poll < time.Second {
		a.VerifyWait = 25 * poll // tests
	}
	a.Host = os.Getenv("GAGGIMATE_HOST")
	if a.Host == "" {
		a.Host = defaultHost
	}
	a.Timeout = 10 * time.Second
	if v := os.Getenv("GAGGIMATE_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			a.Timeout = d
		}
	}

	// Global flags may appear before the command name.
	gfs := a.newFlags("gaggictl")
	gfs.Usage = func() { a.usage() }
	if err := gfs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	rest := gfs.Args()
	if len(rest) == 0 {
		a.usage()
		return ExitUsage
	}
	name := rest[0]
	if name == "help" {
		if len(rest) > 1 {
			if c := findCommand(rest[1]); c != nil {
				fmt.Fprintf(a.Out, "%s - %s\n\n%s\n", c.name, c.summary, c.usage)
				return ExitOK
			}
		}
		a.usage()
		return ExitOK
	}
	c := findCommand(name)
	if c == nil {
		fmt.Fprintf(a.Err, "gaggictl: unknown command %q (see gaggictl help)\n", name)
		return ExitUsage
	}
	err := c.run(ctx, a, rest[1:])
	return a.finish(c, err)
}

func (a *App) finish(c *command, err error) int {
	if err == nil {
		return ExitOK
	}
	if errors.Is(err, flag.ErrHelp) {
		return ExitOK
	}
	code := exitCode(err)
	var se *silentErr
	if errors.As(err, &se) {
		return code // already reported
	}
	if a.JSON {
		b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error(), "exitCode": code, "command": c.name})
		fmt.Fprintln(a.Out, string(b))
	}
	fmt.Fprintf(a.Err, "gaggictl %s: %v\n", c.name, err)
	if code == ExitUsage {
		fmt.Fprintf(a.Err, "\nusage:\n%s\n", c.usage)
	}
	return code
}

func (a *App) usage() {
	w := a.Out
	fmt.Fprintf(w, "gaggictl %s - control a GaggiMate espresso machine\n\n", Version)
	fmt.Fprintln(w, "usage: gaggictl [global flags] <command> [args] [flags]")
	fmt.Fprintln(w, "\ncommands:")
	cs := append([]*command(nil), commands...)
	sort.Slice(cs, func(i, j int) bool { return cs[i].name < cs[j].name })
	for _, c := range cs {
		fmt.Fprintf(w, "  %-10s %s\n", c.name, c.summary)
	}
	fmt.Fprintln(w, `
global flags (accepted anywhere):
  --host HOST      device host/IP (env GAGGIMATE_HOST, default `+defaultHost+`)
  --timeout DUR    per network operation timeout (default 10s)
  --json           machine-readable JSON output on stdout
  --yes, -y        confirm actions that run the pump or heat the boiler
  --quiet, -q      suppress progress output on stderr

exit codes: 0 ok, 1 error, 2 usage, 3 timeout, 4 verification failed,
            5 refused (needs --yes / precondition), 130 interrupted

Run 'gaggictl help <command>' for details.`)
}

// newFlags makes a FlagSet that also understands the global flags.
func (a *App) newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.Host, "host", a.Host, "device host")
	fs.DurationVar(&a.Timeout, "timeout", a.Timeout, "network timeout")
	fs.BoolVar(&a.JSON, "json", a.JSON, "JSON output")
	fs.BoolVar(&a.Yes, "yes", a.Yes, "confirm")
	fs.BoolVar(&a.Yes, "y", a.Yes, "confirm")
	fs.BoolVar(&a.Quiet, "quiet", a.Quiet, "quiet")
	fs.BoolVar(&a.Quiet, "q", a.Quiet, "quiet")
	return fs
}

// parse parses flags interspersed with positional args.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageErr("%v", err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// Client returns the HTTP client.
func (a *App) Client() *gaggimate.Client {
	if a.client == nil || a.client.Host != a.Host {
		a.client = gaggimate.NewClient(a.Host, a.Timeout)
	}
	a.client.Timeout = a.Timeout
	return a.client
}

// WS dials the WebSocket.
func (a *App) WS(ctx context.Context) (*gaggimate.WS, error) {
	w, err := a.Client().DialWS(ctx)
	if err != nil {
		return nil, err
	}
	w.RequestTimeout = a.Timeout + 5*time.Second
	return w, nil
}

// opCtx bounds a single network operation.
func (a *App) opCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, a.Timeout)
}

// printJSON writes v as indented JSON to stdout.
func (a *App) printJSON(v any) error {
	enc := json.NewEncoder(a.Out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// jsonLine writes v as a single JSON line.
func (a *App) jsonLine(v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintln(a.Out, string(b))
}

func (a *App) outf(f string, args ...any) { fmt.Fprintf(a.Out, f, args...) }

// progress writes to stderr unless --quiet. In --json mode stdout is reserved
// for the JSON result, so progress always goes to stderr.
func (a *App) progress(f string, args ...any) {
	if a.Quiet {
		return
	}
	fmt.Fprintf(a.Err, f, args...)
}

// say prints human output to stdout (or stderr in JSON mode).
func (a *App) say(f string, args ...any) {
	if a.JSON {
		a.progress(f, args...)
		return
	}
	fmt.Fprintf(a.Out, f, args...)
}

func (a *App) warn(f string, args ...any) {
	fmt.Fprintf(a.Err, "warning: "+f, args...)
}

// confirm requires --yes, or an interactive "y" when stdin is a TTY.
// plan describes what will happen and is always printed.
func (a *App) confirm(plan string) error {
	fmt.Fprintf(a.Err, "%s\n", strings.TrimRight(plan, "\n"))
	if a.Yes {
		return nil
	}
	if a.IsTTY && a.In != nil && !a.JSON {
		fmt.Fprint(a.Err, "Proceed? [y/N] ")
		line, _ := bufio.NewReader(a.In).ReadString('\n')
		if s := strings.ToLower(strings.TrimSpace(line)); s == "y" || s == "yes" {
			return nil
		}
		return refuse("aborted by user")
	}
	return refuse("refusing without --yes (this runs the pump or heats the boiler)")
}

// sleepCtx sleeps or returns ctx error.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// capDuration validates a user duration against a hard maximum.
func capDuration(name string, d, max time.Duration) error {
	if d <= 0 {
		return usageErr("--%s must be > 0", name)
	}
	if d > max {
		return usageErr("--%s %s exceeds the maximum of %s", name, d, max)
	}
	return nil
}

func ts(t time.Time) string { return t.Format("15:04:05") }

// shortPoll is the delay between quick verification polls.
func (a *App) shortPoll() time.Duration {
	if a.PollInterval < 400*time.Millisecond {
		return a.PollInterval
	}
	return 400 * time.Millisecond
}

// exitCode maps an error to the process exit code.
func exitCode(err error) int {
	var ee *ExitError
	switch {
	case err == nil:
		return ExitOK
	case errors.As(err, &ee):
		return ee.Code
	case errors.Is(err, context.Canceled):
		return ExitInterrupted
	case errors.Is(err, gaggimate.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return ExitTimeout
	}
	return ExitFailure
}

// addErr marks a JSON result as failed with the error and its exit code.
func addErr(m map[string]any, err error) map[string]any {
	if err != nil {
		m["ok"] = false
		m["error"] = err.Error()
		m["exitCode"] = exitCode(err)
	}
	return m
}
