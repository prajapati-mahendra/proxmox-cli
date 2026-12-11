package vm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func load(t *testing.T, path string) *VirtualMachine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(path, data)
	if err != nil {
		t.Fatalf("Parse(%s): %v", path, err)
	}
	return doc
}

func TestYAMLAndJSONProduceIdenticalStructs(t *testing.T) {
	y := load(t, "../../testdata/valid/vm.yaml")
	j := load(t, "../../testdata/valid/vm.json")
	if !reflect.DeepEqual(y, j) {
		t.Fatalf("YAML and JSON differ:\nyaml=%+v\njson=%+v", y, j)
	}
	if errs := Validate(y); len(errs) != 0 {
		t.Errorf("valid sample has errors: %v", errs)
	}
}

func TestValidSampleFieldValues(t *testing.T) {
	doc := load(t, "../../testdata/valid/vm.yaml")
	if doc.Cores() != 2 || doc.Sockets() != 1 {
		t.Errorf("cores/sockets = %d/%d", doc.Cores(), doc.Sockets())
	}
	l := doc.Metadata.Labels
	if l.CreatedBy != "alice" || l.TemplateID != "9000" || l.Team != "platform" {
		t.Errorf("labels = %+v", l)
	}
	if got := doc.CustomLabels(); !reflect.DeepEqual(got, []string{"web"}) {
		t.Errorf("custom labels = %v", got)
	}
}

func TestValidSampleCloudInitValues(t *testing.T) {
	doc := load(t, "../../testdata/valid/vm.yaml")
	ci := doc.Specs.CloudInit
	if ci == nil {
		t.Fatal("cloud-init is nil")
	}
	if ci.Username != "ubuntu" {
		t.Errorf("username = %q", ci.Username)
	}
	if ci.Password != "" {
		t.Errorf("password must not come from the document, got %q", ci.Password)
	}
	if ci.SSH == nil || ci.SSH.PublicKey == "" {
		t.Error("ssh.publicKey is missing")
	}
	if ci.CIUpgrade == nil || *ci.CIUpgrade {
		t.Error("ciupgrade should be false")
	}
	if ci.Network == nil {
		t.Fatal("network is nil")
	}
	ic, ok := ci.Network.IPConfigs[0]
	if !ok {
		t.Fatal("ipconfig0 missing")
	}
	if ic.IP != "10.0.0.10/24" || ic.Gateway != "10.0.0.1" {
		t.Errorf("ipconfig0 = %+v", ic)
	}
	if ci.Network.Nameserver != "10.0.0.2" {
		t.Errorf("nameserver = %q", ci.Network.Nameserver)
	}
	if ci.Network.SearchDomain != "example.com" {
		t.Errorf("searchdomain = %q", ci.Network.SearchDomain)
	}
}

// Each invalid sample breaks one rule. The test checks that the reported field path matches.
func TestInvalidSamplesReportFieldPath(t *testing.T) {
	cases := map[string]string{
		"bad-api-version.yaml":         "apiVersion",
		"bad-kind.yaml":                "kind",
		"missing-name.yaml":            "metadata.name",
		"missing-env.yaml":             "metadata.proxmox.env",
		"bad-env-name.yaml":            "metadata.proxmox.env",
		"missing-node.yaml":            "metadata.proxmox.node",
		"labels-too-few.yaml":          "metadata.labels.templateId",
		"label-with-space.yaml":        "metadata.labels.team",
		"label-with-dot.yaml":          "metadata.labels.additionalLabels",
		"image-not-numeric.yaml":       "specs.image",
		"missing-resource-group.yaml":  "metadata.proxmox.resourceGroup",
		"missing-cloud-init.yaml":      "specs.cloud-init",
		"bad-disk-unit.yaml":           "specs.resources.disk",
		"disk-without-unit.yaml":       "specs.resources.disk",
		"bad-memory.yaml":              "specs.resources.memory",
		"missing-memory.yaml":          "specs.resources.memory",
		"zero-cores.yaml":              "specs.resources.cpu.core",
		"dhcp-with-gateway.yaml":       "specs.cloud-init.network.ipconfig0.gateway",
		"static-without-gateway.yaml":  "specs.cloud-init.network.ipconfig0.gateway",
		"plain-ip-without-subnet.yaml": "specs.cloud-init.network.ipconfig0.subnet",
		"cidr-with-subnet.yaml":        "specs.cloud-init.network.ipconfig0.subnet",
	}
	for file, wantPath := range cases {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join("../../testdata/invalid", file)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(path, data)
			if err != nil {
				t.Fatalf("sample should parse but validate-fail: %v", err)
			}
			for _, e := range Validate(doc) {
				if e.Path == wantPath {
					return
				}
			}
			t.Errorf("no error at path %q; got %v", wantPath, Validate(doc))
		})
	}
}

func TestSyntaxAndSchemaErrorsAtParse(t *testing.T) {
	cases := map[string]string{
		"unknown-field.yaml": "unknown field",
		"syntax-error.json":  "invalid document",
	}
	for file, want := range cases {
		path := filepath.Join("../../testdata/invalid", file)
		data, _ := os.ReadFile(path)
		_, err := Parse(path, data)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err=%v, want containing %q", file, err, want)
		}
	}
}

func TestUnsupportedExtension(t *testing.T) {
	if _, err := Parse("vm.txt", []byte("{}")); err == nil {
		t.Error("expected error for .txt")
	}
}

func TestMemoryParsing(t *testing.T) {
	ok := map[string]int64{"4096": 4096, "4096M": 4096, "4G": 4096, "1G": 1024, "512M": 512}
	for in, want := range ok {
		got, err := ParseMemoryMiB(in)
		if err != nil || got != want {
			t.Errorf("ParseMemoryMiB(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "4GB", "-1", "", "4.5G", "G"} {
		if _, err := ParseMemoryMiB(bad); err == nil {
			t.Errorf("ParseMemoryMiB(%q) accepted", bad)
		}
	}
}

func TestMemoryDisplay(t *testing.T) {
	cases := map[int64]string{4096: "4G", 1024: "1G", 512: "512M", 1536: "1536M", 2048: "2G"}
	for in, want := range cases {
		if got := FormatMiB(in); got != want {
			t.Errorf("FormatMiB(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDiskParsing(t *testing.T) {
	ok := map[string]int64{"2G": 2048, "512M": 512, "20G": 20480}
	for in, want := range ok {
		got, err := ParseDiskMiB(in)
		if err != nil || got != want {
			t.Errorf("ParseDiskMiB(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"2", "2T", "2GB", "0G", "G"} {
		if _, err := ParseDiskMiB(bad); err == nil {
			t.Errorf("ParseDiskMiB(%q) accepted", bad)
		}
	}
}

func TestCPUDefaults(t *testing.T) {
	var doc VirtualMachine
	if doc.Cores() != 1 || doc.Sockets() != 1 {
		t.Errorf("defaults = %d/%d, want 1/1", doc.Cores(), doc.Sockets())
	}
}

func TestMemoryAcceptsBareNumberInJSON(t *testing.T) {
	doc, err := Parse("vm.json", []byte(`{"specs":{"resources":{"memory":4096}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Specs.Resources.Memory != "4096" {
		t.Errorf("memory = %q", doc.Specs.Resources.Memory)
	}
}

func TestTemplateIsPlaceholderDocument(t *testing.T) {
	tpl := Template()
	if tpl.APIVersion != APIVersion || tpl.Kind != Kind {
		t.Errorf("template header wrong: %+v", tpl)
	}
	if tpl.Specs.CloudInit == nil {
		t.Error("template must include the cloud-init block")
	}
	if tpl.Specs.CloudInit.Network == nil || len(tpl.Specs.CloudInit.Network.IPConfigs) == 0 {
		t.Error("template must include a network.ipconfig0 example")
	}
}

func TestBuildIPConfigValue(t *testing.T) {
	cases := []struct {
		name string
		ic   IPConfig
		want string
	}{
		{"dhcp", IPConfig{IP: "dhcp"}, "ip=dhcp"},
		{"cidr static", IPConfig{IP: "192.168.1.101/24", Gateway: "192.168.1.1"}, "ip=192.168.1.101/24,gw=192.168.1.1"},
		{"plain+subnet", IPConfig{IP: "192.168.1.101", Subnet: "24", Gateway: "192.168.1.1"}, "ip=192.168.1.101/24,gw=192.168.1.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildIPConfigValue(tc.ic)
			if got != tc.want {
				t.Errorf("buildIPConfigValue(%+v) = %q, want %q", tc.ic, got, tc.want)
			}
		})
	}
}

func TestIsCIDR(t *testing.T) {
	for _, s := range []string{"10.0.0.1/24", "192.168.1.0/16"} {
		if !isCIDR(s) {
			t.Errorf("isCIDR(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"10.0.0.1", "dhcp", "not-an-ip"} {
		if isCIDR(s) {
			t.Errorf("isCIDR(%q) = true, want false", s)
		}
	}
}

func TestCloudInitMinimal(t *testing.T) {
	// A cloud-init block with only a username should be valid; the password is not in documents.
	doc := `{
		"apiVersion": "tpx/v1beta1",
		"kind": "VirtualMachine",
		"metadata": {"name": "x", "proxmox": {"env": "staging", "node": "n", "resourceGroup": "rg"},
			"labels": {"os": "linux", "templateId": "1", "team": "t"}},
		"specs": {"image": 1, "cloud-init": {"username": "u", "ciupgrade": false},
			"resources": {"memory": "1G", "disk": "1G"}}
	}`
	vm, err := Parse("test.json", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if errs := Validate(vm); len(errs) != 0 {
		t.Errorf("minimal cloud-init should be valid, got: %v", errs)
	}
}

func TestMultipleIPConfigs(t *testing.T) {
	doc := `{
		"apiVersion": "tpx/v1beta1",
		"kind": "VirtualMachine",
		"metadata": {"name": "x", "proxmox": {"env": "staging", "node": "n", "resourceGroup": "rg"},
			"labels": {"os": "linux", "templateId": "1", "team": "t"}},
		"specs": {"image": 1, "cloud-init": {
			"username": "u", "ciupgrade": false,
			"network": {
				"ipconfig0": {"ip": "10.0.0.1/24", "gateway": "10.0.0.1"},
				"ipconfig1": {"ip": "dhcp"}
			}
		}, "resources": {"memory": "1G", "disk": "1G"}}
	}`
	vm, err := Parse("test.json", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if errs := Validate(vm); len(errs) != 0 {
		t.Errorf("multi-ipconfig should be valid, got: %v", errs)
	}
	if len(vm.Specs.CloudInit.Network.IPConfigs) != 2 {
		t.Errorf("expected 2 ipconfigs, got %d", len(vm.Specs.CloudInit.Network.IPConfigs))
	}
}
