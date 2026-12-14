package vm

import (
	"context"
	"errors"
	"fmt"

	"github.com/prajapati-mahendra/proxmox/internal/progress"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
	"github.com/prajapati-mahendra/proxmox/internal/remote"
)

// resolveUserDataPassword checks the CLI login and returns the password to use. The username is
// required whenever a document has specs.userdata. The password is asked for only when a document
// uses password login, and then it is read from --user-data-password or from a hidden prompt.
func (rt *Runtime) resolveUserDataPassword(sources []Source, o CreateOptions) (string, error) {
	hasUserData, needPassword := false, false
	for _, src := range sources {
		if src.VM.Specs.Userdata == nil {
			continue
		}
		hasUserData = true
		if needsUserDataPassword(src.VM) {
			needPassword = true
		}
	}
	if !hasUserData {
		return o.UserDataPassword, nil
	}
	if o.UserDataUser == "" {
		return "", errors.New("--user-data-user is required when specs.userdata is set: it is the login for the VM")
	}
	if !needPassword || o.UserDataPassword != "" {
		return o.UserDataPassword, nil
	}
	if rt.Secret == nil {
		return "", errors.New("--user-data-password is required for password login: pass it, or run in a terminal to be prompted")
	}
	pw, err := rt.Secret("User data password: ")
	if err != nil {
		return "", fmt.Errorf("reading user data password: %w", err)
	}
	if pw == "" {
		return "", errors.New("user data password is empty")
	}
	return pw, nil
}

// runUserDataStep runs specs.userdata as the "User data" progress step. It finds the VM's address
// on vmbr0, connects, uploads the script, and starts it in the background. When
// specs.userdata.waitForCompletion is true, it then follows the log until the script finishes.
// The caller runs this only when startOnCreate is true.
func (rt *Runtime) runUserDataStep(ctx context.Context, api proxmox.API, node string, vmid int, doc *VirtualMachine, o CreateOptions, bar *progress.Bar) error {
	timeout := userDataTimeout(doc.Specs.Userdata)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ip, err := waitForGuestIP(ctx, api, node, vmid, rt.poll())
	if err != nil {
		bar.Finish("Failed")
		return fmt.Errorf("user data: %w", err)
	}
	fmt.Fprintf(rt.Stdout, "VM address on %s: %s\n", userDataBridge, ip)

	dial := rt.Guest
	if dial == nil {
		dial = remote.Dial
	}
	g, err := dial(ctx, guestOptions(doc, ip, o.UserDataUser, o.UserDataPassword, timeout))
	if err != nil {
		bar.Finish("Failed")
		return fmt.Errorf("user data: %w", err)
	}
	defer g.Close()

	files, err := deliverUserData(ctx, g, doc)
	if err != nil {
		bar.Finish("Failed")
		return fmt.Errorf("user data: %w", err)
	}
	bar.Finish("Done")
	fmt.Fprintf(rt.Stdout, "User data is running in the background.\n  script: %s\n  log:    %s\n", files.Script, files.Log)

	if !doc.Specs.Userdata.WaitForScript() {
		return nil
	}
	fmt.Fprintln(rt.Stdout, "Following the log until the script finishes (specs.userdata.waitForCompletion is true):")
	code, err := followUserData(ctx, g, doc.Metadata.Labels.OS, files.Log, rt.poll(), rt.Stdout)
	if err != nil {
		return fmt.Errorf("user data: %w", err)
	}
	// The script has finished, so the Windows task is no longer needed. Only the waiting path
	// reaches here, so without waitForCompletion the task stays registered.
	if doc.Metadata.Labels.OS == OSWindows {
		removeWindowsTask(ctx, g, rt.Stderr)
	}
	if code != 0 {
		return fmt.Errorf("user data: script exited with code %d (log: %s)", code, files.Log)
	}
	return nil
}
