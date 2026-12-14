package auth

import (
	"bufio"
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

type stubAPI struct{ err error }

func (s stubAPI) Version(context.Context) error { return s.err }
func (s stubAPI) ListVMs(context.Context) ([]proxmox.VMResource, error) {
	return nil, nil
}
func (s stubAPI) NextID(context.Context) (int, error) { return 0, nil }
func (s stubAPI) Clone(context.Context, string, int, proxmox.CloneRequest) (string, error) {
	return "", nil
}
func (s stubAPI) GetConfig(context.Context, string, int) (map[string]string, error) {
	return nil, nil
}
func (s stubAPI) SetConfig(context.Context, string, int, url.Values) error { return nil }
func (s stubAPI) Resize(context.Context, string, int, string, string) (string, error) {
	return "", nil
}
func (s stubAPI) Start(context.Context, string, int) (string, error)  { return "", nil }
func (s stubAPI) Stop(context.Context, string, int) (string, error)   { return "", nil }
func (s stubAPI) Delete(context.Context, string, int) (string, error) { return "", nil }
func (s stubAPI) TaskStatus(context.Context, string) (proxmox.TaskStatus, error) {
	return proxmox.TaskStatus{}, nil
}
func (s stubAPI) TaskLog(context.Context, string, int) ([]proxmox.LogEntry, error) {
	return nil, nil
}
func (s stubAPI) ListBridges(context.Context, string) ([]string, error) { return nil, nil }

func (s stubAPI) GuestInterfaces(context.Context, string, int) ([]proxmox.GuestInterface, error) {
	return nil, nil
}

func factoryWith(err error) APIFactory {
	return func(proxmox.Connection) (proxmox.API, error) { return stubAPI{err: err}, nil }
}

func TestBatchSuccessWritesFileAndValidates(t *testing.T) {
	home := t.TempDir()
	err := Batch(context.Background(), BatchOptions{
		Home: home, Env: "staging", Host: "h", Username: "root@pam", Password: "pw",
		Lookup: func(string) string { return "" }, Factory: factoryWith(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	f, exists, _ := config.Load(home, "staging")
	if !exists || f.Proxmox.Password != "pw" {
		t.Errorf("config not written: %+v", f)
	}
}

func TestBatchFailureRemovesFileItCreated(t *testing.T) {
	home := t.TempDir()
	err := Batch(context.Background(), BatchOptions{
		Home: home, Env: "staging", Host: "h", Username: "root@pam", Password: "pw",
		Lookup: func(string) string { return "" }, Factory: factoryWith(errors.New("401")),
	})
	if err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(config.Path(home, "staging")); statErr == nil {
		t.Error("file created by this run was not removed")
	}
}

func TestBatchFailureRestoresExistingFile(t *testing.T) {
	home := t.TempDir()
	prior := config.ProxmoxSection{Host: "old", User: "root@pam", Password: "old-pw"}
	if err := config.Save(home, "staging", &config.File{Proxmox: prior}); err != nil {
		t.Fatal(err)
	}
	err := Batch(context.Background(), BatchOptions{
		Home: home, Env: "staging", Username: "root@pam", Password: "new-pw",
		Lookup: func(string) string { return "" }, Factory: factoryWith(errors.New("401")),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	f, exists, _ := config.Load(home, "staging")
	if !exists || f.Proxmox.Password != "old-pw" || f.Proxmox.Host != "old" {
		t.Errorf("existing config was not restored: %+v", f.Proxmox)
	}
}

func TestBatchRequiresHost(t *testing.T) {
	err := Batch(context.Background(), BatchOptions{
		Home: t.TempDir(), Env: "staging", Username: "root@pam", Password: "pw",
		Lookup: func(string) string { return "" }, Factory: factoryWith(nil),
	})
	if err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("err = %v", err)
	}
}

func TestBatchTokenClearsPassword(t *testing.T) {
	home := t.TempDir()
	if err := config.Save(home, "staging", &config.File{Proxmox: config.ProxmoxSection{
		Host: "h", User: "root@pam", Password: "old"}}); err != nil {
		t.Fatal(err)
	}
	err := Batch(context.Background(), BatchOptions{
		Home: home, Env: "staging", TokenID: "root@pam!ci", SecretID: "sec",
		Lookup: func(string) string { return "" }, Factory: factoryWith(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	f, _, _ := config.Load(home, "staging")
	if f.Proxmox.Password != "" || f.Proxmox.TokenName != "ci" || f.Proxmox.TokenValue != "sec" {
		t.Errorf("token auth not stored cleanly: %+v", f.Proxmox)
	}
}

func TestBatchRejectsMixedAuth(t *testing.T) {
	err := Batch(context.Background(), BatchOptions{
		Home: t.TempDir(), Env: "staging", Host: "h", Username: "u", Password: "p",
		TokenID: "u!t", SecretID: "s", Lookup: func(string) string { return "" }, Factory: factoryWith(nil),
	})
	if err == nil {
		t.Error("mixed auth must be rejected")
	}
}

func TestInteractiveTokenFlow(t *testing.T) {
	home := t.TempDir()
	in := strings.NewReader("staging\npve.example.com\ntoken\nroot@pam!ci\nsekret\nfalse\n")
	var out strings.Builder
	secret := func(r *bufio.Reader) (string, error) {
		line, _ := r.ReadString('\n')
		return strings.TrimSpace(line), nil
	}
	name, err := Interactive(context.Background(), home, in, &out, secret, factoryWith(nil))
	if err != nil {
		t.Fatal(err)
	}
	f, exists, _ := config.Load(home, name)
	if !exists || f.Proxmox.TokenName != "ci" || f.Proxmox.Host != "pve.example.com" || f.Proxmox.VerifySSL {
		t.Errorf("interactive config = %+v", f)
	}
	if strings.Contains(out.String(), "sekret") {
		t.Error("secret echoed in prompts")
	}
}
