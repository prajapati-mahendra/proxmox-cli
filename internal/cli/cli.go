// Package cli wires the command line to the workflows. It owns flags, usage text, and exit codes.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/prajapati-mahendra/proxmox/internal/auth"
	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/output"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
	"github.com/prajapati-mahendra/proxmox/internal/vm"
)

// Version is the tpx release version printed by the version command.
const Version = "1.0.0"

// Exit codes (spec §10).
const (
	exitOK        = 0
	exitFailure   = 1
	exitUsage     = 2
	exitInterrupt = 130 // 128 + SIGINT(2)
)

const usageText = `tpx: manage Proxmox VMs

Usage:
  tpx auth                                         interactive credential setup
  tpx auth --env <env> --host <host> --username <u> --password <p>
  tpx auth --env <env> --host <host> --token-id <user!tokenname> --secret-id <secret>
  tpx auth --set-default <env>                     set the default environment
  tpx get vm template [-o json|yaml|table]         print the example VM document
  tpx get vm <vmid> [-o json|yaml|table]           show one VM
  tpx create vm -f <file> [-f <file> ...]          create VMs from YAML or JSON files
  tpx create vm -d <dir>                           create VMs from every file in a directory
  tpx delete [--env <env>] <vmid> [<vmid> ...]     delete VMs (asks first)
  tpx delete -f [--env <env>] <vmid> [...]         delete VMs without asking
  tpx version                                      print the tpx version

Environment:
  TPX_HOME (default ~/.config/tpx), TPX_ENV, TPX_HOST,
  TPX_USER, TPX_PASSWORD, TPX_TOKEN_ID, TPX_SECRET_ID,
  TPX_CONFIG, TPX_CLOUD_INIT_USERNAME, TPX_CLOUD_INIT_PASSWORD. See README.md.

Exit codes: 0 success, 1 failure, 2 usage error.
`

// Run executes the command and returns the process exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usageText)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "version":
		fmt.Fprintf(stdout, "tpx version %s\n", Version)
		return exitOK
	case "auth":
		err = runAuth(ctx, args[1:], stdin, stdout, stderr, lookup)
	case "get":
		err = runGet(ctx, args[1:], stdin, stdout, stderr, lookup)
	case "create":
		err = runCreate(ctx, args[1:], stdin, stdout, stderr, lookup)
	case "delete":
		err = runDelete(ctx, args[1:], stdin, stdout, stderr, lookup)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n\n%s", args[0], usageText)
		return exitUsage
	}
	if err == nil {
		return exitOK
	}
	if isTerminal(stderr) {
		fmt.Fprint(stderr, "\r\033[K")
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		fmt.Fprintln(stderr, "interrupted")
		return exitInterrupt
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return exitUsage
	}
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	fmt.Fprintf(stderr, "error: %v\n", err)
	return exitFailure
}

// usageError marks a bad command line. Run exits 2 for it.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usageErr(format string, a ...any) error {
	return usageError{msg: fmt.Sprintf(format, a...)}
}

// stringList is a repeatable flag such as -f.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// parseFlags parses flags that may appear before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func newRuntime(stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) (*vm.Runtime, error) {
	home, err := config.Home(lookup)
	if err != nil {
		return nil, err
	}
	return &vm.Runtime{
		Home:   home,
		Lookup: lookup,
		Factory: func(c proxmox.Connection) (proxmox.API, error) {
			return proxmox.New(c)
		},
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		TTY:    isTerminal(stderr),
		Secret: hiddenPrompt(stdin, stderr),
	}, nil
}

// hiddenPrompt returns a prompt that reads a line with no echo. It is nil when stdin is not a
// terminal, so callers can report that a value must come from the environment instead.
func hiddenPrompt(stdin io.Reader, stderr io.Writer) func(string) (string, error) {
	f, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return nil
	}
	return func(prompt string) (string, error) {
		fmt.Fprint(stderr, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stderr)
		return string(b), err
	}
}

// ---- auth -------------------------------------------------------------------

func runAuth(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) error {
	fs := newFlagSet("auth", stderr)
	env := fs.String("env", "", "environment name")
	setDefault := fs.String("set-default", "", "set the default environment")
	host := fs.String("host", "", "Proxmox host (batch mode; defaults to TPX_HOST or the existing config)")
	username := fs.String("username", "", "user@realm (password auth)")
	password := fs.String("password", "", "password (password auth)")
	tokenID := fs.String("token-id", "", "user!tokenname (token auth)")
	secretID := fs.String("secret-id", "", "token secret (token auth)")
	if _, err := parseFlags(fs, args); err != nil {
		return usageErr("%v", err)
	}
	rt, err := newRuntime(stdin, stdout, stderr, lookup)
	if err != nil {
		return err
	}

	if *setDefault != "" {
		if err := config.ValidateEnv(*setDefault); err != nil {
			return err
		}
		if _, exists, err := config.Load(rt.Home, *setDefault); err != nil {
			return err
		} else if !exists {
			return fmt.Errorf("no config file for env %q at %s; run auth for that env first", *setDefault, config.Path(rt.Home, *setDefault))
		}
		if err := config.SaveDefault(rt.Home, &config.DefaultConfig{DefaultEnv: *setDefault}); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Default environment set to %q\n", *setDefault)
		return nil
	}

	batch := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "username", "password", "token-id", "secret-id":
			batch = true
		}
	})

	if batch {
		if *env == "" {
			return usageErr("auth batch mode needs --env")
		}
		err := auth.Batch(ctx, auth.BatchOptions{
			Home: rt.Home, Env: *env, Host: *host,
			Username: *username, Password: *password,
			TokenID: *tokenID, SecretID: *secretID,
			Lookup: lookup, Factory: rt.Factory,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Credentials for env %q validated and saved to %s\n", *env, config.Path(rt.Home, *env))
		return nil
	}

	name, err := auth.Interactive(ctx, rt.Home, stdin, stderr, readSecret(ctx, stdin), rt.Factory)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Credentials for env %q validated and saved to %s\n", name, config.Path(rt.Home, name))
	return nil
}

// readSecret returns a reader for secrets: no echo on a terminal, a plain line otherwise.
// The read is raced against ctx so Ctrl+C terminates immediately.
func readSecret(ctx context.Context, stdin io.Reader) func(*bufio.Reader) (string, error) {
	f, isFile := stdin.(*os.File)
	tty := isFile && term.IsTerminal(int(f.Fd()))
	return func(r *bufio.Reader) (string, error) {
		type result struct {
			s   string
			err error
		}
		ch := make(chan result, 1)
		go func() {
			if tty {
				b, err := term.ReadPassword(int(f.Fd()))
				ch <- result{string(b), err}
			} else {
				line, err := r.ReadString('\n')
				if err != nil && line == "" {
					ch <- result{"", errors.New("input ended before the secret was given")}
				} else {
					ch <- result{strings.TrimRight(line, "\r\n"), nil}
				}
			}
		}()
		select {
		case <-ctx.Done():
			return "", context.Canceled
		case res := <-ch:
			return res.s, res.err
		}
	}
}

// ---- get --------------------------------------------------------------------

func runGet(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) error {
	if len(args) == 0 || args[0] != "vm" {
		return usageErr("usage: get vm template | get vm <vmid>")
	}
	fs := newFlagSet("get vm", stderr)
	env := fs.String("env", "", "environment name")
	outputFmt := fs.String("o", "", "output format: json, yaml, or table")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return usageErr("%v", err)
	}
	if len(pos) != 1 {
		return usageErr("usage: get vm template | get vm <vmid>")
	}
	if *outputFmt != "" && !output.ValidFormat(*outputFmt) {
		return usageErr("-o must be json, yaml, or table; got %q", *outputFmt)
	}
	rt, err := newRuntime(stdin, stdout, stderr, lookup)
	if err != nil {
		return err
	}

	if pos[0] == "template" {
		format := config.DefaultFormat
		if *outputFmt != "" {
			format = *outputFmt
		} else if name, err := auth.EnvName(*env, rt.Home, lookup); err == nil {
			if f, exists, err := config.Load(rt.Home, name); err != nil {
				return err
			} else if exists {
				format = f.OutputFormat()
			}
		}
		tpl := vm.Template()
		return output.Render(stdout, format, tpl)
	}

	vmid, err := strconv.Atoi(pos[0])
	if err != nil || vmid < 1 {
		return usageErr("VM ID must be a positive integer, got %q", pos[0])
	}
	name, err := auth.EnvName(*env, rt.Home, lookup)
	if err != nil {
		return err
	}
	res, err := auth.Resolve(rt.Home, name, lookup)
	if err != nil {
		return err
	}
	if res.SavedFromEnv {
		fmt.Fprintf(stderr, "Saved environment credentials to %s\n", res.Path)
	}
	format := res.Format
	if *outputFmt != "" {
		format = *outputFmt
	}
	details, err := vm.Get(ctx, rt, name, vmid)
	if err != nil {
		return err
	}
	return output.Render(stdout, format, details)
}

// ---- create -----------------------------------------------------------------

func runCreate(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) error {
	if len(args) == 0 || args[0] != "vm" {
		return usageErr("usage: create vm -f <file> | create vm -d <dir>")
	}
	fs := newFlagSet("create vm", stderr)
	var files, dirs stringList
	fs.Var(&files, "f", "VM definition file (YAML or JSON); repeatable")
	fs.Var(&dirs, "d", "directory of VM definition files; repeatable")
	taskTimeout := fs.Duration("task-timeout", 15*time.Minute, "maximum wait for each Proxmox task")
	sshCheck := fs.Bool("ssh-check", false, "after start, verify SSH login with the cloud-init user and password")
	sshTimeout := fs.Duration("ssh-timeout", 5*time.Minute, "maximum wait for the SSH check")
	userDataUser := fs.String("user-data-user", "", "login user for specs.userdata (SSH or WinRM); required when a document has specs.userdata")
	userDataPassword := fs.String("user-data-password", "", "login password for specs.userdata; only used when the document selects password login (asked for in a terminal if omitted)")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return usageErr("%v", err)
	}
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	if len(files) == 0 && len(dirs) == 0 {
		return usageErr("create vm needs -f <file> or -d <dir>")
	}
	rt, err := newRuntime(stdin, stdout, stderr, lookup)
	if err != nil {
		return err
	}
	return vm.Create(ctx, rt, files, dirs, vm.CreateOptions{
		TaskTimeout:      *taskTimeout,
		SSHCheck:         *sshCheck,
		SSHTimeout:       *sshTimeout,
		UserDataUser:     *userDataUser,
		UserDataPassword: *userDataPassword,
	})
}

// ---- delete -----------------------------------------------------------------

func runDelete(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookup func(string) string) error {
	fs := newFlagSet("delete", stderr)
	force := fs.Bool("f", false, "delete without confirmation")
	env := fs.String("env", "", "environment name (or TPX_ENV)")
	taskTimeout := fs.Duration("task-timeout", 15*time.Minute, "maximum wait for each Proxmox task")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return usageErr("%v", err)
	}
	if len(pos) == 0 {
		return usageErr("usage: delete [-f] [--env <env>] <vmid> [<vmid> ...]")
	}
	ids := make([]int, 0, len(pos))
	for _, p := range pos {
		id, err := strconv.Atoi(p)
		if err != nil || id < 1 {
			return usageErr("VM ID must be a positive integer, got %q", p)
		}
		ids = append(ids, id)
	}
	rt, err := newRuntime(stdin, stdout, stderr, lookup)
	if err != nil {
		return err
	}
	name, err := auth.EnvName(*env, rt.Home, lookup)
	if err != nil {
		return err
	}
	return vm.Delete(ctx, rt, name, ids, vm.DeleteOptions{Force: *force, TaskTimeout: *taskTimeout})
}
