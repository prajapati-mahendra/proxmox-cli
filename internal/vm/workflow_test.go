package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

// fakeAPI records every mutating call. It satisfies proxmox.API.
type fakeAPI struct {
	vms        []proxmox.VMResource
	cfg        map[string]string
	nextID     int
	calls      []string
	setParams  []url.Values
	failDelete map[int]bool
	resized    string
	bridges    []string
}

func (f *fakeAPI) Version(context.Context) error { return nil }
func (f *fakeAPI) ListVMs(context.Context) ([]proxmox.VMResource, error) {
	return f.vms, nil
}
func (f *fakeAPI) NextID(context.Context) (int, error) {
	f.calls = append(f.calls, "nextid")
	id := f.nextID
	f.nextID++
	return id, nil
}
func (f *fakeAPI) Clone(_ context.Context, src string, srcID int, r proxmox.CloneRequest) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("clone %d->%d on %s", srcID, r.NewID, r.Target))
	return "UPID:pve1:1:1:1:qmclone:1:root@pam:", nil
}
func (f *fakeAPI) GetConfig(context.Context, string, int) (map[string]string, error) {
	return f.cfg, nil
}
func (f *fakeAPI) SetConfig(_ context.Context, _ string, _ int, p url.Values) error {
	f.calls = append(f.calls, "setconfig")
	f.setParams = append(f.setParams, p)
	return nil
}
func (f *fakeAPI) Resize(_ context.Context, _ string, _ int, disk, size string) (string, error) {
	f.calls = append(f.calls, "resize")
	f.resized = disk + "=" + size
	return "", nil
}
func (f *fakeAPI) Start(context.Context, string, int) (string, error) {
	f.calls = append(f.calls, "start")
	return "UPID:pve1:1:1:1:qmstart:1:root@pam:", nil
}
func (f *fakeAPI) Stop(_ context.Context, _ string, vmid int) (string, error) {
	f.calls = append(f.calls, "stop "+strconv.Itoa(vmid))
	return "UPID:pve1:1:1:1:qmstop:1:root@pam:", nil
}
func (f *fakeAPI) Delete(_ context.Context, _ string, vmid int) (string, error) {
	f.calls = append(f.calls, "delete "+strconv.Itoa(vmid))
	if f.failDelete[vmid] {
		return "", errors.New("VM is running")
	}
	return "UPID:pve1:1:1:1:qmdestroy:1:root@pam:", nil
}
func (f *fakeAPI) TaskStatus(context.Context, string) (proxmox.TaskStatus, error) {
	return proxmox.TaskStatus{ExitStatus: "OK"}, nil
}
func (f *fakeAPI) TaskLog(context.Context, string, int) ([]proxmox.LogEntry, error) {
	return nil, nil
}
func (f *fakeAPI) ListBridges(context.Context, string) ([]string, error) {
	return f.bridges, nil
}
func (f *fakeAPI) GuestInterfaces(context.Context, string, int) ([]proxmox.GuestInterface, error) {
	return nil, nil
}

func (f *fakeAPI) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type harness struct {
	rt     *Runtime
	api    *fakeAPI
	stderr *bytes.Buffer
	stdout *bytes.Buffer
	home   string
}

func newHarness(t *testing.T, stdin string, api *fakeAPI) *harness {
	t.Helper()
	home := t.TempDir()
	// Config matches the host used by the valid testdata (proxmox.example.com).
	if err := config.Save(home, "staging", &config.File{Proxmox: config.ProxmoxSection{
		Host: "proxmox.example.com", User: "root@pam", Password: "pw",
	}}); err != nil {
		t.Fatal(err)
	}
	h := &harness{api: api, stderr: &bytes.Buffer{}, stdout: &bytes.Buffer{}, home: home}
	h.rt = &Runtime{
		Home: h.home,
		Lookup: func(key string) string {
			// The password is supplied through the environment, as an operator would for Linux VMs.
			if key == config.EnvCloudInitPassword {
				return "change-me"
			}
			return ""
		},
		Factory: func(proxmox.Connection) (proxmox.API, error) {
			return h.api, nil
		},
		Stdin:  strings.NewReader(stdin),
		Stdout: h.stdout,
		Stderr: h.stderr,
		Poll:   time.Millisecond,
		User:   func() (string, error) { return "mahendra", nil },
	}
	return h
}

func templateVM() proxmox.VMResource {
	return proxmox.VMResource{Type: "qemu", VMID: 9000, Node: "pve1", Name: "tpl",
		Tags: "template;ubuntu-22.04", Template: 1}
}

func newFake() *fakeAPI {
	return &fakeAPI{vms: []proxmox.VMResource{templateVM()}, cfg: map[string]string{
		"scsi0": "local-lvm:vm-9000-disk-0,iothread=1,size=8G",
	}, nextID: 100, failDelete: map[int]bool{}}
}

func copyFile(t *testing.T, src, dstDir, name string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dstDir, name)
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestCreateSingleVMSequenceAndParams(t *testing.T) {
	api := newFake()
	h := newHarness(t, "", api)
	err := Create(context.Background(), h.rt, []string{"../../testdata/valid/vm.yaml"}, nil, CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v\nstderr: %s", err, h.stderr.String())
	}
	if got := api.calls[0]; got != "nextid" {
		t.Errorf("first call = %q", got)
	}
	if api.count("clone 9000->100 on pve1") != 1 {
		t.Errorf("clone not called as expected: %v", api.calls)
	}
	// Disk 20G is larger than the template's 8G, so it grows to 20480M.
	if api.resized != "scsi0=20480M" {
		t.Errorf("resize = %q", api.resized)
	}
	if api.count("start") != 1 {
		t.Error("VM not started")
	}
	// Cores, sockets, memory, cloud-init, tags.
	res := api.setParams[0]
	if res.Get("cores") != "2" || res.Get("sockets") != "1" || res.Get("memory") != "4096" {
		t.Errorf("resources params = %v", res)
	}
	ci := api.setParams[1]
	if ci.Get("ciuser") != "ubuntu" || ci.Get("cipassword") != "change-me" ||
		ci.Get("ipconfig0") != "ip=10.0.0.10/24,gw=10.0.0.1" || ci.Get("ciupgrade") != "0" ||
		ci.Get("nameserver") != "10.0.0.2" || ci.Get("searchdomain") != "example.com" {
		t.Errorf("cloud-init params = %v", ci)
	}
	if ci.Get("sshkeys") == "" || strings.Contains(ci.Get("sshkeys"), " ") {
		t.Errorf("sshkeys must be URL-encoded: %q", ci.Get("sshkeys"))
	}
	// Only the new tags. Template tags are removed. OS tag comes from the template.
	tags := api.setParams[2].Get("tags")
	if tags != "alice;9000;ubuntu-22.04;platform;web" {
		t.Errorf("tags = %q", tags)
	}
	if !strings.Contains(h.stdout.String(), `Created VM 100 "web-01"`) {
		t.Errorf("stdout = %q", h.stdout.String())
	}
}

func TestCreateBatchFromRepeatedFilesAndDirectory(t *testing.T) {
	api := newFake()
	h := newHarness(t, "", api)
	dir := t.TempDir()
	second := copyFile(t, "../../testdata/valid/vm.json", dir, "b.json")
	copyFile(t, "../../testdata/valid/vm.yaml", dir, "a.yaml")
	files := []string{"../../testdata/valid/vm.yaml", second}
	if err := Create(context.Background(), h.rt, files, []string{dir}, CreateOptions{}); err != nil {
		t.Fatalf("Create: %v\n%s", err, h.stderr.String())
	}
	// 2 -f files plus 2 files in the directory.
	if n := api.count("clone "); n != 4 {
		t.Errorf("clones = %d, want 4", n)
	}
}

func TestOneInvalidFileMeansNothingCreated(t *testing.T) {
	api := newFake()
	h := newHarness(t, "", api)
	err := Create(context.Background(), h.rt,
		[]string{"../../testdata/valid/vm.yaml", "../../testdata/invalid/bad-disk-unit.yaml"}, nil, CreateOptions{})
	var le *LoadError
	if !errors.As(err, &le) {
		t.Fatalf("want LoadError, got %v", err)
	}
	if !strings.Contains(err.Error(), "specs.resources.disk") {
		t.Errorf("error does not name the field: %v", err)
	}
	if len(api.calls) != 0 {
		t.Errorf("API was called despite invalid input: %v", api.calls)
	}
}

func TestCreateWithoutInputIsError(t *testing.T) {
	h := newHarness(t, "", newFake())
	if err := Create(context.Background(), h.rt, nil, nil, CreateOptions{}); err == nil {
		t.Error("expected error with no -f or -d")
	}
}

func TestResizeNeverShrinks(t *testing.T) {
	api := newFake()
	api.cfg["scsi0"] = "local-lvm:vm-9000-disk-0,size=40G"
	h := newHarness(t, "", api)
	if err := Create(context.Background(), h.rt, []string{"../../testdata/valid/vm.yaml"}, nil, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if api.resized != "" {
		t.Errorf("disk was resized to %s; must not shrink", api.resized)
	}
	if !strings.Contains(h.stderr.String(), "not shrinking") {
		t.Errorf("no warning about shrink: %q", h.stderr.String())
	}
}

func TestMissingOSTagWarnsAndOmitsIt(t *testing.T) {
	api := newFake()
	api.vms[0].Tags = "template"
	h := newHarness(t, "", api)
	if err := Create(context.Background(), h.rt, []string{"../../testdata/valid/vm.yaml"}, nil, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.stderr.String(), "no OS tag") {
		t.Errorf("no warning: %q", h.stderr.String())
	}
	if got := api.setParams[2].Get("tags"); got != "alice;9000;platform;web" {
		t.Errorf("tags = %q", got)
	}
}

func TestMissingTemplateStopsBeforeClone(t *testing.T) {
	api := newFake()
	h := newHarness(t, "", api)
	dir := t.TempDir()
	copyFile(t, "../../testdata/valid/vm.yaml", dir, "a.yaml")
	copyFile(t, "../../testdata/valid/vm.json", dir, "b.json")
	// Without the template in the cluster, no VM may be cloned.
	api.vms = nil
	err := Create(context.Background(), h.rt, nil, []string{dir}, CreateOptions{})
	if err == nil || !strings.Contains(err.Error(), "template VM 9000 not found") {
		t.Fatalf("err = %v", err)
	}
	if api.count("clone ") != 0 {
		t.Error("clone should not run when template is missing")
	}
}

// ---- delete -----------------------------------------------------------------

func deleteFake() *fakeAPI {
	f := newFake()
	f.vms = append(f.vms,
		proxmox.VMResource{Type: "qemu", VMID: 101, Node: "pve1", Name: "a"},
		proxmox.VMResource{Type: "qemu", VMID: 102, Node: "pve1", Name: "b"},
	)
	return f
}

func TestDeleteRequiresConfirmation(t *testing.T) {
	api := deleteFake()
	h := newHarness(t, "n\n", api)
	if err := Delete(context.Background(), h.rt, "staging", []int{101}, DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if api.count("delete ") != 0 {
		t.Errorf("deleted without confirmation: %v", api.calls)
	}
	if !strings.Contains(h.stdout.String(), "Aborted") {
		t.Errorf("stdout = %q", h.stdout.String())
	}
}

func TestDeleteConfirmedByY(t *testing.T) {
	api := deleteFake()
	h := newHarness(t, "y\n", api)
	if err := Delete(context.Background(), h.rt, "staging", []int{101}, DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if api.count("delete 101") != 1 {
		t.Errorf("calls = %v", api.calls)
	}
}

func TestDeleteForceSkipsPrompt(t *testing.T) {
	api := deleteFake()
	h := newHarness(t, "", api) // no stdin at all: a prompt would abort
	if err := Delete(context.Background(), h.rt, "staging", []int{101, 102}, DeleteOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if api.count("delete ") != 2 {
		t.Errorf("calls = %v", api.calls)
	}
}

func TestDeleteGoneVMIsWarningNotFailure(t *testing.T) {
	api := deleteFake()
	h := newHarness(t, "", api)
	if err := Delete(context.Background(), h.rt, "staging", []int{555, 101}, DeleteOptions{Force: true}); err != nil {
		t.Fatalf("gone VM must not fail the command: %v", err)
	}
	if !strings.Contains(h.stderr.String(), "VM 555 not found") {
		t.Errorf("no warning for gone VM: %q", h.stderr.String())
	}
	if api.count("delete 101") != 1 {
		t.Errorf("calls = %v", api.calls)
	}
}

func TestDeleteContinuesPastFailureAndListsIDs(t *testing.T) {
	api := deleteFake()
	api.failDelete[101] = true
	h := newHarness(t, "", api)
	err := Delete(context.Background(), h.rt, "staging", []int{101, 102}, DeleteOptions{Force: true})
	if !errors.Is(err, ErrDeleteFailed) || !strings.Contains(err.Error(), "101") {
		t.Fatalf("err = %v", err)
	}
	if api.count("delete 102") != 1 {
		t.Errorf("102 was not attempted after 101 failed: %v", api.calls)
	}
	if !strings.Contains(h.stderr.String(), "VM 101") {
		t.Errorf("failure detail missing: %q", h.stderr.String())
	}
}

func TestDeleteForceStopsRunningVM(t *testing.T) {
	api := deleteFake()
	api.vms[1].Status = "running" // VM 101
	api.vms[2].Status = "stopped" // VM 102
	h := newHarness(t, "", api)
	if err := Delete(context.Background(), h.rt, "staging", []int{101, 102}, DeleteOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if api.count("stop 101") != 1 {
		t.Errorf("running VM 101 should be stopped first; calls = %v", api.calls)
	}
	if api.count("stop 102") != 0 {
		t.Errorf("stopped VM 102 should not be stopped again; calls = %v", api.calls)
	}
	if api.count("delete ") != 2 {
		t.Errorf("both VMs should be deleted; calls = %v", api.calls)
	}
	if !strings.Contains(h.stderr.String(), "Stopping VM 101") {
		t.Errorf("no stop message: %q", h.stderr.String())
	}
}

func TestFirstStaticIP(t *testing.T) {
	cases := []struct {
		name string
		ci   *CloudInit
		want string
		ok   bool
	}{
		{"nil cloud-init", nil, "", false},
		{"no network", &CloudInit{Username: "u", Password: "p"}, "", false},
		{"dhcp only", &CloudInit{Username: "u", Password: "p", Network: &Network{
			IPConfigs: map[int]IPConfig{0: {IP: "dhcp"}},
		}}, "", false},
		{"cidr static", &CloudInit{Username: "u", Password: "p", Network: &Network{
			IPConfigs: map[int]IPConfig{0: {IP: "10.0.0.10/24", Gateway: "10.0.0.1"}},
		}}, "10.0.0.10", true},
		{"plain static", &CloudInit{Username: "u", Password: "p", Network: &Network{
			IPConfigs: map[int]IPConfig{0: {IP: "10.0.0.10", Subnet: "24", Gateway: "10.0.0.1"}},
		}}, "10.0.0.10", true},
		{"first static skips dhcp", &CloudInit{Username: "u", Password: "p", Network: &Network{
			IPConfigs: map[int]IPConfig{0: {IP: "dhcp"}, 1: {IP: "192.168.1.5/24", Gateway: "192.168.1.1"}},
		}}, "192.168.1.5", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := firstStaticIP(tc.ci)
			if ok != tc.ok || got != tc.want {
				t.Errorf("firstStaticIP() = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func linuxSource(t *testing.T, name string) Source {
	t.Helper()
	return Source{Path: name, VM: parseDoc(t, osDoc("linux", "9000", linuxCloudInit))}
}

func TestResolveCloudInitPasswordFromEnv(t *testing.T) {
	rt := &Runtime{Lookup: func(k string) string {
		if k == config.EnvCloudInitPassword {
			return "envpass"
		}
		return ""
	}, Secret: func(string) (string, error) { t.Fatal("prompt must not be used when env is set"); return "", nil }}
	srcs := []Source{linuxSource(t, "a.yaml")}
	if err := rt.resolveCloudInitPassword(srcs); err != nil {
		t.Fatal(err)
	}
	if got := srcs[0].VM.Specs.CloudInit.Password; got != "envpass" {
		t.Errorf("password = %q, want envpass", got)
	}
}

func TestResolveCloudInitPasswordPromptsOnceForAllLinuxDocs(t *testing.T) {
	prompts := 0
	rt := &Runtime{Lookup: func(string) string { return "" }, Secret: func(string) (string, error) {
		prompts++
		return "typed", nil
	}}
	srcs := []Source{linuxSource(t, "a.yaml"), linuxSource(t, "b.yaml")}
	if err := rt.resolveCloudInitPassword(srcs); err != nil {
		t.Fatal(err)
	}
	if prompts != 1 {
		t.Errorf("prompted %d times, want 1", prompts)
	}
	for _, s := range srcs {
		if s.VM.Specs.CloudInit.Password != "typed" {
			t.Errorf("%s password = %q", s.Path, s.VM.Specs.CloudInit.Password)
		}
	}
}

func TestResolveCloudInitPasswordMissingWithoutTerminalIsError(t *testing.T) {
	rt := &Runtime{Lookup: func(string) string { return "" }}
	err := rt.resolveCloudInitPassword([]Source{linuxSource(t, "a.yaml")})
	if err == nil || !strings.Contains(err.Error(), config.EnvCloudInitPassword) {
		t.Fatalf("want error naming %s, got %v", config.EnvCloudInitPassword, err)
	}
}

func TestResolveCloudInitPasswordEmptyPromptIsError(t *testing.T) {
	rt := &Runtime{Lookup: func(string) string { return "" }, Secret: func(string) (string, error) { return "", nil }}
	if err := rt.resolveCloudInitPassword([]Source{linuxSource(t, "a.yaml")}); err == nil {
		t.Error("empty password must be an error")
	}
}

func TestResolveCloudInitPasswordSkipsWindows(t *testing.T) {
	rt := &Runtime{Lookup: func(string) string { return "" }, Secret: func(string) (string, error) {
		t.Fatal("windows documents must not prompt for a password")
		return "", nil
	}}
	win := Source{Path: "w.yaml", VM: parseDoc(t, osDoc("windows", "9991010", ""))}
	if err := rt.resolveCloudInitPassword([]Source{win}); err != nil {
		t.Errorf("windows should need no password: %v", err)
	}
}

func TestCreateEnvVarsDoNotFillLinuxCloudInit(t *testing.T) {
	// For os linux, username and password must be in the document. The CLOUD_INIT_* env vars
	// no longer fill them in, so this document (no username) must still be rejected.
	api := newFake()
	h := newHarness(t, "", api)
	h.rt.Lookup = func(key string) string {
		switch key {
		case config.EnvCloudInitUsername:
			return "envuser"
		case config.EnvCloudInitPassword:
			return "envpass"
		}
		return ""
	}
	err := Create(context.Background(), h.rt,
		[]string{"../../testdata/invalid/missing-ci-username.yaml"}, nil, CreateOptions{})
	var le *LoadError
	if !errors.As(err, &le) {
		t.Fatalf("want LoadError, got %v", err)
	}
	if !strings.Contains(le.Error(), "specs.cloud-init.username: is required when metadata.labels.os is linux") {
		t.Errorf("missing username error: %v", le)
	}
	if len(api.setParams) != 0 {
		t.Errorf("nothing should be sent to Proxmox, got %d calls", len(api.setParams))
	}
}

func TestVolumeSizeParsing(t *testing.T) {
	cases := map[string]int64{
		"local-lvm:vm-1-disk-0,size=8G":           8192,
		"local:100/vm-100-disk-0.qcow2,size=512M": 512,
	}
	for in, want := range cases {
		got, ok := volumeSizeMiB(in)
		if !ok || got != want {
			t.Errorf("volumeSizeMiB(%q) = %d,%v; want %d", in, got, ok, want)
		}
	}
	if _, ok := volumeSizeMiB("local-lvm:vm-1-disk-0"); ok {
		t.Error("no size= should not parse")
	}
}

func TestGetReportsDetails(t *testing.T) {
	api := deleteFake()
	api.vms[1].MaxMem = 4096 * 1024 * 1024
	api.vms[1].Tags = "alice;web"
	h := newHarness(t, "", api)
	d, err := Get(context.Background(), h.rt, "staging", 101)
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "a" || d.Memory != "4G" || len(d.Tags) != 2 {
		t.Errorf("details = %+v", d)
	}
	if _, err := Get(context.Background(), h.rt, "staging", 999); err == nil {
		t.Error("missing VM must be an error")
	}
}
