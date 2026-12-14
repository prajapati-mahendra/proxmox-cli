package vm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func loadSample(t *testing.T, dir, file string) (*VirtualMachine, error) {
	t.Helper()
	path := filepath.Join("../../testdata", dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(path, data)
}

func TestUserDataValidSamplesAreValid(t *testing.T) {
	for _, file := range []string{
		"userdata-linux-key.yaml",
		"userdata-linux-password.yaml",
		"userdata-scriptpath.yaml",
		"userdata-windows-secure.yaml",
		"userdata-windows-password.yaml",
	} {
		t.Run(file, func(t *testing.T) {
			doc, err := loadSample(t, "valid", file)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if errs := Validate(doc); len(errs) != 0 {
				t.Fatalf("want no errors, got %v", errs)
			}
		})
	}
}

func TestUserDataSampleValues(t *testing.T) {
	doc, err := loadSample(t, "valid", "userdata-linux-key.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ud := doc.Specs.Userdata
	if ud == nil || !ud.WaitForScript() || !doc.Specs.ShouldStart() {
		t.Errorf("userdata/waitForCompletion/startOnCreate not read: %+v", doc.Specs)
	}
	if got := userDataTimeout(ud); got != 45*time.Minute {
		t.Errorf("timeout = %s", got)
	}
	if !ud.secureLogin(OSLinux) {
		t.Error("clientKey must select secure login on linux")
	}

	win, err := loadSample(t, "valid", "userdata-windows-secure.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !win.Specs.Userdata.secureLogin(OSWindows) {
		t.Error("clientCert and clientKey must select secure login on windows")
	}
}

func TestUserDataInvalidSamplesReportPath(t *testing.T) {
	cases := map[string]string{
		"userdata-missing-script.yaml":              "specs.userdata",
		"userdata-script-and-scriptpath.yaml":       "specs.userdata",
		"userdata-timeout-invalid.yaml":             "specs.userdata.timeout",
		"userdata-linux-key-without-publickey.yaml": "specs.cloud-init.ssh.publicKey",
		"userdata-linux-with-cert.yaml":             "specs.userdata.auth.clientCert",
		"userdata-windows-https-without-cert.yaml":  "specs.userdata.auth.clientCert",
		"userdata-start-false.yaml":                 "specs.userdata",
	}
	for file, wantPath := range cases {
		t.Run(file, func(t *testing.T) {
			doc, err := loadSample(t, "invalid", file)
			if err != nil {
				t.Fatalf("sample should parse: %v", err)
			}
			for _, e := range Validate(doc) {
				if e.Path == wantPath {
					return
				}
			}
			t.Errorf("no error at %q; got %v", wantPath, Validate(doc))
		})
	}
}

// Login names and the VM address must never be in the document. Username and password get a
// message that names the CLI flag; anything else is an unknown field.
func TestUserDataCredentialsAndAddressInYAMLAreRejected(t *testing.T) {
	cases := map[string]string{
		"userdata-username-in-yaml.yaml": "--user-data-user",
		"userdata-password-in-yaml.yaml": "--user-data-password",
		"userdata-ip-in-yaml.yaml":       "unknown field",
	}
	for file, want := range cases {
		t.Run(file, func(t *testing.T) {
			_, err := loadSample(t, "invalid", file)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want error containing %q, got %v", want, err)
			}
		})
	}
}

func TestScriptPathLoadsFileRelativeToDocument(t *testing.T) {
	doc, err := loadSample(t, "valid", "userdata-scriptpath.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got := doc.Specs.Userdata.ScriptContent()
	if !strings.Contains(got, "first boot from scriptPath") {
		t.Fatalf("script content not loaded from scripts/first-boot.sh: %q", got)
	}
	if doc.Specs.Userdata.Script != nil {
		t.Fatal("inline script must stay empty when scriptPath is used")
	}
}

func TestScriptPathMissingFileIsParseError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.yaml")
	data := []byte("apiVersion: tpx/v1beta1\nkind: VirtualMachine\nmetadata:\n  name: x\n  proxmox: {env: e, node: n, resourceGroup: r}\n  labels: {os: linux, templateId: \"1\", team: t}\nspecs:\n  image: 9000\n  userdata:\n    scriptPath: nope.sh\n  resources: {cpu: {core: 1}, memory: 1G, disk: 1G}\n")
	_, err := Parse(path, data)
	if err == nil || !strings.Contains(err.Error(), "specs.userdata.scriptPath: cannot read") {
		t.Fatalf("want scriptPath read error, got %v", err)
	}
}

// Each valid userdata YAML has a JSON twin with the same content, as vm.yaml and vm.json do.
func TestUserDataYAMLAndJSONMatch(t *testing.T) {
	for _, file := range []string{
		"userdata-linux-key",
		"userdata-linux-password",
		"userdata-scriptpath",
		"userdata-windows-password",
		"userdata-windows-secure",
	} {
		t.Run(file, func(t *testing.T) {
			y, err := loadSample(t, "valid", file+".yaml")
			if err != nil {
				t.Fatalf("yaml: %v", err)
			}
			j, err := loadSample(t, "valid", file+".json")
			if err != nil {
				t.Fatalf("json: %v", err)
			}
			if !reflect.DeepEqual(y, j) {
				t.Fatalf("YAML and JSON differ:\nyaml=%+v\njson=%+v", y, j)
			}
		})
	}
}
