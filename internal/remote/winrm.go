package remote

import (
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/masterzen/winrm"
)

// uploadChunkBytes is the raw size of each upload command. Base64 makes it about 4000 characters,
// which keeps every command well under the cmd.exe command-line limit.
const uploadChunkBytes = 3000

type winrmGuest struct {
	client *winrm.Client
}

// dialWinRM makes one WinRM connection attempt. It runs a short command to confirm that the
// login works, since NewClient itself does not open a connection.
func dialWinRM(ctx context.Context, o Options) (Guest, error) {
	port := o.Port
	if port == 0 {
		port = 5985
		if o.HTTPS {
			port = 5986
		}
	}
	ep := &winrm.Endpoint{
		Host:     o.Host,
		Port:     port,
		HTTPS:    o.HTTPS,
		Insecure: true, // Windows templates usually carry a self-signed WinRM certificate
		Timeout:  attemptTimeout,
	}
	params := *winrm.DefaultParameters
	if o.ClientCertPath != "" {
		// Secure login: the client certificate authenticates over TLS, so no password is sent.
		cert, err := os.ReadFile(o.ClientCertPath)
		if err != nil {
			return nil, fmt.Errorf("read client certificate: %w", err)
		}
		key, err := os.ReadFile(o.ClientKeyPath)
		if err != nil {
			return nil, fmt.Errorf("read client key: %w", err)
		}
		ep.Cert, ep.Key = cert, key
		params.TransportDecorator = func() winrm.Transporter { return &winrm.ClientAuthRequest{} }
	}
	client, err := winrm.NewClientWithParameters(ep, o.Username, o.Password, &params)
	if err != nil {
		return nil, err
	}
	g := &winrmGuest{client: client}
	res, err := g.Run(ctx, "cmd /c echo tpx-ready")
	if err != nil {
		return nil, fmt.Errorf("winrm login as %q: %w", o.Username, err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("winrm login as %q: probe exited %d: %s", o.Username, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return g, nil
}

// Close is a no-op: WinRM opens a fresh HTTP connection for each command.
func (g *winrmGuest) Close() error { return nil }

// Run executes command through cmd.exe on the guest.
func (g *winrmGuest) Run(ctx context.Context, command string) (Result, error) {
	stdout, stderr, code, err := g.client.RunWithContextWithString(ctx, command, "")
	if err != nil {
		return Result{Stdout: stdout, Stderr: stderr, ExitCode: code}, err
	}
	return Result{Stdout: stdout, Stderr: stderr, ExitCode: code}, nil
}

// Upload writes data to path on the guest. WinRM has no file transfer of its own, so the file is
// sent in chunks: each chunk is a PowerShell command that appends base64-decoded bytes. The mode
// is ignored, because Windows files use ACLs rather than mode bits.
func (g *winrmGuest) Upload(ctx context.Context, path string, data []byte, _ fs.FileMode) error {
	for i, cmd := range uploadCommands(path, data) {
		res, err := g.Run(ctx, cmd)
		if err != nil {
			return fmt.Errorf("upload %s (chunk %d): %w", path, i, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("upload %s (chunk %d): exit %d: %s", path, i, res.ExitCode, strings.TrimSpace(res.Stderr))
		}
	}
	return nil
}

// uploadCommands returns the cmd.exe command lines that write data to path, one per chunk.
// The first command creates the file, and the rest append to it. Empty data still creates the file.
func uploadCommands(path string, data []byte) []string {
	quoted := strings.ReplaceAll(path, "'", "''")
	var cmds []string
	if len(data) == 0 {
		cmds = append(cmds, psCommand(fmt.Sprintf("$f=[IO.File]::Open('%s','Create','Write'); $f.Close()", quoted)))
		return cmds
	}
	for off := 0; off < len(data); off += uploadChunkBytes {
		end := min(off+uploadChunkBytes, len(data))
		mode := "Append"
		if off == 0 {
			mode = "Create"
		}
		b64 := base64.StdEncoding.EncodeToString(data[off:end])
		ps := fmt.Sprintf("$f=[IO.File]::Open('%s','%s','Write'); $b=[Convert]::FromBase64String('%s'); $f.Write($b,0,$b.Length); $f.Close()",
			quoted, mode, b64)
		cmds = append(cmds, psCommand(ps))
	}
	return cmds
}

// psCommand wraps a PowerShell script in a cmd.exe command line. The script must not contain
// double quotes.
func psCommand(script string) string {
	return "powershell.exe -NoProfile -NonInteractive -Command \"" + script + "\""
}
