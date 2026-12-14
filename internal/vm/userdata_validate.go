package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/remote"
)

// MaxUserDataBytes is an upper bound on specs.userdata.script. The script is uploaded whole, so
// this only catches a wrong file pasted into the document.
const MaxUserDataBytes = 1 << 20

// DefaultUserDataTimeout bounds the wait for the VM's address, the guest login, the upload, and,
// when specs.userdata.waitForCompletion is set, the wait for the script to finish.
const DefaultUserDataTimeout = 30 * time.Minute

// userDataBridge is the only bridge whose NICs are searched for the VM's address.
const userDataBridge = "vmbr0"

// userDataTimeout returns specs.userdata.timeout, or DefaultUserDataTimeout when it is unset or
// invalid. Validate rejects invalid values before this is reached.
func userDataTimeout(ud *Userdata) time.Duration {
	if ud == nil || ud.Timeout == "" {
		return DefaultUserDataTimeout
	}
	d, err := time.ParseDuration(ud.Timeout)
	if err != nil || d <= 0 {
		return DefaultUserDataTimeout
	}
	return d
}

// validateUserData checks specs.userdata. Every problem is reported through add, so one run lists
// them all. The VM's address is not in the document: it is found on vmbr0 after the VM starts.
//
// Login is chosen by the document, and the username and password come from the CLI:
//   - Linux: auth.clientKey selects SSH key login (secure). Without it, password login (insecure).
//   - Windows: auth.clientCert and auth.clientKey select certificate login over HTTPS (secure).
//     Without them, password login over plain HTTP (insecure).
func validateUserData(vm *VirtualMachine, add func(string, string)) {
	s := vm.Specs
	ud := s.Userdata
	if ud == nil {
		return
	}
	osLabel := vm.Metadata.Labels.OS

	if !s.ShouldStart() {
		add("specs.userdata", "runs only when specs.startOnCreate is true: the script runs in the running VM")
	}
	// Exactly one of script (inline) or scriptPath (file) gives the script.
	hasInline, hasFile := ud.Script != nil, ud.ScriptPath != ""
	switch {
	case hasInline && hasFile:
		add("specs.userdata", "set either script or scriptPath, not both")
	case !hasInline && !hasFile:
		add("specs.userdata", "needs script or scriptPath: the script to run")
	default:
		field := "specs.userdata.script"
		if hasFile {
			field = "specs.userdata.scriptPath"
		}
		content := ud.ScriptContent()
		switch {
		case strings.TrimSpace(content) == "":
			add(field, "must not be blank; remove specs.userdata to skip it")
		case len(content) > MaxUserDataBytes:
			add(field, fmt.Sprintf("is %d bytes; the limit is %d bytes", len(content), MaxUserDataBytes))
		}
	}
	if ud.Timeout != "" {
		if d, err := time.ParseDuration(ud.Timeout); err != nil || d <= 0 {
			add("specs.userdata.timeout", fmt.Sprintf("must be a positive duration such as \"30m\", got %q", ud.Timeout))
		}
	}

	auth := ud.Auth
	if auth == nil {
		auth = &UserdataAuth{}
	}
	if osLabel == OSLinux {
		if auth.ClientCert != "" {
			add("specs.userdata.auth.clientCert", "applies to os: windows only; Linux secure login uses clientKey (the SSH private key)")
		}
		if auth.ClientKey != "" && (s.CloudInit == nil || s.CloudInit.SSH == nil || s.CloudInit.SSH.PublicKey == "") {
			add("specs.cloud-init.ssh.publicKey", "is required with specs.userdata.auth.clientKey: cloud-init installs the public key that matches it")
		}
	}
	if osLabel == OSWindows {
		if auth.ClientKey != "" && auth.ClientCert == "" {
			add("specs.userdata.auth.clientCert", "is required with clientKey: secure WinRM uses a client certificate and key")
		}
		if auth.ClientCert != "" && auth.ClientKey == "" {
			add("specs.userdata.auth.clientKey", "is required with clientCert: secure WinRM uses a client certificate and key")
		}
	}
}

// remoteOSName maps the document's OS label to the remote package's name for it.
func remoteOSName(osLabel string) string {
	if osLabel == OSWindows {
		return remote.OSWindows
	}
	return remote.OSLinux
}

// guestOptions builds the connection options for vm at host. The username and password come from
// the CLI. The password is dropped when the document selects key or certificate login.
func guestOptions(vm *VirtualMachine, host, user, password string, timeout time.Duration) remote.Options {
	ud := vm.Specs.Userdata
	osLabel := vm.Metadata.Labels.OS
	o := remote.Options{
		OS:       remoteOSName(osLabel),
		Host:     host,
		Username: user,
		Password: password,
		Timeout:  timeout,
	}
	if !ud.secureLogin(osLabel) {
		return o
	}
	o.Password = ""
	if osLabel == OSWindows {
		o.HTTPS = true
		o.ClientCertPath = expandHome(ud.Auth.ClientCert)
		o.ClientKeyPath = expandHome(ud.Auth.ClientKey)
		return o
	}
	o.PrivateKeyPath = expandHome(ud.Auth.ClientKey)
	return o
}

// needsUserDataPassword reports whether vm uses password login, which is the only case where the
// CLI password is read.
func needsUserDataPassword(vm *VirtualMachine) bool {
	return vm.Specs.Userdata != nil && !vm.Specs.Userdata.secureLogin(vm.Metadata.Labels.OS)
}

// expandHome replaces a leading ~/ with the user's home directory.
func expandHome(p string) string {
	if !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[2:])
}
