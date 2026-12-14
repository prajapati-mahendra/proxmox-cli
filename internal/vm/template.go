package vm

// Template returns the example document shown by `get vm template` (spec §5.1, §10.1).
// Values are placeholders and are not valid until the user replaces them.
func Template() VirtualMachine {
	cores, sockets := 1, 1
	ciUpgrade := false
	startOnCreate := true
	waitForCompletion := false
	script := "<script-to-run-on-first-boot>"
	return VirtualMachine{
		APIVersion: APIVersion,
		Kind:       Kind,
		Metadata: Metadata{
			Name: "<vm-name>",
			Proxmox: ProxmoxRef{
				Env:           "<proxmox-env>",
				Node:          "<proxmox-cluster-node>",
				ResourceGroup: "<proxmox-resource-group>",
			},
			Labels: Labels{
				CreatedBy:        "<who-created-the-vm>",
				OS:               "<windows-or-linux>",
				TemplateID:       "<source-template-id>",
				Team:             "<for-which-team-it-is-created>",
				AdditionalLabels: "<additional-labels>",
			},
		},
		Specs: Specs{
			Image:         "<source-template-id>",
			StartOnCreate: &startOnCreate,
			Networks: []NIC{
				{Bridge: "<bridge-name>"}, // add "mac: <mac-address>" to set a fixed MAC (optional)
			},
			CloudInit: &CloudInit{
				Username: "<ci-username>",
				SSH:      &SSH{PublicKey: "<path-or-inline-key>"},
				Network: &Network{
					// A static IP takes CIDR notation (no subnet field); use "dhcp" to skip the gateway.
					IPConfigs: map[int]IPConfig{
						0: {IP: "<ip-address/cidr>", Gateway: "<gateway-ip>"},
					},
					Nameserver:   "<dns-server-ip>",
					SearchDomain: "<dns-search-domain>",
				},
				CIUpgrade: &ciUpgrade,
			},
			// Runs after the VM starts. Login is set with --user-data-user and --user-data-password
			// (or the secure-login fields in userdata.auth). Remove the block if no script is needed.
			Userdata: &Userdata{
				Script:            &script,
				Timeout:           "30m",
				WaitForCompletion: &waitForCompletion,
			},
			Resources: Resources{
				CPU:    CPU{Core: &cores, Socket: &sockets},
				Memory: "<memory>",
				Disk:   "<disk-size>",
			},
		},
	}
}
