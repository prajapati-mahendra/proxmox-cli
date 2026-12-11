package vm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

// osDoc returns a minimal document with the given os label and specs.cloud-init block (may be "").
func osDoc(osLabel, imageID, cloudInit string) string {
	labelLine := ""
	if osLabel != "" {
		labelLine = "    os: " + osLabel + "\n"
	}
	ci := ""
	if cloudInit != "" {
		ci = "  cloud-init:\n" + cloudInit
	}
	return `apiVersion: tpx/v1beta1
kind: VirtualMachine
metadata:
  name: os-test
  proxmox:
    env: staging
    node: pve1
    resourceGroup: pool
  labels:
` + labelLine + `    templateId: "` + imageID + `"
    team: tas
specs:
  image: ` + imageID + `
` + ci + `  resources:
    memory: 2G
    disk: 20G
`
}

const linuxCloudInit = `    username: ubuntu
    ciupgrade: false
`

func parseDoc(t *testing.T, body string) *VirtualMachine {
	t.Helper()
	doc, err := Parse("os.yaml", []byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return doc
}

func osErrors(t *testing.T, body string) []FieldError {
	t.Helper()
	var out []FieldError
	for _, e := range Validate(parseDoc(t, body)) {
		if strings.Contains(e.Path, "labels.os") || strings.Contains(e.Path, "cloud-init") {
			out = append(out, e)
		}
	}
	return out
}

func hasPath(errs []FieldError, path string) bool {
	for _, e := range errs {
		if e.Path == path {
			return true
		}
	}
	return false
}

func TestOSLabelRequired(t *testing.T) {
	errs := osErrors(t, osDoc("", "9000", linuxCloudInit))
	if !hasPath(errs, "metadata.labels.os") {
		t.Errorf("missing os should be an error, got %v", errs)
	}
}

func TestOSLabelOnlyWindowsOrLinux(t *testing.T) {
	errs := osErrors(t, osDoc("ubuntu", "9000", linuxCloudInit))
	if !hasPath(errs, "metadata.labels.os") {
		t.Errorf("os: ubuntu should be rejected, got %v", errs)
	}
	if errs := osErrors(t, osDoc("linux", "9000", linuxCloudInit)); len(errs) != 0 {
		t.Errorf("os: linux should be valid, got %v", errs)
	}
	if errs := osErrors(t, osDoc("windows", "9991010", "")); len(errs) != 0 {
		t.Errorf("os: windows without cloud-init should be valid, got %v", errs)
	}
}

func TestWindowsRejectsCloudInit(t *testing.T) {
	errs := osErrors(t, osDoc("windows", "9991010", linuxCloudInit))
	if !hasPath(errs, "specs.cloud-init") {
		t.Errorf("windows with cloud-init should be rejected, got %v", errs)
	}
}

func TestLinuxRequiresCloudInitFields(t *testing.T) {
	if errs := osErrors(t, osDoc("linux", "9000", "")); !hasPath(errs, "specs.cloud-init") {
		t.Errorf("linux without cloud-init should be rejected, got %v", errs)
	}
	noUser := "    ciupgrade: false\n"
	if errs := osErrors(t, osDoc("linux", "9000", noUser)); !hasPath(errs, "specs.cloud-init.username") {
		t.Errorf("linux without username should be rejected, got %v", errs)
	}
	noUpgrade := "    username: ubuntu\n"
	if errs := osErrors(t, osDoc("linux", "9000", noUpgrade)); !hasPath(errs, "specs.cloud-init.ciupgrade") {
		t.Errorf("linux without ciupgrade should be rejected, got %v", errs)
	}
}

func TestCreateRejectsOSMismatchWithTemplate(t *testing.T) {
	// Template 9000 is tagged ubuntu, so a windows document must be refused before cloning.
	api := newFake()
	h := newHarness(t, "", api)
	path := filepath.Join(t.TempDir(), "win.yaml")
	if err := os.WriteFile(path, []byte(osDoc("windows", "9000", "")), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Create(context.Background(), h.rt, []string{path}, nil, CreateOptions{})
	if err == nil || !strings.Contains(err.Error(), `metadata.labels.os is "windows" but template 9000 is tagged "ubuntu-22.04"`) {
		t.Fatalf("want os/template mismatch error, got %v", err)
	}
	if api.count("clone") != 0 {
		t.Errorf("nothing should be cloned, calls: %v", api.calls)
	}
}

func TestCreateWindowsSendsNoCloudInit(t *testing.T) {
	api := newFake()
	api.vms = append(api.vms, proxmox.VMResource{Type: "qemu", VMID: 9991010, Node: "pve1",
		Name: "win", Tags: "template;windows_server_2022-21h2", Template: 1})
	h := newHarness(t, "", api)
	path := filepath.Join(t.TempDir(), "win.yaml")
	if err := os.WriteFile(path, []byte(osDoc("windows", "9991010", "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Create(context.Background(), h.rt, []string{path}, nil, CreateOptions{}); err != nil {
		t.Fatalf("Create: %v\nstderr: %s", err, h.stderr.String())
	}
	for _, p := range api.setParams {
		if p.Get("ciuser") != "" || p.Get("cipassword") != "" || p.Get("ipconfig0") != "" {
			t.Errorf("windows VM must not get cloud-init settings: %v", p)
		}
	}
	if api.count("start") != 1 {
		t.Error("windows VM not started")
	}
}

func TestWindowsExamplesValidate(t *testing.T) {
	for _, f := range []string{"../../examples/windows-two-networks.yaml", "../../examples/windows-static-two-networks.yaml"} {
		if errs := Validate(load(t, f)); len(errs) != 0 {
			t.Errorf("%s: %v", f, errs)
		}
	}
}

func TestPasswordInDocumentIsRejected(t *testing.T) {
	doc := osDoc("linux", "9000", linuxCloudInit+"    password: change-me\n")
	_, err := Parse("os.yaml", []byte(doc))
	if err == nil || !strings.Contains(err.Error(), "specs.cloud-init.password is not allowed") {
		t.Fatalf("want password-in-document error, got %v", err)
	}
}
