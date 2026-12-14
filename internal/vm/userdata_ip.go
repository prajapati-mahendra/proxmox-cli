package vm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

// netKeyPattern matches the VM config keys for NICs: net0, net1, and so on.
var netKeyPattern = regexp.MustCompile(`^net[0-9]+$`)

// bridgeMACs returns the MAC addresses (lower case) of the NICs attached to bridge. A NIC value
// looks like "virtio=BC:24:11:AA:BB:CC,bridge=vmbr0,firewall=1": the first field is the model and
// the MAC, and the bridge= field names the bridge.
func bridgeMACs(cfg map[string]string, bridge string) map[string]bool {
	macs := map[string]bool{}
	for key, value := range cfg {
		if !netKeyPattern.MatchString(key) {
			continue
		}
		parts := strings.Split(value, ",")
		if len(parts) == 0 {
			continue
		}
		onBridge := false
		for _, p := range parts[1:] {
			if p == "bridge="+bridge {
				onBridge = true
			}
		}
		_, mac, ok := strings.Cut(parts[0], "=")
		if !onBridge || !ok || mac == "" {
			continue
		}
		macs[strings.ToLower(mac)] = true
	}
	return macs
}

// pickGuestIPv4 returns the first usable IPv4 address on an interface whose MAC is in macs.
// Loopback, link-local, and unspecified addresses are skipped.
func pickGuestIPv4(ifaces []proxmox.GuestInterface, macs map[string]bool) (string, bool) {
	for _, iface := range ifaces {
		if !macs[strings.ToLower(iface.HardwareAddress)] {
			continue
		}
		for _, a := range iface.IPAddresses {
			if a.Type != "ipv4" {
				continue
			}
			ip := net.ParseIP(a.Address)
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
				continue
			}
			return ip.String(), true
		}
	}
	return "", false
}

// waitForGuestIP finds the VM's IPv4 address on vmbr0. It asks the QEMU guest agent, which is not
// reachable until the VM has booted, so it retries every poll interval until ctx ends.
func waitForGuestIP(ctx context.Context, api proxmox.API, node string, vmid int, poll time.Duration) (string, error) {
	cfg, err := api.GetConfig(ctx, node, vmid)
	if err != nil {
		return "", fmt.Errorf("guest address: %w", err)
	}
	macs := bridgeMACs(cfg, userDataBridge)
	if len(macs) == 0 {
		return "", fmt.Errorf("guest address: no NIC is attached to bridge %s, so the VM's address cannot be found there", userDataBridge)
	}
	if poll <= 0 {
		poll = DefaultPoll
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	var lastErr error
	for {
		ifaces, err := api.GuestInterfaces(ctx, node, vmid)
		if err == nil {
			if ip, ok := pickGuestIPv4(ifaces, macs); ok {
				return ip, nil
			}
			lastErr = errors.New("guest agent reports no IPv4 address on that NIC yet")
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return "", context.Canceled
			}
			return "", fmt.Errorf("no IPv4 address on %s within the userdata timeout (is qemu-guest-agent running in the VM?): %v", userDataBridge, lastErr)
		case <-ticker.C:
		}
	}
}
