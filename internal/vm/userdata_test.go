package vm

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/remote"
)

// fakeGuest records commands and uploads. Run answers from runs in order, then with exit 0.
type fakeGuest struct {
	cmds    []string
	uploads map[string][]byte
	modes   map[string]fs.FileMode
	runs    []remote.Result
}

func newFakeGuest(runs ...remote.Result) *fakeGuest {
	return &fakeGuest{uploads: map[string][]byte{}, modes: map[string]fs.FileMode{}, runs: runs}
}

func (g *fakeGuest) Run(_ context.Context, cmd string) (remote.Result, error) {
	g.cmds = append(g.cmds, cmd)
	if len(g.runs) == 0 {
		return remote.Result{}, nil
	}
	r := g.runs[0]
	g.runs = g.runs[1:]
	return r, nil
}

func (g *fakeGuest) Upload(_ context.Context, path string, data []byte, mode fs.FileMode) error {
	g.uploads[path] = data
	g.modes[path] = mode
	return nil
}

func (g *fakeGuest) Close() error { return nil }

// userDataDoc returns a document with a userdata block. auth may be nil (password login).
func userDataDoc(osLabel string, auth *UserdataAuth) *VirtualMachine {
	script := "echo hi"
	return &VirtualMachine{
		Metadata: Metadata{Labels: Labels{OS: osLabel}},
		Specs:    Specs{Userdata: &Userdata{Script: &script, Auth: auth}},
	}
}

func validationErrors(vm *VirtualMachine) []string {
	var out []string
	validateUserData(vm, func(field, msg string) { out = append(out, field+": "+msg) })
	return out
}

func containsAll(list []string, substrs ...string) bool {
	for _, s := range substrs {
		found := false
		for _, item := range list {
			if strings.Contains(item, s) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestValidateUserDataLinuxKeyNeedsPublicKey(t *testing.T) {
	vm := userDataDoc(OSLinux, &UserdataAuth{ClientKey: "~/.ssh/id"})
	if errs := validationErrors(vm); !containsAll(errs, "specs.cloud-init.ssh.publicKey") {
		t.Fatalf("want publicKey error, got %v", errs)
	}
}

func TestValidateUserDataLinuxPasswordLoginNeedsNoAddress(t *testing.T) {
	// The VM address comes from vmbr0 at run time, so the document needs no host.
	if errs := validationErrors(userDataDoc(OSLinux, nil)); len(errs) != 0 {
		t.Fatalf("password login should be valid without an address, got %v", errs)
	}
}

func TestValidateUserDataWindowsSecureNeedsCertAndKey(t *testing.T) {
	if errs := validationErrors(userDataDoc(OSWindows, &UserdataAuth{ClientKey: "k.pem"})); !containsAll(errs, "specs.userdata.auth.clientCert") {
		t.Fatalf("want clientCert error, got %v", errs)
	}
	if errs := validationErrors(userDataDoc(OSWindows, &UserdataAuth{ClientCert: "c.pem"})); !containsAll(errs, "specs.userdata.auth.clientKey") {
		t.Fatalf("want clientKey error, got %v", errs)
	}
}

func TestValidateUserDataClientCertOnLinuxIsError(t *testing.T) {
	vm := userDataDoc(OSLinux, &UserdataAuth{ClientCert: "c.pem", ClientKey: "k"})
	vm.Specs.CloudInit = &CloudInit{Username: "ubuntu", SSH: &SSH{PublicKey: "ssh-ed25519 AAAA"}}
	if errs := validationErrors(vm); !containsAll(errs, "specs.userdata.auth.clientCert") {
		t.Fatalf("want linux clientCert error, got %v", errs)
	}
}

func TestValidateUserDataNeedsStartOnCreate(t *testing.T) {
	no := false
	vm := userDataDoc(OSLinux, nil)
	vm.Specs.StartOnCreate = &no
	if errs := validationErrors(vm); !containsAll(errs, "specs.userdata: runs only when specs.startOnCreate is true") {
		t.Fatalf("want startOnCreate error, got %v", errs)
	}
}

func TestValidateUserDataScriptAndTimeout(t *testing.T) {
	blank := "  \n"
	vm := userDataDoc(OSLinux, nil)
	vm.Specs.Userdata.Script = &blank
	if errs := validationErrors(vm); !containsAll(errs, "specs.userdata.script") {
		t.Fatalf("want blank script error, got %v", errs)
	}
	vm = userDataDoc(OSLinux, nil)
	vm.Specs.Userdata.Script = nil
	if errs := validationErrors(vm); !containsAll(errs, "specs.userdata: needs script or scriptPath") {
		t.Fatalf("want missing script error, got %v", errs)
	}
	vm = userDataDoc(OSLinux, nil)
	vm.Specs.Userdata.Timeout = "soon"
	if errs := validationErrors(vm); !containsAll(errs, "specs.userdata.timeout") {
		t.Fatalf("want timeout error, got %v", errs)
	}
}

func TestWaitForScriptDefaultsFalse(t *testing.T) {
	if (&Userdata{}).WaitForScript() {
		t.Fatal("waitForCompletion must default to false")
	}
	if (*Userdata)(nil).WaitForScript() {
		t.Fatal("nil userdata must not wait")
	}
	yes := true
	if !(&Userdata{WaitForCompletion: &yes}).WaitForScript() {
		t.Fatal("waitForCompletion true must wait")
	}
}

func TestUserDataTimeoutFromYAML(t *testing.T) {
	if got := userDataTimeout(nil); got != DefaultUserDataTimeout {
		t.Fatalf("default = %s, want %s", got, DefaultUserDataTimeout)
	}
	if got := userDataTimeout(&Userdata{Timeout: "45m"}); got != 45*time.Minute {
		t.Fatalf("45m parsed as %s", got)
	}
}

func TestGuestOptionsSecureLinuxDropsPassword(t *testing.T) {
	vm := userDataDoc(OSLinux, &UserdataAuth{ClientKey: "/keys/id"})
	o := guestOptions(vm, "10.0.0.5", "ubuntu", "typed-pw", time.Minute)
	if o.Password != "" {
		t.Fatalf("password must not be sent with key login, got %q", o.Password)
	}
	if o.PrivateKeyPath != "/keys/id" || o.Username != "ubuntu" || o.Host != "10.0.0.5" {
		t.Fatalf("unexpected options: %+v", o)
	}
}

func TestGuestOptionsPasswordLogin(t *testing.T) {
	vm := userDataDoc(OSWindows, nil)
	o := guestOptions(vm, "10.0.0.6", "Administrator", "pw", time.Minute)
	if o.Password != "pw" || o.HTTPS || o.ClientCertPath != "" || o.OS != remote.OSWindows {
		t.Fatalf("unexpected password options: %+v", o)
	}
}

func TestGuestOptionsSecureWindowsUsesCertificate(t *testing.T) {
	vm := userDataDoc(OSWindows, &UserdataAuth{ClientCert: "/c.pem", ClientKey: "/k.pem"})
	o := guestOptions(vm, "10.0.0.6", "Administrator", "typed-pw", time.Minute)
	if o.Password != "" || !o.HTTPS || o.ClientCertPath != "/c.pem" || o.ClientKeyPath != "/k.pem" {
		t.Fatalf("unexpected certificate options: %+v", o)
	}
}

func TestNeedsUserDataPasswordOnlyForPasswordLogin(t *testing.T) {
	if needsUserDataPassword(userDataDoc(OSLinux, &UserdataAuth{ClientKey: "k"})) {
		t.Error("key login must not ask for a password")
	}
	if !needsUserDataPassword(userDataDoc(OSLinux, nil)) {
		t.Error("password login must ask for a password")
	}
	if needsUserDataPassword(&VirtualMachine{Metadata: Metadata{Labels: Labels{OS: OSLinux}}}) {
		t.Error("no userdata means no password")
	}
}

func TestExitCodeIn(t *testing.T) {
	cases := []struct {
		text string
		want int
		ok   bool
	}{
		{"hello\n", 0, false},
		{"hello\n" + finishMarker + "0\n", 0, true},
		{finishMarker + "17\r\n", 17, true},
		{finishMarker + "17", 17, true},
		{finishMarker + "xx\n", 0, false},
	}
	for _, c := range cases {
		got, ok := exitCodeIn(c.text)
		if got != c.want || ok != c.ok {
			t.Errorf("exitCodeIn(%q) = %d,%v; want %d,%v", c.text, got, ok, c.want, c.ok)
		}
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestFollowUserDataStreamsUntilMarker(t *testing.T) {
	g := newFakeGuest(
		remote.Result{Stdout: b64("step one\n")},
		remote.Result{Stdout: ""}, // nothing new yet
		remote.Result{Stdout: b64("step two\n" + finishMarker + "0\n")},
	)
	var out bytes.Buffer
	code, err := followUserData(context.Background(), g, OSLinux, linuxUserDataLog, time.Millisecond, &out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := out.String(); got != "step one\nstep two\n"+finishMarker+"0\n" {
		t.Fatalf("streamed output = %q", got)
	}
}

func TestFollowUserDataReturnsScriptExitCode(t *testing.T) {
	g := newFakeGuest(remote.Result{Stdout: b64(finishMarker + "5\n")})
	var out bytes.Buffer
	code, err := followUserData(context.Background(), g, OSLinux, linuxUserDataLog, time.Millisecond, &out)
	if err != nil || code != 5 {
		t.Fatalf("code=%d err=%v, want 5 and nil", code, err)
	}
}

func TestFollowUserDataTimeoutSaysItMayStillRun(t *testing.T) {
	g := newFakeGuest()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	_, err := followUserData(ctx, g, OSLinux, linuxUserDataLog, time.Millisecond, &out)
	if err == nil || !strings.Contains(err.Error(), "may still be running") {
		t.Fatalf("want a still-running timeout error, got %v", err)
	}
}

func TestDeliverLinuxUploadsAndStartsDetached(t *testing.T) {
	g := newFakeGuest()
	script := []byte("#!/bin/bash\necho hi\n")
	files, err := deliverLinux(context.Background(), g, script)
	if err != nil {
		t.Fatal(err)
	}
	if files.Script != linuxUserDataScript || files.Log != linuxUserDataLog {
		t.Fatalf("files = %+v", files)
	}
	if string(g.uploads[linuxUserDataScript]) != string(script) {
		t.Fatalf("uploaded script differs")
	}
	if g.modes[linuxUserDataScript] != 0o700 {
		t.Fatalf("mode = %o, want 0700", g.modes[linuxUserDataScript])
	}
	last := g.cmds[len(g.cmds)-1]
	if !strings.Contains(last, "nohup") || !strings.HasSuffix(strings.TrimSpace(last), "&") {
		t.Fatalf("start command must be detached with nohup: %s", last)
	}
}

func TestDeliverLinuxReportsFailedStep(t *testing.T) {
	g := newFakeGuest(remote.Result{ExitCode: 1, Stderr: "sudo: a password is required"})
	_, err := deliverLinux(context.Background(), g, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "prepare directory") {
		t.Fatalf("want prepare directory error, got %v", err)
	}
	if len(g.uploads) != 0 {
		t.Fatal("nothing must be uploaded after a failed step")
	}
}

func TestDeliverLinuxTransportErrorIsReported(t *testing.T) {
	g := &errGuest{err: errors.New("connection reset")}
	_, err := deliverLinux(context.Background(), g, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("want transport error, got %v", err)
	}
}

type errGuest struct {
	fakeGuest
	err error
}

func (g *errGuest) Run(context.Context, string) (remote.Result, error) {
	return remote.Result{}, g.err
}

func TestResolveUserDataPasswordRequiresUserDataUser(t *testing.T) {
	rt := &Runtime{}
	src := []Source{{Path: "vm.yaml", VM: userDataDoc(OSLinux, &UserdataAuth{ClientKey: "k"})}}
	_, err := rt.resolveUserDataPassword(src, CreateOptions{})
	if err == nil || !strings.Contains(err.Error(), "--user-data-user") {
		t.Fatalf("want --user-data-user error, got %v", err)
	}
}

func TestResolveUserDataPasswordKeyLoginDoesNotPrompt(t *testing.T) {
	rt := &Runtime{} // Secret is nil, so any prompt would fail
	src := []Source{{Path: "vm.yaml", VM: userDataDoc(OSLinux, &UserdataAuth{ClientKey: "k"})}}
	pw, err := rt.resolveUserDataPassword(src, CreateOptions{UserDataUser: "ubuntu"})
	if err != nil || pw != "" {
		t.Fatalf("pw=%q err=%v; key login needs no password", pw, err)
	}
}

func TestResolveUserDataPasswordPasswordLoginUsesCLIValue(t *testing.T) {
	rt := &Runtime{}
	src := []Source{{Path: "vm.yaml", VM: userDataDoc(OSLinux, nil)}}
	pw, err := rt.resolveUserDataPassword(src, CreateOptions{UserDataUser: "ubuntu", UserDataPassword: "cli-pw"})
	if err != nil || pw != "cli-pw" {
		t.Fatalf("pw=%q err=%v", pw, err)
	}
}

func TestResolveUserDataPasswordPasswordLoginWithoutTerminalIsError(t *testing.T) {
	rt := &Runtime{}
	src := []Source{{Path: "vm.yaml", VM: userDataDoc(OSLinux, nil)}}
	_, err := rt.resolveUserDataPassword(src, CreateOptions{UserDataUser: "ubuntu"})
	if err == nil || !strings.Contains(err.Error(), "--user-data-password") {
		t.Fatalf("want --user-data-password error, got %v", err)
	}
}
