// Package ssh verifies that a new VM accepts SSH logins (spec §8.3). It is optional and runs
// only when the create command is given --ssh-check.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	cryptossh "golang.org/x/crypto/ssh"
)

// Options describes one check.
type Options struct {
	Host     string
	Port     int // default 22
	User     string
	Password string
	Timeout  time.Duration // total time to wait for SSH and log in
}

// Check waits for the SSH port to accept connections, then logs in with the password.
// Errors never contain the password.
//
// ASSUMPTION(3): the host key is not verified. A freshly cloned VM has no known host key,
// so the check accepts any key. Tighten this if the check must authenticate the host.
func Check(ctx context.Context, o Options) error {
	if o.Host == "" || o.User == "" || o.Password == "" {
		return errors.New("SSH check needs a host, user, and password from cloud-init")
	}
	port := o.Port
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(o.Host, strconv.Itoa(port))
	deadline := time.Now().Add(o.Timeout)

	var conn net.Conn
	var lastErr error
	for {
		d := net.Dialer{Timeout: 5 * time.Second}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn = c
			break
		}
		lastErr = err
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("SSH port on %s not reachable within %s: %s", addr, o.Timeout, redact(lastErr.Error(), o.Password))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	conn.Close()

	cfg := &cryptossh.ClientConfig{
		User:            o.User,
		Auth:            []cryptossh.AuthMethod{cryptossh.Password(o.Password)},
		HostKeyCallback: cryptossh.InsecureIgnoreHostKey(), //nolint:gosec // see ASSUMPTION(3)
		Timeout:         time.Until(deadline),
	}
	client, err := cryptossh.Dial("tcp", addr, cfg)
	if err != nil {
		return fmt.Errorf("login as %q failed: %s", o.User, redact(err.Error(), o.Password))
	}
	client.Close()
	return nil
}

func redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "***")
}
