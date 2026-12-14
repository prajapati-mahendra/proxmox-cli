package remote

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"

	cryptossh "golang.org/x/crypto/ssh"
)

type sshGuest struct {
	client *cryptossh.Client
}

// dialSSH makes one SSH connection attempt. The host key is not verified: a new VM has no
// known host key yet, the same assumption as the --ssh-check.
func dialSSH(ctx context.Context, o Options) (Guest, error) {
	auth, err := sshAuth(o)
	if err != nil {
		return nil, err
	}
	port := o.Port
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(o.Host, strconv.Itoa(port))
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	cfg := &cryptossh.ClientConfig{
		User:            o.Username,
		Auth:            []cryptossh.AuthMethod{auth},
		HostKeyCallback: cryptossh.InsecureIgnoreHostKey(), //nolint:gosec // see the comment above
		Timeout:         attemptTimeout,
	}
	c, chans, reqs, err := cryptossh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ssh login as %q: %w", o.Username, err)
	}
	return &sshGuest{client: cryptossh.NewClient(c, chans, reqs)}, nil
}

// sshAuth returns the login method: a public key when PrivateKeyPath is set, else a password.
func sshAuth(o Options) (cryptossh.AuthMethod, error) {
	if o.PrivateKeyPath != "" {
		data, err := os.ReadFile(o.PrivateKeyPath)
		if err != nil {
			return nil, fmt.Errorf("read private key: %w", err)
		}
		signer, err := cryptossh.ParsePrivateKey(data)
		if err != nil {
			return nil, fmt.Errorf("parse private key %s (encrypted keys are not supported): %w", o.PrivateKeyPath, err)
		}
		return cryptossh.PublicKeys(signer), nil
	}
	if o.Password == "" {
		return nil, errors.New("ssh: no password or private key to log in with")
	}
	return cryptossh.Password(o.Password), nil
}

// Run executes command through the guest's shell and returns its output and exit code.
func (g *sshGuest) Run(ctx context.Context, command string) (Result, error) {
	s, err := g.client.NewSession()
	if err != nil {
		return Result{}, err
	}
	defer s.Close()
	var out, errOut bytes.Buffer
	s.Stdout = &out
	s.Stderr = &errOut
	stop := closeOnDone(ctx, s)
	defer stop()
	res := Result{}
	runErr := s.Run(command)
	res.Stdout, res.Stderr = out.String(), errOut.String()
	if runErr == nil {
		return res, nil
	}
	var exitErr *cryptossh.ExitError
	if errors.As(runErr, &exitErr) {
		res.ExitCode = exitErr.ExitStatus()
		return res, nil
	}
	return res, runErr
}

// Upload writes data to path on the guest with SCP, so the file is copied from tpx's side. It
// uses the SCP sink protocol: the guest runs "scp -t", which must exist on the guest.
func (g *sshGuest) Upload(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	s, err := g.client.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	stop := closeOnDone(ctx, s)
	defer stop()

	stdin, err := s.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := s.StdoutPipe()
	if err != nil {
		return err
	}
	var errOut bytes.Buffer
	s.Stderr = &errOut
	dir, name := path.Split(p)
	if dir == "" {
		dir = "."
	}
	if err := s.Start("scp -t -- " + shellQuote(strings.TrimSuffix(dir, "/"))); err != nil {
		return err
	}
	r := bufio.NewReader(stdout)
	if err := scpAck(r); err != nil {
		return fmt.Errorf("scp %s: %w", p, err)
	}
	if _, err := fmt.Fprintf(stdin, "C%04o %d %s\n", uint32(mode.Perm()), len(data), name); err != nil {
		return err
	}
	if err := scpAck(r); err != nil {
		return fmt.Errorf("scp %s: %w", p, err)
	}
	if _, err := stdin.Write(data); err != nil {
		return err
	}
	if _, err := stdin.Write([]byte{0}); err != nil {
		return err
	}
	if err := scpAck(r); err != nil {
		return fmt.Errorf("scp %s: %w", p, err)
	}
	stdin.Close()
	if err := s.Wait(); err != nil {
		return fmt.Errorf("scp %s: %w: %s", p, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// scpAck reads one SCP acknowledgement. 0 is OK. 1 and 2 are errors followed by a message line.
func scpAck(r *bufio.Reader) error {
	b, err := r.ReadByte()
	if err != nil {
		return err
	}
	switch b {
	case 0:
		return nil
	case 1, 2:
		msg, _ := r.ReadString('\n')
		return errors.New(strings.TrimSpace(msg))
	default:
		return fmt.Errorf("unexpected scp reply %d", b)
	}
}

// Close ends the SSH connection.
func (g *sshGuest) Close() error {
	return g.client.Close()
}

// closeOnDone closes the session when ctx ends, which unblocks a pending run. The returned
// function stops the watcher once the operation has finished.
func closeOnDone(ctx context.Context, s *cryptossh.Session) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
