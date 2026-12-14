// Package vm parses, validates, and applies VirtualMachine documents (spec §5–§8).
package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/prajapati-mahendra/proxmox/internal/config"
)

// Schema identifiers (spec §5.2).
const (
	APIVersion = "tpx/v1beta1"
	Kind       = "VirtualMachine"
)

// Default CPU topology (spec §5.2).
const defaultCPU = 1

var (
	labelPattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	imagePattern  = regexp.MustCompile(`^[0-9]+$`)
	memoryPattern = regexp.MustCompile(`^[0-9]+[MG]?$`)
	diskPattern   = regexp.MustCompile(`^[0-9]+[GM]$`)
	bridgePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`) // Linux interface names are at most 15 chars
	macPattern    = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)
)

// VirtualMachine is the declarative input document (spec §5.1). YAML and JSON both decode
// into this struct through the json tags.
type VirtualMachine struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Specs      Specs    `json:"specs"`
}

// Metadata identifies the VM and its target.
type Metadata struct {
	Name    string     `json:"name"`
	ID      *int       `json:"id,omitempty"`
	Proxmox ProxmoxRef `json:"proxmox"`
	Labels  Labels     `json:"labels"`
}

// Labels holds the named label fields. Only values are used as VM tags.
type Labels struct {
	CreatedBy        string `json:"createdBy,omitempty"`
	OS               string `json:"os"` // required: "windows" or "linux"
	TemplateID       string `json:"templateId"`
	Team             string `json:"team"`
	AdditionalLabels string `json:"additionalLabels,omitempty"`
}

// Supported values for metadata.labels.os.
const (
	OSWindows = "windows"
	OSLinux   = "linux"
)

// ProxmoxRef is the target environment, node, and resource group. The host
// comes from the per-environment config file (spec §3).
type ProxmoxRef struct {
	Env           string `json:"env"`
	Node          string `json:"node"`
	ResourceGroup string `json:"resourceGroup"`
}

// Specs holds the source template, cloud-init, userdata, and resources.
type Specs struct {
	Image         Scalar     `json:"image"`
	StartOnCreate *bool      `json:"startOnCreate,omitempty"` // start the VM after create; absent means true
	CloudInit     *CloudInit `json:"cloud-init"`
	Networks      []NIC      `json:"networks,omitempty"` // -> netN (list index N); optional
	Userdata      *Userdata  `json:"userdata,omitempty"` // script run inside the VM after it starts
	Resources     Resources  `json:"resources"`
}

// Userdata runs a script inside the VM. It runs only when startOnCreate is true. The VM's address
// is found on bridge vmbr0 through the QEMU guest agent, so it is not written in the document.
//
// Login: the username and password are never in the document. They come from the CLI
// (--user-data-user and --user-data-password). Auth.ClientCert and Auth.ClientKey select secure login:
//   - os: linux: clientKey is the SSH private key path (key login over SSH).
//   - os: windows: clientCert and clientKey are the PEM WinRM client certificate and key (over HTTPS).
//
// Without them, login is username and password (insecure).
type Userdata struct {
	// scriptFile is the content of ScriptPath, read by Parse. It is never in the document.
	scriptFile string

	Auth              *UserdataAuth `json:"auth,omitempty"`
	Script            *string       `json:"script,omitempty"`            // inline script, uploaded to the VM and started in the background
	ScriptPath        string        `json:"scriptPath,omitempty"`        // script file instead of script; relative paths are relative to the document's directory
	Timeout           string        `json:"timeout,omitempty"`           // Go duration, e.g. "30m"; bounds IP lookup, login, upload, and the wait; absent means 30m
	WaitForCompletion *bool         `json:"waitForCompletion,omitempty"` // CLI follows the script log until it finishes; absent means false
}

// ScriptContent returns the script text: the contents of ScriptPath when it is set (loaded by
// Parse), otherwise the inline Script. It is empty when neither is set.
func (u *Userdata) ScriptContent() string {
	if u.ScriptPath != "" {
		return u.scriptFile
	}
	if u.Script != nil {
		return *u.Script
	}
	return ""
}

// UserdataAuth holds the key material for secure login. The file paths are read at run time.
type UserdataAuth struct {
	ClientCert string `json:"clientCert,omitempty"` // os: windows only; PEM client certificate
	ClientKey  string `json:"clientKey,omitempty"`  // os: linux (SSH private key) or windows (PEM client key)
}

// WaitForScript reports whether the CLI should follow the userdata log until the script ends.
func (u *Userdata) WaitForScript() bool {
	return u != nil && u.WaitForCompletion != nil && *u.WaitForCompletion
}

// secureLogin reports whether the document selects key or certificate login for the guest.
func (u *Userdata) secureLogin(osLabel string) bool {
	if u == nil || u.Auth == nil {
		return false
	}
	if osLabel == OSWindows {
		return u.Auth.ClientCert != "" && u.Auth.ClientKey != ""
	}
	return u.Auth.ClientKey != ""
}

// ShouldStart reports whether the VM is started at the end of create. The default is true, which
// keeps the behaviour of documents written before startOnCreate existed.
func (s Specs) ShouldStart() bool {
	return s.StartOnCreate == nil || *s.StartOnCreate
}

// NIC is one virtual network interface attached to the VM. The list index in
// specs.networks is the Proxmox device number: networks[0] -> net0, networks[1] -> net1, ...
type NIC struct {
	Bridge string `json:"bridge"`        // Proxmox bridge name, e.g. vmbr0 (required)
	MAC    string `json:"mac,omitempty"` // optional MAC address; Proxmox generates one if empty
	Tag    *int   `json:"tag,omitempty"` // optional VLAN tag, 1-4094 (-> tag=N)
}

// CloudInit holds the cloud-init settings (spec §7).
// Applied after clone via PUT /api2/json/nodes/<node>/qemu/<vmid>/config.
type CloudInit struct {
	Username  string   `json:"username"`            // -> ciuser (required)
	Password  string   `json:"-"`                   // -> cipassword; never read from YAML (see Runtime.resolveCloudInitPassword)
	SSH       *SSH     `json:"ssh,omitempty"`       // -> sshkeys
	Network   *Network `json:"network,omitempty"`   // -> ipconfigN, nameserver, searchdomain
	CIUpgrade *bool    `json:"ciupgrade,omitempty"` // -> ciupgrade (0|1, Linux only); required for Linux
}

// SSH holds the optional SSH public key configuration.
type SSH struct {
	PublicKey string `json:"publicKey"` // path to file or inline key string
}

// Network holds IP configuration for one or more interfaces plus DNS settings.
// ipconfigN keys are dynamic (ipconfig0, ipconfig1, …) so this type uses custom JSON handling.
type Network struct {
	IPConfigs    map[int]IPConfig // key is N from ipconfigN; ipconfig0 → net0, etc.
	Nameserver   string           // -> nameserver
	SearchDomain string           // -> searchdomain
}

// IPConfig is one network interface's IP settings.
type IPConfig struct {
	IP      string `json:"ip"`                // x.x.x.x/cidr, x.x.x.x, or "dhcp"
	Subnet  string `json:"subnet,omitempty"`  // prefix length; required when IP is not CIDR
	Gateway string `json:"gateway,omitempty"` // required for static IP
}

// UnmarshalJSON decodes the network block, accepting dynamic ipconfigN keys alongside
// the fixed nameserver and searchdomain keys.
func (n *Network) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	n.IPConfigs = make(map[int]IPConfig)
	for key, val := range raw {
		switch key {
		case "nameserver":
			if err := json.Unmarshal(val, &n.Nameserver); err != nil {
				return fmt.Errorf("nameserver: %w", err)
			}
		case "searchdomain":
			if err := json.Unmarshal(val, &n.SearchDomain); err != nil {
				return fmt.Errorf("searchdomain: %w", err)
			}
		default:
			if !strings.HasPrefix(key, "ipconfig") {
				return fmt.Errorf("unknown network field %q", key)
			}
			numStr := strings.TrimPrefix(key, "ipconfig")
			num, err := strconv.Atoi(numStr)
			if err != nil || num < 0 {
				return fmt.Errorf("invalid network key %q: N must be a non-negative integer", key)
			}
			// Decode with unknown-field checking so typos in ip/subnet/gateway are caught.
			dec := json.NewDecoder(bytes.NewReader(val))
			dec.DisallowUnknownFields()
			var ic IPConfig
			if err := dec.Decode(&ic); err != nil {
				return fmt.Errorf("%s: %s", key, strings.TrimPrefix(err.Error(), "json: "))
			}
			n.IPConfigs[num] = ic
		}
	}
	return nil
}

// MarshalJSON writes the network block with sorted ipconfigN keys.
func (n Network) MarshalJSON() ([]byte, error) {
	m := make(map[string]any)
	keys := make([]int, 0, len(n.IPConfigs))
	for k := range n.IPConfigs {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		m[fmt.Sprintf("ipconfig%d", k)] = n.IPConfigs[k]
	}
	if n.Nameserver != "" {
		m["nameserver"] = n.Nameserver
	}
	if n.SearchDomain != "" {
		m["searchdomain"] = n.SearchDomain
	}
	return json.Marshal(m)
}

// Resources holds CPU, memory, and disk. Memory and disk are kept as written and parsed
// during validation.
type Resources struct {
	CPU    CPU    `json:"cpu"`
	Memory Scalar `json:"memory"`
	Disk   Scalar `json:"disk"`
}

// CPU holds core and socket counts. Nil means the default of 1.
type CPU struct {
	Core   *int `json:"core,omitempty"`
	Socket *int `json:"socket,omitempty"`
}

// Scalar is a value written as a string ("4G", "9000") or as a bare number (4096, 9000).
// Keeping numbers acceptable lets YAML and JSON use the same schema.
type Scalar string

// UnmarshalJSON accepts a JSON string or number.
func (q *Scalar) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*q = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*q = Scalar(str)
		return nil
	}
	*q = Scalar(s)
	return nil
}

// Cores returns the CPU core count, applying the default.
func (vm *VirtualMachine) Cores() int {
	if vm.Specs.Resources.CPU.Core == nil {
		return defaultCPU
	}
	return *vm.Specs.Resources.CPU.Core
}

// Sockets returns the CPU socket count, applying the default.
func (vm *VirtualMachine) Sockets() int {
	if vm.Specs.Resources.CPU.Socket == nil {
		return defaultCPU
	}
	return *vm.Specs.Resources.CPU.Socket
}

// CustomLabels splits the comma-separated additionalLabels into individual tags.
func (vm *VirtualMachine) CustomLabels() []string {
	if vm.Metadata.Labels.AdditionalLabels == "" {
		return nil
	}
	var out []string
	for _, s := range strings.Split(vm.Metadata.Labels.AdditionalLabels, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// FieldError is one validation problem, with the field path it applies to.
type FieldError struct {
	Path    string
	Message string
}

func (e FieldError) Error() string { return e.Path + ": " + e.Message }

// FileProblems groups every problem found in one input file.
type FileProblems struct {
	File     string
	Problems []string
}

// Parse decodes one document. The format comes from the extension: .yaml/.yml or .json.
// YAML is converted to JSON first, so both formats follow the same schema and produce
// identical structs. Unknown fields are rejected.
func Parse(path string, data []byte) (*VirtualMachine, error) {
	ext := strings.ToLower(filepath.Ext(path))
	var jsonBytes []byte
	switch ext {
	case ".json":
		jsonBytes = data
	case ".yaml", ".yml":
		var generic any
		if err := yaml.Unmarshal(data, &generic); err != nil {
			return nil, fmt.Errorf("invalid YAML: %s", yamlErrorText(err))
		}
		b, err := json.Marshal(generic)
		if err != nil {
			return nil, fmt.Errorf("invalid YAML: %v", err)
		}
		jsonBytes = b
	default:
		return nil, fmt.Errorf("unsupported file type %q: use .yaml, .yml, or .json", ext)
	}
	if err := rejectYAMLPassword(jsonBytes); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(jsonBytes))
	dec.DisallowUnknownFields()
	var doc VirtualMachine
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid document: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if ud := doc.Specs.Userdata; ud != nil && ud.ScriptPath != "" {
		// A relative scriptPath is relative to the document, so the file moves with it.
		p := expandHome(ud.ScriptPath)
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(path), p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("specs.userdata.scriptPath: cannot read %s: %v", p, err)
		}
		ud.scriptFile = string(b)
	}
	return &doc, nil
}

// rejectYAMLPassword refuses a document that carries specs.cloud-init.password. The password is
// never stored in a document: it comes from TPX_CLOUD_INIT_PASSWORD or a hidden prompt.
func rejectYAMLPassword(doc []byte) error {
	var probe struct {
		Specs struct {
			CloudInit map[string]json.RawMessage `json:"cloud-init"`
			Userdata  struct {
				Auth map[string]json.RawMessage `json:"auth"`
			} `json:"userdata"`
		} `json:"specs"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return nil // malformed shapes are reported by the strict decode below
	}
	if _, ok := probe.Specs.CloudInit["password"]; ok {
		return errors.New("specs.cloud-init.password is not allowed in a document: " +
			"set TPX_CLOUD_INIT_PASSWORD or enter the password at the prompt")
	}
	for _, key := range []string{"username", "password"} {
		if _, ok := probe.Specs.Userdata.Auth[key]; ok {
			return fmt.Errorf("specs.userdata.auth.%s is not allowed in a document: "+
				"pass --user-data-%s on the command line", key, map[string]string{"username": "user", "password": "password"}[key])
		}
	}
	return nil
}

func yamlErrorText(err error) string {
	// yaml errors can quote file content, so keep only the first line.
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// Validate checks every rule in spec §5.2–§5.4 and returns all problems found.
func Validate(vm *VirtualMachine) []FieldError {
	var errs []FieldError
	add := func(path, msg string) { errs = append(errs, FieldError{Path: path, Message: msg}) }

	if vm.APIVersion != APIVersion {
		add("apiVersion", fmt.Sprintf("must be %q", APIVersion))
	}
	if vm.Kind != Kind {
		add("kind", fmt.Sprintf("must be %q", Kind))
	}
	if vm.Metadata.Name == "" {
		add("metadata.name", "is required")
	}
	if vm.Metadata.ID != nil && *vm.Metadata.ID < 100 {
		add("metadata.id", "must be >= 100 (Proxmox reserves 0–99)")
	}
	if vm.Metadata.Proxmox.Env == "" {
		add("metadata.proxmox.env", "is required")
	} else if err := config.ValidateEnv(vm.Metadata.Proxmox.Env); err != nil {
		add("metadata.proxmox.env", "must contain only letters, digits, '_' and '-'")
	}
	if vm.Metadata.Proxmox.Node == "" {
		add("metadata.proxmox.node", "is required")
	}
	if vm.Metadata.Proxmox.ResourceGroup == "" {
		add("metadata.proxmox.resourceGroup", "is required")
	}

	labels := vm.Metadata.Labels
	if labels.TemplateID == "" {
		add("metadata.labels.templateId", "is required")
	} else if !labelPattern.MatchString(labels.TemplateID) {
		add("metadata.labels.templateId", fmt.Sprintf("%q must match [a-zA-Z0-9_-]+", labels.TemplateID))
	}
	if labels.Team == "" {
		add("metadata.labels.team", "is required")
	} else if !labelPattern.MatchString(labels.Team) {
		add("metadata.labels.team", fmt.Sprintf("%q must match [a-zA-Z0-9_-]+", labels.Team))
	}
	if labels.CreatedBy != "" && !labelPattern.MatchString(labels.CreatedBy) {
		add("metadata.labels.createdBy", fmt.Sprintf("%q must match [a-zA-Z0-9_-]+", labels.CreatedBy))
	}
	for _, part := range vm.CustomLabels() {
		if !labelPattern.MatchString(part) {
			add("metadata.labels.additionalLabels", fmt.Sprintf("%q must match [a-zA-Z0-9_-]+", part))
			break
		}
	}

	if vm.Specs.Image == "" {
		add("specs.image", "is required (source template VM ID)")
	} else if !imagePattern.MatchString(string(vm.Specs.Image)) || vm.Specs.Image == "0" {
		add("specs.image", "must be a numeric template VM ID")
	}
	validateOS(vm, add)
	validateUserData(vm, add)
	// When specs.networks is set, every ipconfigN must have a matching networks[N].
	if ci := vm.Specs.CloudInit; ci != nil && ci.Network != nil && len(vm.Specs.Networks) > 0 {
		for num := range ci.Network.IPConfigs {
			if num >= len(vm.Specs.Networks) {
				add(fmt.Sprintf("specs.cloud-init.network.ipconfig%d", num),
					fmt.Sprintf("has no matching specs.networks[%d]; specs.networks defines %s",
						num, describeNetworks(len(vm.Specs.Networks))))
			}
		}
	}
	for i, nic := range vm.Specs.Networks {
		prefix := fmt.Sprintf("specs.networks[%d]", i)
		if nic.Bridge == "" {
			add(prefix+".bridge", "is required")
		} else if !bridgePattern.MatchString(nic.Bridge) {
			add(prefix+".bridge", fmt.Sprintf("%q must be 1-15 characters of [A-Za-z0-9_.-]", nic.Bridge))
		}
		if nic.MAC != "" && !macPattern.MatchString(nic.MAC) {
			add(prefix+".mac", fmt.Sprintf("%q must be a MAC address like AA:BB:CC:DD:EE:FF", nic.MAC))
		}
		if nic.Tag != nil && (*nic.Tag < 1 || *nic.Tag > 4094) {
			add(prefix+".tag", fmt.Sprintf("%d must be a VLAN ID from 1 to 4094", *nic.Tag))
		}
	}

	if vm.Specs.Resources.CPU.Core != nil && *vm.Specs.Resources.CPU.Core < 1 {
		add("specs.resources.cpu.core", "must be a positive integer")
	}
	if vm.Specs.Resources.CPU.Socket != nil && *vm.Specs.Resources.CPU.Socket < 1 {
		add("specs.resources.cpu.socket", "must be a positive integer")
	}
	if _, err := ParseMemoryMiB(string(vm.Specs.Resources.Memory)); err != nil {
		add("specs.resources.memory", "must be a positive integer (MiB) or <int>M or <int>G")
	}
	if _, err := ParseDiskMiB(string(vm.Specs.Resources.Disk)); err != nil {
		add("specs.resources.disk", "must be <int>G or <int>M")
	}
	return errs
}

// validateOS checks metadata.labels.os and what it requires of specs.cloud-init.
// Windows templates do not use cloud-init, so the block must be absent. Linux templates need
// the block with username, password, and ciupgrade.
func validateOS(vm *VirtualMachine, add func(string, string)) {
	ci := vm.Specs.CloudInit
	switch vm.Metadata.Labels.OS {
	case "":
		add("metadata.labels.os", "is required (windows or linux)")
	case OSWindows:
		if ci != nil {
			add("specs.cloud-init", "must not be set when metadata.labels.os is windows (Windows templates do not use cloud-init)")
		}
	case OSLinux:
		if ci == nil {
			add("specs.cloud-init", "block is required when metadata.labels.os is linux")
			return
		}
		validateCloudInit(ci, add)
		if ci.Username == "" {
			add("specs.cloud-init.username", "is required when metadata.labels.os is linux")
		}
		if ci.CIUpgrade == nil {
			add("specs.cloud-init.ciupgrade", "is required when metadata.labels.os is linux")
		}
	default:
		add("metadata.labels.os", fmt.Sprintf("%q must be windows or linux", vm.Metadata.Labels.OS))
		if ci != nil {
			validateCloudInit(ci, add)
		}
	}
}

// validateCloudInit checks the cloud-init block (spec §7).
func validateCloudInit(ci *CloudInit, add func(string, string)) {
	// Username, password, and ciupgrade are required for os: linux; validateOS checks them.
	if ci.Network != nil {
		for num, ic := range ci.Network.IPConfigs {
			prefix := fmt.Sprintf("specs.cloud-init.network.ipconfig%d", num)
			if ic.IP == "" {
				add(prefix+".ip", "is required")
				continue
			}
			if strings.EqualFold(ic.IP, "dhcp") {
				if ic.Subnet != "" {
					add(prefix+".subnet", "must not be set when ip is dhcp")
				}
				if ic.Gateway != "" {
					add(prefix+".gateway", "must not be set when ip is dhcp")
				}
			} else {
				if ic.Gateway == "" {
					add(prefix+".gateway", "is required for static IP")
				}
				if isCIDR(ic.IP) {
					if ic.Subnet != "" {
						add(prefix+".subnet", "must not be set when ip is in CIDR notation")
					}
				} else if net.ParseIP(ic.IP) != nil {
					if ic.Subnet == "" {
						add(prefix+".subnet", "is required when ip is not in CIDR notation")
					}
				} else {
					add(prefix+".ip", fmt.Sprintf("%q is not a valid IP address or CIDR", ic.IP))
				}
			}
		}
	}
}

// describeNetworks names the NIC indexes defined by specs.networks, e.g. "net0 and net1".
func describeNetworks(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("net%d", i)
	}
	return strings.Join(names, ", ")
}

// isCIDR reports whether s is valid CIDR notation (e.g. "192.168.1.101/24").
func isCIDR(s string) bool {
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

// ParseMemoryMiB converts a memory value to MiB. A bare integer is MiB (spec §5.3).
func ParseMemoryMiB(s string) (int64, error) {
	if !memoryPattern.MatchString(s) {
		return 0, fmt.Errorf("invalid memory %q", s)
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mult = 1024
		s = strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		s = strings.TrimSuffix(s, "M")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid memory %q", s)
	}
	return n * mult, nil
}

// ParseDiskMiB converts <int>G or <int>M to MiB (spec §5.2, §5.3).
func ParseDiskMiB(s string) (int64, error) {
	if !diskPattern.MatchString(s) {
		return 0, fmt.Errorf("invalid disk %q", s)
	}
	mult := int64(1)
	if strings.HasSuffix(s, "G") {
		mult = 1024
	}
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid disk %q", s)
	}
	return n * mult, nil
}

// FormatMiB shows a MiB value in GiB when it is a whole multiple of 1024, else in MiB (spec §5.3).
func FormatMiB(mib int64) string {
	if mib > 0 && mib%1024 == 0 {
		return strconv.FormatInt(mib/1024, 10) + "G"
	}
	return strconv.FormatInt(mib, 10) + "M"
}

// LoadError reports that one or more input files are invalid. No VM is created when it is returned.
type LoadError struct {
	Files []FileProblems
}

func (e *LoadError) Error() string {
	var b strings.Builder
	for _, f := range e.Files {
		for _, p := range f.Problems {
			fmt.Fprintf(&b, "%s: %s\n", f.File, p)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// errNoFiles is returned when -f and -d give no input.
var errNoFiles = errors.New("no VM definition files given: use -f <file> or -d <dir>")
