package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	cryptossh "golang.org/x/crypto/ssh"
)

// fakeSSH is a small SSH server. It answers "scp -t" with the SCP sink protocol, records what
// was uploaded, and echoes other commands. A command containing "fail" exits with status 3.
type fakeSSH struct {
	mu       sync.Mutex
	scpDir   string
	scpName  string
	scpMode  string
	scpData  []byte
	commands []string
}

func startFakeSSH(t *testing.T, cfg *cryptossh.ServerConfig) (*fakeSSH, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakeSSH{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c, cfg)
		}
	}()
	return f, ln.Addr().String()
}

func (f *fakeSSH) serve(c net.Conn, cfg *cryptossh.ServerConfig) {
	sc, chans, reqs, err := cryptossh.NewServerConn(c, cfg)
	if err != nil {
		c.Close()
		return
	}
	defer sc.Close()
	go cryptossh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(cryptossh.UnknownChannelType, "unsupported")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go f.session(ch, chReqs)
	}
}

func (f *fakeSSH) session(ch cryptossh.Channel, reqs <-chan *cryptossh.Request) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			req.Reply(false, nil)
			continue
		}
		var p struct{ Command string }
		if err := cryptossh.Unmarshal(req.Payload, &p); err != nil {
			req.Reply(false, nil)
			return
		}
		req.Reply(true, nil)
		code := f.run(ch, p.Command)
		ch.SendRequest("exit-status", false, cryptossh.Marshal(struct{ Status uint32 }{uint32(code)}))
		return
	}
}

func (f *fakeSSH) run(ch cryptossh.Channel, cmd string) int {
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	f.mu.Unlock()
	if strings.HasPrefix(cmd, "scp -t -- ") {
		return f.scpSink(ch, strings.Trim(strings.TrimPrefix(cmd, "scp -t -- "), "'"))
	}
	if strings.Contains(cmd, "fail") {
		fmt.Fprintln(ch.Stderr(), "boom")
		return 3
	}
	fmt.Fprintln(ch, "hello from guest")
	return 0
}

// scpSink implements the receiving side of the SCP protocol for one file.
func (f *fakeSSH) scpSink(ch cryptossh.Channel, dir string) int {
	r := bufio.NewReader(ch)
	ch.Write([]byte{0}) // ready
	line, err := r.ReadString('\n')
	if err != nil {
		return 1
	}
	var mode, name string
	var size int
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "C%s %d %s", &mode, &size, &name); err != nil {
		return 1
	}
	ch.Write([]byte{0})
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return 1
	}
	if _, err := r.ReadByte(); err != nil { // the trailing 0 that ends the file
		return 1
	}
	ch.Write([]byte{0})
	f.mu.Lock()
	f.scpDir, f.scpName, f.scpMode, f.scpData = dir, name, mode, data
	f.mu.Unlock()
	return 0
}

func passwordServer(user, pass string) *cryptossh.ServerConfig {
	return &cryptossh.ServerConfig{PasswordCallback: func(c cryptossh.ConnMetadata, p []byte) (*cryptossh.Permissions, error) {
		if c.User() == user && string(p) == pass {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
}

func TestSSHPasswordRunAndExitCodes(t *testing.T) {
	_, addr := startFakeSSH(t, passwordServer("ubuntu", "s3cret"))
	host, port := splitAddr(t, addr)
	g, err := dialSSH(context.Background(), Options{OS: OSLinux, Host: host, Port: port, Username: "ubuntu", Password: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	res, err := g.Run(context.Background(), "echo hi")
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "hello from guest") {
		t.Fatalf("run ok: res=%+v err=%v", res, err)
	}
	res, err = g.Run(context.Background(), "fail now")
	if err != nil || res.ExitCode != 3 || !strings.Contains(res.Stderr, "boom") {
		t.Fatalf("run fail: res=%+v err=%v", res, err)
	}
}

func TestSSHWrongPasswordIsRejected(t *testing.T) {
	_, addr := startFakeSSH(t, passwordServer("ubuntu", "s3cret"))
	host, port := splitAddr(t, addr)
	if _, err := dialSSH(context.Background(), Options{OS: OSLinux, Host: host, Port: port, Username: "ubuntu", Password: "nope"}); err == nil {
		t.Fatal("wrong password must not log in")
	}
}

func TestSSHUploadUsesSCPSinkWithModeAndName(t *testing.T) {
	f, addr := startFakeSSH(t, passwordServer("ubuntu", "s3cret"))
	host, port := splitAddr(t, addr)
	g, err := dialSSH(context.Background(), Options{OS: OSLinux, Host: host, Port: port, Username: "ubuntu", Password: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	script := []byte("#!/bin/bash\necho installed\n")
	if err := g.Upload(context.Background(), "/var/lib/tpx/user-data/user-data.sh", script, 0o700); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scpDir != "/var/lib/tpx/user-data" || f.scpName != "user-data.sh" || f.scpMode != "0700" {
		t.Errorf("sink got dir=%q name=%q mode=%q", f.scpDir, f.scpName, f.scpMode)
	}
	if !bytes.Equal(f.scpData, script) {
		t.Errorf("uploaded %q, want %q", f.scpData, script)
	}
}

func TestSSHKeyAuthUsesPrivateKeyOnly(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := cryptossh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &cryptossh.ServerConfig{
		// Password login is refused, so the only way in is the key.
		PasswordCallback: func(cryptossh.ConnMetadata, []byte) (*cryptossh.Permissions, error) {
			return nil, fmt.Errorf("password refused")
		},
		PublicKeyCallback: func(_ cryptossh.ConnMetadata, k cryptossh.PublicKey) (*cryptossh.Permissions, error) {
			if bytes.Equal(k.Marshal(), authorized.Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("unknown key")
		},
	}
	_, addr := startFakeSSH(t, cfg)
	host, port := splitAddr(t, addr)

	block, err := cryptossh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}

	g, err := dialSSH(context.Background(), Options{OS: OSLinux, Host: host, Port: port, Username: "ubuntu",
		Password: "ignored", PrivateKeyPath: keyPath})
	if err != nil {
		t.Fatalf("key login: %v", err)
	}
	g.Close()
}

func TestSSHNoCredentialsIsError(t *testing.T) {
	if _, err := sshAuth(Options{OS: OSLinux, Username: "ubuntu"}); err == nil {
		t.Fatal("no password and no key must be an error")
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/a b/it's"); got != `'/a b/it'\''s'` {
		t.Errorf("shellQuote = %s", got)
	}
}

func splitAddr(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatal(err)
	}
	return host, port
}
