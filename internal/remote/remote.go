// Package remote gives tpx a way to run commands in a freshly created VM and to upload files
// into it. Linux guests are reached over SSH, with files sent by SCP. Windows guests are reached
// over WinRM, the same protocol Packer uses. Dial retries until the guest accepts a login, because
// a new VM takes a while to boot.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"
)

// Supported guest operating systems.
const (
	OSLinux   = "linux"
	OSWindows = "windows"
)

// Options describes how to reach a guest.
type Options struct {
	OS       string // OSLinux or OSWindows
	Host     string
	Port     int // 0 picks the default for the OS (22 for SSH; 5985, or 5986 with HTTPS, for WinRM)
	Username string
	// ClientCertPath and ClientKeyPath select WinRM certificate login over HTTPS (Windows only).
	// When set, Password is not sent.
	ClientCertPath string
	ClientKeyPath  string
	// Password is used for password login (the insecure option). It is ignored when a key or
	// certificate is set.
	Password string
	// PrivateKeyPath selects public key login on Linux. Once it is set, Password is not used.
	PrivateKeyPath string
	HTTPS          bool // Windows only: WinRM over HTTPS, certificate not verified
	Timeout        time.Duration
}

// Result is the outcome of one command in the guest.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Guest runs commands in the VM and uploads files into it.
//
// Run passes command to the guest's default shell: sh on Linux, cmd.exe on Windows.
type Guest interface {
	Run(ctx context.Context, command string) (Result, error)
	Upload(ctx context.Context, path string, data []byte, mode fs.FileMode) error
	Close() error
}

// retryInterval is the wait between connection attempts.
const retryInterval = 5 * time.Second

// attemptTimeout bounds one connection attempt, so a hung attempt does not use up the whole wait.
const attemptTimeout = 30 * time.Second

// Dial connects to the guest. It retries until a connection succeeds or o.Timeout elapses.
func Dial(ctx context.Context, o Options) (Guest, error) {
	if o.Host == "" {
		return nil, errors.New("remote: host is empty")
	}
	var attempt func(context.Context, Options) (Guest, error)
	switch o.OS {
	case OSLinux:
		attempt = dialSSH
	case OSWindows:
		attempt = dialWinRM
	default:
		return nil, fmt.Errorf("remote: unsupported OS %q", o.OS)
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		actx, acancel := context.WithTimeout(ctx, attemptTimeout)
		g, err := attempt(actx, o)
		acancel()
		if err == nil {
			return g, nil
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, context.Canceled
			}
			return nil, fmt.Errorf("guest not reachable within %s: %w", timeout, err)
		case <-time.After(retryInterval):
		}
	}
}
