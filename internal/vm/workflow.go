package vm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prajapati-mahendra/proxmox/internal/auth"
	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/progress"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
	"github.com/prajapati-mahendra/proxmox/internal/ssh"
)

// Runtime holds the dependencies of the workflows. Tests replace Factory and set Poll to 0.
type Runtime struct {
	Home    string
	Lookup  func(string) string
	Factory auth.APIFactory
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	TTY     bool          // stdout is a terminal: draw the in-place progress bar
	Poll    time.Duration // task polling interval
	User    func() (string, error)
	// Secret asks for a value with input hidden. It is nil when no terminal is available.
	Secret func(prompt string) (string, error)
	// Guest connects to a VM for specs.userdata. Nil means remote.Dial.
	Guest GuestDialer

	apis map[string]proxmox.API
}

// DefaultPoll is the task polling interval used when Runtime.Poll is zero.
const DefaultPoll = 2 * time.Second

// CreateOptions controls the create workflow.
type CreateOptions struct {
	TaskTimeout time.Duration
	SSHCheck    bool
	SSHTimeout  time.Duration
	// UserDataUser and UserDataPassword are the login for specs.userdata. They come only from the CLI.
	// The password is needed only for password login (see needsUserDataPassword).
	UserDataUser     string
	UserDataPassword string
}

// createSteps is the number of progress steps per VM: clone, configure, resize,
// cloud-init, tags, start.
const createSteps = 6

// Create validates every input file and resolves every environment before any API call.
// If anything is wrong, it returns the errors and creates nothing. Otherwise it creates the
// VMs in input order, and stops at the first failure.
func Create(ctx context.Context, rt *Runtime, files, dirs []string, o CreateOptions) error {
	paths, err := CollectFiles(files, dirs)
	if err != nil {
		return err
	}
	sources, err := LoadFiles(paths)
	if err != nil {
		return err
	}
	if err := rt.preflight(sources); err != nil {
		return err
	}
	if err := rt.resolveCloudInitPassword(sources); err != nil {
		return err
	}
	userDataPassword, err := rt.resolveUserDataPassword(sources, o)
	if err != nil {
		return err
	}
	o.UserDataPassword = userDataPassword
	if err := rt.checkBridges(ctx, sources); err != nil {
		return err
	}
	for _, src := range sources {
		vmid, err := rt.createOne(ctx, src.VM, o)
		if err != nil {
			return fmt.Errorf("creating %s (%s): %w", src.VM.Metadata.Name, src.Path, err)
		}
		fmt.Fprintf(rt.Stdout, "Created VM %d %q on node %s (env %s)\n",
			vmid, src.VM.Metadata.Name, src.VM.Metadata.Proxmox.Node, src.VM.Metadata.Proxmox.Env)
	}
	return nil
}

// preflight resolves each environment's credentials. Failures are reported as one LoadError.
func (rt *Runtime) preflight(sources []Source) error {
	rt.apis = map[string]proxmox.API{}
	var bad []FileProblems
	for _, src := range sources {
		env := src.VM.Metadata.Proxmox.Env
		if _, ok := rt.apis[env]; !ok {
			res, err := auth.Resolve(rt.Home, env, rt.Lookup)
			if err != nil {
				bad = append(bad, FileProblems{File: src.Path, Problems: []string{err.Error()}})
				continue
			}
			api, err := rt.Factory(res.Conn)
			if err != nil {
				bad = append(bad, FileProblems{File: src.Path, Problems: []string{err.Error()}})
				continue
			}
			rt.apis[env] = api
		}
	}
	if len(bad) > 0 {
		return &LoadError{Files: bad}
	}
	return nil
}

// checkBridges confirms that every bridge in specs.networks exists on the target node.
// A mismatch is reported with the bridges the node does have, and nothing is created.
func (rt *Runtime) checkBridges(ctx context.Context, sources []Source) error {
	type target struct{ env, node string }
	available := map[target][]string{}
	var bad []FileProblems
	for _, src := range sources {
		doc := src.VM
		if len(doc.Specs.Networks) == 0 {
			continue
		}
		t := target{doc.Metadata.Proxmox.Env, doc.Metadata.Proxmox.Node}
		avail, ok := available[t]
		if !ok {
			api, err := rt.api(t.env)
			if err != nil {
				return err
			}
			avail, err = api.ListBridges(ctx, t.node)
			if err != nil {
				return fmt.Errorf("list bridges on node %s: %w", t.node, err)
			}
			available[t] = avail
		}
		var problems []string
		for i, nic := range doc.Specs.Networks {
			if !slices.Contains(avail, nic.Bridge) {
				problems = append(problems, fmt.Sprintf(
					"specs.networks[%d].bridge: %q is not a bridge on node %s; available bridges: %s",
					i, nic.Bridge, t.node, listOrNone(avail)))
			}
		}
		if len(problems) > 0 {
			bad = append(bad, FileProblems{File: src.Path, Problems: problems})
		}
	}
	if len(bad) > 0 {
		return &LoadError{Files: bad}
	}
	return nil
}

// listOrNone joins names with ", ", or returns "none" when the list is empty.
func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func (rt *Runtime) api(env string) (proxmox.API, error) {
	if api, ok := rt.apis[env]; ok {
		return api, nil
	}
	res, err := auth.Resolve(rt.Home, env, rt.Lookup)
	if err != nil {
		return nil, err
	}
	api, err := rt.Factory(res.Conn)
	if err != nil {
		return nil, err
	}
	if rt.apis == nil {
		rt.apis = map[string]proxmox.API{}
	}
	rt.apis[env] = api
	return api, nil
}

func (rt *Runtime) poll() time.Duration {
	if rt.Poll <= 0 {
		return DefaultPoll
	}
	return rt.Poll
}

func (rt *Runtime) creator() (string, error) {
	if rt.User != nil {
		return rt.User()
	}
	if u := os.Getenv("USER"); u != "" {
		return u, nil
	}
	cur, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("cannot determine ${USER}: %w", err)
	}
	return cur.Username, nil
}

// createOne runs the creation sequence in spec §8.1 for one VM.
func (rt *Runtime) createOne(ctx context.Context, doc *VirtualMachine, o CreateOptions) (int, error) {
	api, err := rt.api(doc.Metadata.Proxmox.Env)
	if err != nil {
		return 0, err
	}
	timeout := o.TaskTimeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	poll := rt.poll()

	// Find the template and its node and tags.
	templateID, err := strconv.Atoi(string(doc.Specs.Image))
	if err != nil {
		return 0, fmt.Errorf("specs.image: %w", err)
	}
	vms, err := api.ListVMs(ctx)
	if err != nil {
		return 0, err
	}
	var tpl *proxmox.VMResource
	for i := range vms {
		if vms[i].VMID == templateID {
			tpl = &vms[i]
			break
		}
	}
	if tpl == nil {
		return 0, fmt.Errorf("template VM %d not found in the cluster", templateID)
	}
	osTag, ok := FindOSTag(tpl.Tags)
	if !ok {
		fmt.Fprintf(rt.Stderr, "warning: template %d has no windows, ubuntu, or kali tag; no OS tag set\n", templateID)
	}
	// metadata.labels.os must agree with the template's OS tag, so a Linux document cannot
	// clone a Windows template (or the reverse). Nothing has been created yet at this point.
	if ok && IsWindowsTag(osTag) != (doc.Metadata.Labels.OS == OSWindows) {
		return 0, fmt.Errorf("metadata.labels.os is %q but template %d is tagged %q",
			doc.Metadata.Labels.OS, templateID, osTag)
	}
	creator := doc.Metadata.Labels.CreatedBy
	if creator == "" {
		creator, err = rt.creator()
		if err != nil {
			return 0, err
		}
	}
	tags := BuildTags(creator, doc.Metadata.Labels.TemplateID, osTag, doc.Metadata.Labels.Team, doc.CustomLabels())

	node := doc.Metadata.Proxmox.Node
	var vmid int
	if doc.Metadata.ID != nil {
		vmid = *doc.Metadata.ID
	} else {
		vmid, err = api.NextID(ctx)
		if err != nil {
			return 0, err
		}
	}

	bar := progress.New(rt.Stderr, rt.TTY, createSteps)
	bar.Start("Cloning")
	upid, err := api.Clone(ctx, tpl.Node, templateID, proxmox.CloneRequest{
		NewID: vmid, Name: doc.Metadata.Name, Target: node,
		Pool: doc.Metadata.Proxmox.ResourceGroup,
	})
	if err != nil {
		return 0, err
	}
	logStart := 0
	if err := proxmox.WaitTask(ctx, api, upid, timeout, poll, func(st proxmox.TaskStatus) {
		if st.PctDone > 0 {
			bar.SetPercent(int(st.PctDone * 100))
			return
		}
		if !st.Running {
			return
		}
		pct, next := parseLogProgress(ctx, api, upid, logStart)
		logStart = next
		if pct > 0 {
			bar.SetPercent(pct)
		}
	}); err != nil {
		return 0, fmt.Errorf("clone: %w", err)
	}

	bar.Step("Configuring")
	cfg := networkParams(doc.Specs.Networks)
	cfg.Set("cores", strconv.Itoa(doc.Cores()))
	cfg.Set("sockets", strconv.Itoa(doc.Sockets()))
	cfg.Set("memory", memoryParam(doc))
	if doc.Specs.Userdata != nil {
		// The guest agent reports the VM's address for userdata. It is off unless enabled here.
		cfg.Set("agent", "1")
	}
	if err := api.SetConfig(ctx, node, vmid, cfg); err != nil {
		return 0, fmt.Errorf("configure: %w", err)
	}

	bar.Step("Resizing disk")
	if err := rt.resizeDisk(ctx, api, node, vmid, doc, timeout, poll); err != nil {
		return 0, err
	}

	bar.Step("Cloud-init")
	// Windows templates have no cloud-init, so nothing is sent for them.
	if doc.Specs.CloudInit != nil {
		if err := api.SetConfig(ctx, node, vmid, cloudInitParams(doc.Specs.CloudInit)); err != nil {
			return 0, fmt.Errorf("cloud-init: %w", err)
		}
	}

	bar.Step("Tagging")
	if err := api.SetConfig(ctx, node, vmid, url.Values{"tags": {strings.Join(tags, ";")}}); err != nil {
		return 0, fmt.Errorf("tags: %w", err)
	}

	if !doc.Specs.ShouldStart() {
		bar.Finish("Done")
		fmt.Fprintf(rt.Stdout, "VM %d created and left stopped (startOnCreate is false)\n", vmid)
	} else {
		bar.Step("Starting")
		upid, err = api.Start(ctx, node, vmid)
		if err != nil {
			return 0, err
		}
		if err := proxmox.WaitTask(ctx, api, upid, timeout, poll, func(st proxmox.TaskStatus) {
			bar.SetPercent(int(st.PctDone * 100))
		}); err != nil {
			return 0, fmt.Errorf("start: %w", err)
		}
		if doc.Specs.Userdata != nil {
			bar.Step("User data")
			if err := rt.runUserDataStep(ctx, api, node, vmid, doc, o, bar); err != nil {
				return 0, err
			}
		} else {
			bar.Finish("Done")
		}
	}

	if o.SSHCheck && !doc.Specs.ShouldStart() {
		fmt.Fprintf(rt.Stdout, "SSH check: skipped, VM %d is not started\n", vmid)
	} else if o.SSHCheck {
		// Windows guests do not run SSH by default, so the SSH check cannot apply to them.
		if IsWindowsTag(osTag) {
			fmt.Fprintf(rt.Stdout, "SSH check: skipped for Windows VM %d\n", vmid)
		} else if err := rt.sshCheck(ctx, api, node, vmid, doc, o.SSHTimeout); err != nil {
			return 0, err
		}
	}
	return vmid, nil
}

// resizeDisk grows the boot disk to the requested size. It never shrinks a disk.
func (rt *Runtime) resizeDisk(ctx context.Context, api proxmox.API, node string, vmid int, doc *VirtualMachine, timeout, poll time.Duration) error {
	want, err := ParseDiskMiB(string(doc.Specs.Resources.Disk))
	if err != nil {
		return err
	}
	cfg, err := api.GetConfig(ctx, node, vmid)
	if err != nil {
		return fmt.Errorf("resize: %w", err)
	}
	// ASSUMPTION(2): the boot disk is the first of scsi0, virtio0, sata0, ide0 present in the
	// cloned config. Multi-disk templates may need a different rule.
	var disk, volume string
	for _, k := range []string{"scsi0", "virtio0", "sata0", "ide0"} {
		if v, ok := cfg[k]; ok && !strings.Contains(v, "media=cdrom") {
			disk, volume = k, v
			break
		}
	}
	if disk == "" {
		return errors.New("resize: no boot disk found in the cloned VM config")
	}
	cur, ok := volumeSizeMiB(volume)
	if !ok {
		return fmt.Errorf("resize: cannot read current size of %s", disk)
	}
	switch {
	case want > cur:
		upid, err := api.Resize(ctx, node, vmid, disk, strconv.FormatInt(want, 10)+"M")
		if err != nil {
			return fmt.Errorf("resize: %w", err)
		}
		if err := proxmox.WaitTask(ctx, api, upid, timeout, poll, nil); err != nil {
			return fmt.Errorf("resize: %w", err)
		}
	case want < cur:
		fmt.Fprintf(rt.Stderr, "warning: requested disk %s is smaller than the template disk %s; not shrinking\n",
			FormatMiB(want), FormatMiB(cur))
	}
	return nil
}

// volumeSizeMiB reads size=<n><K|M|G|T> from a Proxmox disk string.
func volumeSizeMiB(volume string) (int64, bool) {
	for _, part := range strings.Split(volume, ",") {
		v, ok := strings.CutPrefix(part, "size=")
		if !ok {
			continue
		}
		mult := map[byte]float64{'K': 1.0 / 1024, 'M': 1, 'G': 1024, 'T': 1024 * 1024}
		if len(v) < 2 {
			return 0, false
		}
		m, ok := mult[v[len(v)-1]]
		if !ok {
			return 0, false
		}
		n, err := strconv.ParseFloat(v[:len(v)-1], 64)
		if err != nil {
			return 0, false
		}
		return int64(n * m), true
	}
	return 0, false
}

// networkParams maps specs.networks to Proxmox netN parameters. The list index is N.
// Each value is "model=virtio,bridge=<bridge>" with ",tag=<vlan>" and ",macaddr=<mac>" appended
// when set. An empty list yields no parameters, so NICs cloned from the template stay as they are.
func networkParams(nics []NIC) url.Values {
	p := url.Values{}
	for i, nic := range nics {
		val := "model=virtio,bridge=" + nic.Bridge
		if nic.Tag != nil {
			val += ",tag=" + strconv.Itoa(*nic.Tag)
		}
		if nic.MAC != "" {
			val += ",macaddr=" + nic.MAC
		}
		p.Set(fmt.Sprintf("net%d", i), val)
	}
	return p
}

// memoryParam returns the Proxmox memory value in MiB.
func memoryParam(doc *VirtualMachine) string {
	mib, _ := ParseMemoryMiB(string(doc.Specs.Resources.Memory))
	return strconv.FormatInt(mib, 10)
}

// resolveCloudInitPassword sets the cloud-init password on every os: linux document. The
// password is never read from YAML. It comes from TPX_CLOUD_INIT_PASSWORD, or is asked for once,
// with input hidden, when a terminal is available. Nothing is created until this succeeds.
func (rt *Runtime) resolveCloudInitPassword(sources []Source) error {
	var linux []*VirtualMachine
	for _, src := range sources {
		if src.VM.Specs.CloudInit != nil {
			linux = append(linux, src.VM)
		}
	}
	if len(linux) == 0 {
		return nil
	}
	pw := rt.Lookup(config.EnvCloudInitPassword)
	if pw == "" {
		if rt.Secret == nil {
			return fmt.Errorf("cloud-init: password is required: set %s or run in a terminal to be prompted",
				config.EnvCloudInitPassword)
		}
		entered, err := rt.Secret("Cloud-init password: ")
		if err != nil {
			return fmt.Errorf("cloud-init: reading password: %w", err)
		}
		pw = entered
	}
	if pw == "" {
		return errors.New("cloud-init: password is empty")
	}
	for _, vm := range linux {
		vm.Specs.CloudInit.Password = pw
	}
	return nil
}

// cloudInitParams maps cloud-init settings to Proxmox QEMU config keys (spec §7).
// Applied via PUT /api2/json/nodes/<node>/qemu/<vmid>/config after clone.
func cloudInitParams(ci *CloudInit) url.Values {
	p := url.Values{}
	set := func(key, val string) {
		if val != "" {
			p.Set(key, val)
		}
	}
	set("ciuser", ci.Username)
	set("cipassword", ci.Password)

	// SSH public key: resolve file path or use inline value. Proxmox requires the key
	// percent-encoded inside the form value, the same way its web UI encodes it.
	if ci.SSH != nil && ci.SSH.PublicKey != "" {
		key := resolveSSHKey(ci.SSH.PublicKey)
		p.Set("sshkeys", encodeURIComponent(key))
	}

	// Network: build ipconfigN parameters from each interface entry.
	if ci.Network != nil {
		keys := make([]int, 0, len(ci.Network.IPConfigs))
		for k := range ci.Network.IPConfigs {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		for _, n := range keys {
			ic := ci.Network.IPConfigs[n]
			p.Set(fmt.Sprintf("ipconfig%d", n), buildIPConfigValue(ic))
		}
		set("nameserver", ci.Network.Nameserver)
		set("searchdomain", ci.Network.SearchDomain)
	}

	// ciupgrade: 0 or 1 (only meaningful for Linux, but always sent).
	if ci.CIUpgrade != nil && *ci.CIUpgrade {
		p.Set("ciupgrade", "1")
	} else {
		p.Set("ciupgrade", "0")
	}
	return p
}

// buildIPConfigValue produces the Proxmox ipconfigN value string.
// DHCP: "ip=dhcp". Static: "ip=<ip>/<prefix>,gw=<gateway>".
func buildIPConfigValue(ic IPConfig) string {
	if strings.EqualFold(ic.IP, "dhcp") {
		return "ip=dhcp"
	}
	ip := ic.IP
	if !isCIDR(ip) && ic.Subnet != "" {
		ip = ip + "/" + ic.Subnet
	}
	val := "ip=" + ip
	if ic.Gateway != "" {
		val += ",gw=" + ic.Gateway
	}
	return val
}

// encodeURIComponent percent-encodes every byte except the unreserved characters
// A-Z a-z 0-9 - . _ ~. A space becomes %20, and '+', '@', '/', and '=' are encoded too.
// This matches JavaScript's encodeURIComponent, which the Proxmox web UI uses for sshkeys.
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// resolveSSHKey reads the SSH public key from a file path, or returns the inline value.
// Paths starting with ~ are expanded. If the path doesn't exist, the value is treated as an inline key.
func resolveSSHKey(raw string) string {
	expanded := raw
	if strings.HasPrefix(expanded, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			expanded = filepath.Join(home, expanded[2:])
		}
	}
	if data, err := os.ReadFile(expanded); err == nil {
		return strings.TrimSpace(string(data))
	}
	return raw
}

// sshCheck waits for SSH on the VM's first static IP, then logs in with the cloud-init
// username and password. The password is never printed (spec §8.3).
func (rt *Runtime) sshCheck(ctx context.Context, api proxmox.API, node string, vmid int, doc *VirtualMachine, timeout time.Duration) error {
	ci := doc.Specs.CloudInit
	ip, ok := firstStaticIP(ci)
	if !ok {
		fmt.Fprintln(rt.Stdout, "SSH check: FAILED: no static IP in cloud-init network; cannot locate the VM")
		return errors.New("ssh check failed")
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	err := ssh.Check(ctx, ssh.Options{Host: ip, User: ci.Username, Password: ci.Password, Timeout: timeout})
	if err != nil {
		fmt.Fprintf(rt.Stdout, "SSH check: FAILED: %v\n", err)
		return errors.New("ssh check failed")
	}
	fmt.Fprintf(rt.Stdout, "SSH check: passed (%s@%s)\n", ci.Username, ip)
	return nil
}

// firstStaticIP finds the first non-DHCP IP from the cloud-init network block, returning
// the bare IP address (without the CIDR prefix). Returns false if none found.
func firstStaticIP(ci *CloudInit) (string, bool) {
	if ci == nil || ci.Network == nil || len(ci.Network.IPConfigs) == 0 {
		return "", false
	}
	keys := make([]int, 0, len(ci.Network.IPConfigs))
	for k := range ci.Network.IPConfigs {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		ic := ci.Network.IPConfigs[k]
		if strings.EqualFold(ic.IP, "dhcp") || ic.IP == "" {
			continue
		}
		ip := ic.IP
		if i := strings.IndexByte(ip, '/'); i >= 0 {
			ip = ip[:i]
		}
		return ip, true
	}
	return "", false
}

// Details is the output of `get vm <vmid>`.
type Details struct {
	VMID     int      `json:"vmid"`
	Name     string   `json:"name"`
	Node     string   `json:"node"`
	Status   string   `json:"status"`
	Template bool     `json:"template"`
	CPUs     int      `json:"cpus"`
	Memory   string   `json:"memory"`
	Disk     string   `json:"disk"`
	Tags     []string `json:"tags"`
	Uptime   int64    `json:"uptime-seconds"`
}

// Get returns the details of one VM in env.
func Get(ctx context.Context, rt *Runtime, env string, vmid int) (Details, error) {
	api, err := rt.api(env)
	if err != nil {
		return Details{}, err
	}
	vms, err := api.ListVMs(ctx)
	if err != nil {
		return Details{}, err
	}
	for _, r := range vms {
		if r.VMID == vmid {
			return Details{
				VMID:     r.VMID,
				Name:     r.Name,
				Node:     r.Node,
				Status:   r.Status,
				Template: r.Template == 1,
				CPUs:     r.MaxCPU,
				Memory:   FormatMiB(r.MaxMem / (1024 * 1024)),
				Disk:     FormatMiB(r.MaxDisk / (1024 * 1024)),
				Tags:     SplitTags(r.Tags),
				Uptime:   r.Uptime,
			}, nil
		}
	}
	return Details{}, fmt.Errorf("VM %d not found in env %q", vmid, env)
}

// readLineCtx reads one line from r, but returns immediately with context.Canceled
// if ctx is done. The background goroutine stays alive until the read completes
// (unavoidable for blocking I/O), but the caller is unblocked.
func readLineCtx(ctx context.Context, r *bufio.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := r.ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", context.Canceled
	case res := <-ch:
		return res.line, res.err
	}
}

// logProgressRe matches Proxmox clone log lines like:
//
//	drive-scsi0: transferred 4.0 GiB of 20.0 GiB (20.00%) in 4s
var logProgressRe = regexp.MustCompile(`\((\d+(?:\.\d+)?)%\)`)

// parseLogProgress reads recent task log lines and extracts the latest progress
// percentage. Returns the percentage (0–100) and the next log start offset.
func parseLogProgress(ctx context.Context, api proxmox.API, upid string, start int) (int, int) {
	entries, err := api.TaskLog(ctx, upid, start)
	if err != nil || len(entries) == 0 {
		return 0, start
	}
	next := start
	pct := 0
	for _, e := range entries {
		if e.N >= next {
			next = e.N + 1
		}
		if m := logProgressRe.FindStringSubmatch(e.T); m != nil {
			if f, err := strconv.ParseFloat(m[1], 64); err == nil && int(f) > pct {
				pct = int(f)
			}
		}
	}
	return pct, next
}

// ErrDeleteFailed is returned when one or more deletions fail. Failed IDs are in the message.
var ErrDeleteFailed = errors.New("one or more VMs could not be deleted")

// DeleteOptions controls the delete workflow.
type DeleteOptions struct {
	Force       bool // skip the confirmation prompt
	TaskTimeout time.Duration
}

// Delete removes the given VMs from env. Without Force it asks for confirmation first.
// A VM that is already gone is a warning. A failing VM is reported and the rest continue.
func Delete(ctx context.Context, rt *Runtime, env string, vmids []int, o DeleteOptions) error {
	api, err := rt.api(env)
	if err != nil {
		return err
	}
	timeout := o.TaskTimeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	vms, err := api.ListVMs(ctx)
	if err != nil {
		return err
	}
	byID := make(map[int]proxmox.VMResource, len(vms))
	for _, r := range vms {
		byID[r.VMID] = r
	}

	var targets []proxmox.VMResource
	seen := map[int]bool{}
	for _, id := range vmids {
		if seen[id] {
			continue
		}
		seen[id] = true
		r, ok := byID[id]
		if !ok {
			fmt.Fprintf(rt.Stderr, "warning: VM %d not found in env %q; already deleted, skipping\n", id, env)
			continue
		}
		targets = append(targets, r)
	}
	if len(targets) == 0 {
		fmt.Fprintln(rt.Stdout, "Nothing to delete.")
		return nil
	}

	if !o.Force {
		fmt.Fprintf(rt.Stderr, "About to permanently delete %d VM(s) in env %q:\n", len(targets), env)
		for _, r := range targets {
			fmt.Fprintf(rt.Stderr, "  %d  %s  (node %s)\n", r.VMID, r.Name, r.Node)
		}
		fmt.Fprint(rt.Stderr, "Type y to confirm: ")
		line, err := readLineCtx(ctx, bufio.NewReader(rt.Stdin))
		if err != nil {
			return err
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		if answer != "y" && answer != "yes" {
			fmt.Fprintln(rt.Stdout, "Aborted. Nothing was deleted.")
			return nil
		}
	}

	var failed []string
	for _, r := range targets {
		if o.Force && r.Status == "running" {
			fmt.Fprintf(rt.Stderr, "Stopping VM %d %q...\n", r.VMID, r.Name)
			upid, err := api.Stop(ctx, r.Node, r.VMID)
			if err == nil {
				err = proxmox.WaitTask(ctx, api, upid, timeout, rt.poll(), nil)
			}
			if err != nil {
				fmt.Fprintf(rt.Stderr, "error: VM %d: stop failed: %v\n", r.VMID, err)
				failed = append(failed, strconv.Itoa(r.VMID))
				continue
			}
		}
		upid, err := api.Delete(ctx, r.Node, r.VMID)
		if err == nil {
			err = proxmox.WaitTask(ctx, api, upid, timeout, rt.poll(), nil)
		}
		if err != nil {
			fmt.Fprintf(rt.Stderr, "error: VM %d: %v\n", r.VMID, err)
			failed = append(failed, strconv.Itoa(r.VMID))
			continue
		}
		fmt.Fprintf(rt.Stdout, "Deleted VM %d %q\n", r.VMID, r.Name)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%w: %s", ErrDeleteFailed, strings.Join(failed, ", "))
	}
	return nil
}
