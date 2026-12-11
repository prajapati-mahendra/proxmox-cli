package vm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

func TestNetworkParams(t *testing.T) {
	nics := []NIC{
		{Bridge: "vmbr0"},
		{Bridge: "DTPVLANS", MAC: "AA:BB:CC:DD:EE:01"},
		{Bridge: "env402", MAC: "aa:bb:cc:dd:ee:02"},
	}
	p := networkParams(nics)
	want := map[string]string{
		"net0": "model=virtio,bridge=vmbr0",
		"net1": "model=virtio,bridge=DTPVLANS,macaddr=AA:BB:CC:DD:EE:01",
		"net2": "model=virtio,bridge=env402,macaddr=aa:bb:cc:dd:ee:02",
	}
	if len(p) != len(want) {
		t.Errorf("params = %v, want %d keys", p, len(want))
	}
	for k, v := range want {
		if p.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, p.Get(k), v)
		}
	}
}

func TestNetworkParamsWithTag(t *testing.T) {
	tag := 100
	p := networkParams([]NIC{{Bridge: "DTPVLANS", Tag: &tag, MAC: "AA:BB:CC:DD:EE:01"}})
	want := "model=virtio,bridge=DTPVLANS,tag=100,macaddr=AA:BB:CC:DD:EE:01"
	if p.Get("net0") != want {
		t.Errorf("net0 = %q, want %q", p.Get("net0"), want)
	}
}

func TestNetworkParamsEmptyLeavesTemplateNICs(t *testing.T) {
	if p := networkParams(nil); len(p) != 0 {
		t.Errorf("expected no net params, got %v", p)
	}
}

func TestValidateNetworks(t *testing.T) {
	base := func(nics []NIC) *VirtualMachine {
		vm := Template()
		vm.Metadata.Name = "vm"
		vm.Metadata.Proxmox = ProxmoxRef{Env: "staging", Node: "pve1", ResourceGroup: "pool"}
		vm.Metadata.Labels.TemplateID = "9000"
		vm.Metadata.Labels.Team = "tas"
		vm.Specs.Image = "9000"
		vm.Specs.CloudInit = &CloudInit{Username: "u", Password: "p"}
		vm.Specs.Resources = Resources{Memory: "4G", Disk: "20G"}
		vm.Specs.Networks = nics
		return &vm
	}
	cases := []struct {
		name string
		nics []NIC
		path string // expected field path, empty when valid
	}{
		{"valid multiple bridges", []NIC{{Bridge: "vmbr0"}, {Bridge: "DTPVLANS", MAC: "AA:BB:CC:DD:EE:FF"}, {Bridge: "env402"}}, ""},
		{"missing bridge", []NIC{{Bridge: ""}}, "specs.networks[0].bridge"},
		{"bridge too long", []NIC{{Bridge: "averylongbridge1"}}, "specs.networks[0].bridge"},
		{"bridge bad chars", []NIC{{Bridge: "vmbr 0"}}, "specs.networks[0].bridge"},
		{"bad mac", []NIC{{Bridge: "vmbr0"}, {Bridge: "vmbr0", MAC: "AA:BB:CC:DD:EE"}}, "specs.networks[1].mac"},
		{"mac with dash", []NIC{{Bridge: "vmbr0", MAC: "AA-BB-CC-DD-EE-FF"}}, "specs.networks[0].mac"},
		{"valid tag", []NIC{{Bridge: "DTPVLANS", Tag: intPtr(4094)}}, ""},
		{"tag zero", []NIC{{Bridge: "DTPVLANS", Tag: intPtr(0)}}, "specs.networks[0].tag"},
		{"tag too large", []NIC{{Bridge: "DTPVLANS", Tag: intPtr(4095)}}, "specs.networks[0].tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := Validate(base(tc.nics))
			if tc.path == "" {
				for _, e := range errs {
					if strings.HasPrefix(e.Path, "specs.networks") {
						t.Errorf("unexpected error: %v", e)
					}
				}
				return
			}
			found := false
			for _, e := range errs {
				if e.Path == tc.path {
					found = true
				}
			}
			if !found {
				t.Errorf("want error at %s, got %v", tc.path, errs)
			}
		})
	}
}

func TestParseNetworksYAML(t *testing.T) {
	data := []byte(`apiVersion: tpx/v1beta1
kind: VirtualMachine
metadata:
  name: web-01
  proxmox: {env: staging, node: pve1, resourceGroup: pool}
  labels: {templateId: "9000", team: tas}
specs:
  image: 9000
  networks:
    - bridge: vmbr0
      mac: AA:BB:CC:DD:EE:01
    - bridge: DTPVLANS
  cloud-init: {username: u, ciupgrade: false}
  resources: {memory: 4G, disk: 20G}
`)
	doc, err := Parse("vm.yaml", data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(doc.Specs.Networks) != 2 {
		t.Fatalf("networks = %+v", doc.Specs.Networks)
	}
	if doc.Specs.Networks[0].Bridge != "vmbr0" || doc.Specs.Networks[0].MAC != "AA:BB:CC:DD:EE:01" {
		t.Errorf("nic0 = %+v", doc.Specs.Networks[0])
	}
	if doc.Specs.Networks[1].Bridge != "DTPVLANS" || doc.Specs.Networks[1].MAC != "" {
		t.Errorf("nic1 = %+v", doc.Specs.Networks[1])
	}
}

func TestTemplateIncludesNetworks(t *testing.T) {
	tpl := Template()
	if len(tpl.Specs.Networks) == 0 {
		t.Error("template must include a networks example")
	}
}

func intPtr(i int) *int { return &i }

// sourceWithNetworks parses the example document and replaces its networks block.
func sourceWithNetworks(t *testing.T, nics []NIC) []Source {
	t.Helper()
	doc := load(t, "../../examples/two-networks.yaml")
	doc.Specs.Networks = nics
	return []Source{{Path: "two-networks.yaml", VM: doc}}
}

func TestCheckBridgesListsAvailableWhenMissing(t *testing.T) {
	api := newFake()
	api.bridges = []string{"vmbr0", "env402"}
	h := newHarness(t, "", api)
	srcs := sourceWithNetworks(t, []NIC{{Bridge: "vmbr0"}, {Bridge: "rnv402"}})
	err := h.rt.checkBridges(context.Background(), srcs)
	var le *LoadError
	if !errors.As(err, &le) {
		t.Fatalf("want LoadError, got %v", err)
	}
	msg := le.Error()
	if !strings.Contains(msg, `specs.networks[1].bridge: "rnv402" is not a bridge`) {
		t.Errorf("missing mismatch message: %s", msg)
	}
	if !strings.Contains(msg, "available bridges: vmbr0, env402") {
		t.Errorf("available bridges not listed: %s", msg)
	}
}

func TestCheckBridgesPassesWhenAllExist(t *testing.T) {
	api := newFake()
	api.bridges = []string{"vmbr0", "DTPVLANS", "env402"}
	h := newHarness(t, "", api)
	if err := h.rt.checkBridges(context.Background(), sourceWithNetworks(t, []NIC{{Bridge: "vmbr0"}, {Bridge: "DTPVLANS"}})); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateIPConfigWithoutNetworkEntry(t *testing.T) {
	doc := load(t, "../../examples/two-networks.yaml")
	doc.Specs.Networks = doc.Specs.Networks[:1] // ipconfig1 now has no networks[1]
	found := false
	for _, e := range Validate(doc) {
		if e.Path == "specs.cloud-init.network.ipconfig1" {
			found = true
			if !strings.Contains(e.Message, "net0") {
				t.Errorf("message should list defined networks: %q", e.Message)
			}
		}
	}
	if !found {
		t.Error("expected alignment error for ipconfig1")
	}
}

func TestIsBridgeType(t *testing.T) {
	cases := map[string]bool{
		"bridge":     true, // Linux bridge
		"OVSBridge":  true, // Open vSwitch bridge, shown as "OVS Bridge" in the UI
		"OVS Bridge": true,
		"bond":       false,
		"OVSBond":    false,
		"eth":        false,
		"vnet":       false,
	}
	for typ, want := range cases {
		if got := proxmox.IsBridgeType(typ); got != want {
			t.Errorf("IsBridgeType(%q) = %v, want %v", typ, got, want)
		}
	}
}

func TestIsWindowsTag(t *testing.T) {
	for tag, want := range map[string]bool{"windows-2022": true, "Windows-2022": true, "ubuntu-24": false, "kali": false} {
		if got := IsWindowsTag(tag); got != want {
			t.Errorf("IsWindowsTag(%q) = %v, want %v", tag, got, want)
		}
	}
}
