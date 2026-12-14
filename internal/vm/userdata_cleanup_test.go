package vm

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/progress"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
	"github.com/prajapati-mahendra/proxmox/internal/remote"
)

// windowsUserDataRun drives runUserDataStep for a Windows document. The guest answers the Run calls
// in order: mkdir, register task, run task, log read (with the finish marker), then anything else.
func windowsUserDataRun(t *testing.T, waitForCompletion bool) (*fakeGuest, string, error) {
	t.Helper()
	script := "Write-Output hi"
	wait := waitForCompletion
	doc := &VirtualMachine{
		Metadata: Metadata{Labels: Labels{OS: OSWindows}},
		Specs: Specs{Userdata: &Userdata{
			Script:            &script,
			Auth:              &UserdataAuth{ClientCert: "/c.pem", ClientKey: "/k.pem"},
			WaitForCompletion: &wait,
		}},
	}
	g := newFakeGuest(
		remote.Result{}, remote.Result{}, remote.Result{},
		remote.Result{Stdout: b64(finishMarker + "0\n")},
	)
	api := &ipAPI{
		cfg: map[string]string{"net0": "virtio=BC:24:11:AA:BB:01,bridge=vmbr0"},
		answers: [][]proxmox.GuestInterface{{
			{HardwareAddress: "bc:24:11:aa:bb:01", IPAddresses: []proxmox.GuestIPAddr{{Address: "10.0.0.50", Type: "ipv4"}}},
		}},
	}
	var out bytes.Buffer
	rt := &Runtime{
		Stdout: &out,
		Stderr: io.Discard,
		Poll:   time.Millisecond,
		Guest:  func(context.Context, remote.Options) (remote.Guest, error) { return g, nil },
	}
	bar := progress.New(io.Discard, false, 1)
	err := rt.runUserDataStep(context.Background(), api, "pve1", 105, doc, CreateOptions{UserDataUser: "Administrator"}, bar)
	return g, out.String(), err
}

func hasDeleteTask(cmds []string) bool {
	for _, c := range cmds {
		if strings.Contains(c, "schtasks /Delete /TN tpx-user-data /F") {
			return true
		}
	}
	return false
}

func TestWindowsTaskRemovedAfterWaitedRun(t *testing.T) {
	g, _, err := windowsUserDataRun(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDeleteTask(g.cmds) {
		t.Fatalf("scheduled task was not deleted; commands: %v", g.cmds)
	}
}

func TestWindowsTaskKeptWithoutWait(t *testing.T) {
	g, out, err := windowsUserDataRun(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if hasDeleteTask(g.cmds) {
		t.Fatalf("task must stay registered when waitForCompletion is false; commands: %v", g.cmds)
	}
	if !strings.Contains(out, "User data is running in the background") {
		t.Fatalf("missing background message: %q", out)
	}
}
