package vm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

func TestBridgeMACsOnlyForVmbr0(t *testing.T) {
	cfg := map[string]string{
		"net0":   "virtio=BC:24:11:AA:BB:01,bridge=vmbr0,firewall=1",
		"net1":   "virtio=BC:24:11:AA:BB:02,bridge=UserVMs",
		"ide2":   "local:iso/x.iso,media=cdrom",
		"cores":  "2",
		"memory": "4096",
	}
	macs := bridgeMACs(cfg, "vmbr0")
	if len(macs) != 1 || !macs["bc:24:11:aa:bb:01"] {
		t.Fatalf("macs on vmbr0 = %v", macs)
	}
}

func TestPickGuestIPv4SkipsOtherNicsAndLoopback(t *testing.T) {
	ifaces := []proxmox.GuestInterface{
		{Name: "lo", HardwareAddress: "", IPAddresses: []proxmox.GuestIPAddr{{Address: "127.0.0.1", Type: "ipv4"}}},
		{Name: "ens19", HardwareAddress: "bc:24:11:aa:bb:02", IPAddresses: []proxmox.GuestIPAddr{{Address: "192.168.50.9", Type: "ipv4"}}},
		{Name: "ens18", HardwareAddress: "BC:24:11:AA:BB:01", IPAddresses: []proxmox.GuestIPAddr{
			{Address: "fe80::1", Type: "ipv6"},
			{Address: "169.254.10.1", Type: "ipv4"},
			{Address: "10.0.0.31", Type: "ipv4"},
		}},
	}
	ip, ok := pickGuestIPv4(ifaces, map[string]bool{"bc:24:11:aa:bb:01": true})
	if !ok || ip != "10.0.0.31" {
		t.Fatalf("ip = %q ok=%v, want 10.0.0.31", ip, ok)
	}
}

// ipAPI answers only the calls waitForGuestIP makes. Each GuestInterfaces call pops one answer.
type ipAPI struct {
	proxmox.API
	cfg     map[string]string
	answers [][]proxmox.GuestInterface
	errs    []error
	calls   int
}

func (a *ipAPI) GetConfig(context.Context, string, int) (map[string]string, error) {
	return a.cfg, nil
}

func (a *ipAPI) GuestInterfaces(context.Context, string, int) ([]proxmox.GuestInterface, error) {
	a.calls++
	if len(a.errs) > 0 && a.errs[0] != nil {
		err := a.errs[0]
		a.errs = a.errs[1:]
		return nil, err
	}
	if len(a.answers) == 0 {
		return nil, nil
	}
	ans := a.answers[0]
	a.answers = a.answers[1:]
	return ans, nil
}

func TestWaitForGuestIPRetriesUntilAgentAnswers(t *testing.T) {
	api := &ipAPI{
		cfg:  map[string]string{"net0": "virtio=BC:24:11:AA:BB:01,bridge=vmbr0"},
		errs: []error{errors.New("QEMU guest agent is not running"), nil},
		answers: [][]proxmox.GuestInterface{nil, {
			{Name: "ens18", HardwareAddress: "bc:24:11:aa:bb:01", IPAddresses: []proxmox.GuestIPAddr{{Address: "10.0.0.40", Type: "ipv4"}}},
		}},
	}
	ip, err := waitForGuestIP(context.Background(), api, "pve1", 105, time.Millisecond)
	if err != nil || ip != "10.0.0.40" {
		t.Fatalf("ip=%q err=%v", ip, err)
	}
	if api.calls < 3 {
		t.Fatalf("expected retries, got %d calls", api.calls)
	}
}

func TestWaitForGuestIPNoNICOnVmbr0IsError(t *testing.T) {
	api := &ipAPI{cfg: map[string]string{"net0": "virtio=BC:24:11:AA:BB:01,bridge=UserVMs"}}
	_, err := waitForGuestIP(context.Background(), api, "pve1", 105, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no NIC is attached to bridge vmbr0") {
		t.Fatalf("want vmbr0 error, got %v", err)
	}
}

func TestWaitForGuestIPTimeoutNamesAgent(t *testing.T) {
	api := &ipAPI{cfg: map[string]string{"net0": "virtio=BC:24:11:AA:BB:01,bridge=vmbr0"}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := waitForGuestIP(ctx, api, "pve1", 105, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "qemu-guest-agent") {
		t.Fatalf("want timeout error naming the agent, got %v", err)
	}
}
