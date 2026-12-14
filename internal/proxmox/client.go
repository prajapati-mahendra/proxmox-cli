// Package proxmox is the HTTP client for the Proxmox VE API.
//
// Every request is sent exactly once. There are no retries (spec §8.1, §11).
package proxmox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort    = "8006"
	apiPrefix      = "/api2/json"
	maxErrorDetail = 300
)

// Connection holds what the client needs to reach a Proxmox host.
// Token auth is used when TokenName and TokenValue are both set; otherwise password auth.
type Connection struct {
	Host       string
	User       string
	Password   string
	TokenName  string
	TokenValue string
	VerifySSL  bool
}

// UseToken reports whether token auth applies (spec §4.1: token preferred over password).
func (c Connection) UseToken() bool {
	return c.TokenName != "" && c.TokenValue != ""
}

// TokenID returns the full token identifier user!tokenname.
func (c Connection) TokenID() string {
	return c.User + "!" + c.TokenName
}

// Secrets returns every secret value so error text can be scrubbed.
func (c Connection) Secrets() []string {
	var s []string
	for _, v := range []string{c.Password, c.TokenValue} {
		if v != "" {
			s = append(s, v)
		}
	}
	return s
}

// API is the subset of Proxmox operations the CLI uses. Tests mock this interface.
type API interface {
	Version(ctx context.Context) error
	ListVMs(ctx context.Context) ([]VMResource, error)
	NextID(ctx context.Context) (int, error)
	Clone(ctx context.Context, sourceNode string, sourceVMID int, req CloneRequest) (string, error)
	GetConfig(ctx context.Context, node string, vmid int) (map[string]string, error)
	SetConfig(ctx context.Context, node string, vmid int, params url.Values) error
	Resize(ctx context.Context, node string, vmid int, disk, size string) (string, error)
	Start(ctx context.Context, node string, vmid int) (string, error)
	Stop(ctx context.Context, node string, vmid int) (string, error)
	Delete(ctx context.Context, node string, vmid int) (string, error)
	TaskStatus(ctx context.Context, upid string) (TaskStatus, error)
	TaskLog(ctx context.Context, upid string, start int) ([]LogEntry, error)
	ListBridges(ctx context.Context, node string) ([]string, error)
	GuestInterfaces(ctx context.Context, node string, vmid int) ([]GuestInterface, error)
}

// GuestInterface is one network interface as reported by the QEMU guest agent.
type GuestInterface struct {
	Name            string        `json:"name"`
	HardwareAddress string        `json:"hardware-address"`
	IPAddresses     []GuestIPAddr `json:"ip-addresses"`
}

// GuestIPAddr is one address on a guest interface.
type GuestIPAddr struct {
	Address string `json:"ip-address"`
	Type    string `json:"ip-address-type"` // "ipv4" or "ipv6"
}

// LogEntry is one line from a Proxmox task log.
type LogEntry struct {
	N int    `json:"n"`
	T string `json:"t"`
}

// VMResource is one VM from /cluster/resources.
type VMResource struct {
	Type     string `json:"type"`
	VMID     int    `json:"vmid"`
	Node     string `json:"node"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Tags     string `json:"tags"`
	Template int    `json:"template"`
	MaxCPU   int    `json:"maxcpu"`
	MaxMem   int64  `json:"maxmem"`
	MaxDisk  int64  `json:"maxdisk"`
	Uptime   int64  `json:"uptime"`
}

// CloneRequest describes a full clone of a source VM.
type CloneRequest struct {
	NewID  int
	Name   string
	Target string // optional target node; empty means the source node
	Pool   string // optional resource pool
}

// TaskStatus is the state of an asynchronous Proxmox task.
type TaskStatus struct {
	Running    bool
	ExitStatus string
	PctDone    float64 // 0.0–1.0 progress reported by Proxmox (clone, move, etc.)
}

// Client implements API over HTTPS.
type Client struct {
	baseURL string
	conn    Connection
	http    *http.Client

	ticket string // PVEAuthCookie for password auth
	csrf   string // CSRFPreventionToken for password auth
}

// New creates a client for conn. It performs no network I/O.
func New(conn Connection) (*Client, error) {
	host, err := normalizeHost(conn.Host)
	if err != nil {
		return nil, err
	}
	return newClient("https://"+host+apiPrefix, conn), nil
}

func newClient(baseURL string, conn Connection) *Client {
	return &Client{
		baseURL: baseURL,
		conn:    conn,
		http: &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: !conn.VerifySSL, //nolint:gosec // user-controlled verify_ssl (spec §3.2)
					MinVersion:         tls.VersionTLS12,
				},
			},
		},
	}
}

// normalizeHost adds the default Proxmox API port when none is given.
func normalizeHost(h string) (string, error) {
	if h == "" {
		return "", errors.New("proxmox host is empty")
	}
	if _, _, err := net.SplitHostPort(h); err == nil {
		return h, nil
	}
	return net.JoinHostPort(strings.Trim(h, "[]"), defaultPort), nil
}

// redact removes every secret value from s.
func (c *Client) redact(s string) string {
	for _, secret := range c.conn.Secrets() {
		s = strings.ReplaceAll(s, secret, "***")
	}
	return s
}

// login obtains a ticket for password auth. Token auth needs no login.
func (c *Client) login(ctx context.Context) error {
	if c.conn.UseToken() || c.ticket != "" {
		return nil
	}
	var out struct {
		Ticket    string `json:"ticket"`
		CSRFToken string `json:"CSRFPreventionToken"`
	}
	form := url.Values{"username": {c.conn.User}, "password": {c.conn.Password}}
	if err := c.send(ctx, http.MethodPost, "/access/ticket", form, "", &out); err != nil {
		return err
	}
	if out.Ticket == "" || out.CSRFToken == "" {
		return errors.New("proxmox login returned no ticket")
	}
	c.ticket, c.csrf = out.Ticket, out.CSRFToken
	return nil
}

// do performs one API request, logging in first for password auth. Single attempt.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) error {
	if !c.conn.UseToken() && path != "/access/ticket" {
		if err := c.login(ctx); err != nil {
			return err
		}
	}
	return c.send(ctx, method, path, form, c.ticket, out)
}

func (c *Client) send(ctx context.Context, method, path string, form url.Values, ticket string, out any) error {
	var body io.Reader
	if form != nil && method != http.MethodGet && method != http.MethodDelete {
		body = strings.NewReader(form.Encode())
	}
	target := c.baseURL + path
	if form != nil && (method == http.MethodGet || method == http.MethodDelete) {
		target += "?" + form.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if c.conn.UseToken() {
		req.Header.Set("Authorization", "PVEAPIToken="+c.conn.TokenID()+"="+c.conn.TokenValue)
	} else if ticket != "" {
		req.AddCookie(&http.Cookie{Name: "PVEAuthCookie", Value: ticket})
		if method != http.MethodGet {
			req.Header.Set("CSRFPreventionToken", c.csrf)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("proxmox %s %s: %s", method, path, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("proxmox %s %s: reading response: %s", method, path, c.redact(err.Error()))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := strings.TrimSpace(string(raw))
		if len(detail) > maxErrorDetail {
			detail = detail[:maxErrorDetail] + "..."
		}
		return fmt.Errorf("proxmox %s %s: HTTP %d %s", method, path, resp.StatusCode, c.redact(detail))
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("proxmox %s %s: unexpected response: %w", method, path, err)
	}
	if len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("proxmox %s %s: unexpected data: %w", method, path, err)
	}
	return nil
}

// Version calls GET /version. It is the live check used to validate credentials.
func (c *Client) Version(ctx context.Context) error {
	var v map[string]any
	return c.do(ctx, http.MethodGet, "/version", nil, &v)
}

// ListVMs returns all QEMU VMs in the cluster.
func (c *Client) ListVMs(ctx context.Context) ([]VMResource, error) {
	var all []VMResource
	if err := c.do(ctx, http.MethodGet, "/cluster/resources?type=vm", nil, &all); err != nil {
		return nil, err
	}
	vms := all[:0]
	for _, r := range all {
		if r.Type == "qemu" || r.Type == "" {
			vms = append(vms, r)
		}
	}
	return vms, nil
}

// NextID returns the next free VM ID.
// Proxmox returns the value as a JSON string, so we decode accordingly.
func (c *Client) NextID(ctx context.Context) (int, error) {
	var raw string
	if err := c.do(ctx, http.MethodGet, "/cluster/nextid", nil, &raw); err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("nextid: %q is not a valid VM ID", raw)
	}
	return id, nil
}

// Clone starts a full clone of sourceVMID. It returns the task UPID.
func (c *Client) Clone(ctx context.Context, sourceNode string, sourceVMID int, req CloneRequest) (string, error) {
	form := url.Values{
		"newid": {strconv.Itoa(req.NewID)},
		"name":  {req.Name},
		"full":  {"1"},
	}
	if req.Target != "" && req.Target != sourceNode {
		form.Set("target", req.Target)
	}
	if req.Pool != "" {
		form.Set("pool", req.Pool)
	}
	var upid string
	path := fmt.Sprintf("/nodes/%s/qemu/%d/clone", url.PathEscape(sourceNode), sourceVMID)
	err := c.do(ctx, http.MethodPost, path, form, &upid)
	return upid, err
}

// GetConfig returns the QEMU config of a VM with every value as a string.
func (c *Client) GetConfig(ctx context.Context, node string, vmid int) (map[string]string, error) {
	var raw map[string]any
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid)
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		switch t := v.(type) {
		case string:
			out[k] = t
		case float64:
			out[k] = strconv.FormatFloat(t, 'f', -1, 64)
		case bool:
			out[k] = strconv.FormatBool(t)
		}
	}
	return out, nil
}

// SetConfig updates the QEMU config of a VM.
func (c *Client) SetConfig(ctx context.Context, node string, vmid int, params url.Values) error {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid)
	return c.do(ctx, http.MethodPut, path, params, nil)
}

// ListBridges returns the names of the bridge interfaces on node, sorted as Proxmox lists them.
func (c *Client) ListBridges(ctx context.Context, node string) ([]string, error) {
	var ifaces []struct {
		Iface string `json:"iface"`
		Type  string `json:"type"`
	}
	path := fmt.Sprintf("/nodes/%s/network", url.PathEscape(node))
	if err := c.do(ctx, http.MethodGet, path, nil, &ifaces); err != nil {
		return nil, err
	}
	var out []string
	for _, i := range ifaces {
		if IsBridgeType(i.Type) {
			out = append(out, i.Iface)
		}
	}
	return out, nil
}

// GuestInterfaces asks the QEMU guest agent for the VM's network interfaces. It fails while the
// agent is not running, so callers retry until the VM is up.
func (c *Client) GuestInterfaces(ctx context.Context, node string, vmid int) ([]GuestInterface, error) {
	var out struct {
		Result []GuestInterface `json:"result"`
	}
	path := fmt.Sprintf("/nodes/%s/qemu/%d/agent/network-get-interfaces", url.PathEscape(node), vmid)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Result, nil
}

// IsBridgeType reports whether a Proxmox network type is a bridge that a VM NIC can attach to.
// Linux bridges report "bridge" and Open vSwitch bridges report "OVSBridge" (shown as "OVS Bridge"
// in the UI), so the match is case-insensitive on "bridge". Bonds, NICs, and VLANs do not match.
func IsBridgeType(t string) bool {
	return strings.Contains(strings.ToLower(t), "bridge")
}

// Resize grows a disk to an absolute size such as "16384M". It returns a task UPID when
// Proxmox reports one, otherwise "".
func (c *Client) Resize(ctx context.Context, node string, vmid int, disk, size string) (string, error) {
	var upid string
	path := fmt.Sprintf("/nodes/%s/qemu/%d/resize", url.PathEscape(node), vmid)
	form := url.Values{"disk": {disk}, "size": {size}}
	err := c.do(ctx, http.MethodPut, path, form, &upid)
	return upid, err
}

// Start powers on a VM and returns the task UPID.
func (c *Client) Start(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	path := fmt.Sprintf("/nodes/%s/qemu/%d/status/start", url.PathEscape(node), vmid)
	err := c.do(ctx, http.MethodPost, path, url.Values{}, &upid)
	return upid, err
}

// Stop powers off a VM immediately and returns the task UPID.
func (c *Client) Stop(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	path := fmt.Sprintf("/nodes/%s/qemu/%d/status/stop", url.PathEscape(node), vmid)
	err := c.do(ctx, http.MethodPost, path, url.Values{}, &upid)
	return upid, err
}

// Delete destroys a VM and returns the task UPID.
func (c *Client) Delete(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	path := fmt.Sprintf("/nodes/%s/qemu/%d", url.PathEscape(node), vmid)
	err := c.do(ctx, http.MethodDelete, path, url.Values{}, &upid)
	return upid, err
}

// TaskStatus reads a task's state. The node is taken from the UPID.
func (c *Client) TaskStatus(ctx context.Context, upid string) (TaskStatus, error) {
	parts := strings.Split(upid, ":")
	if len(parts) < 2 || parts[0] != "UPID" || parts[1] == "" {
		return TaskStatus{}, errors.New("invalid task id returned by proxmox")
	}
	var st struct {
		Status     string  `json:"status"`
		ExitStatus string  `json:"exitstatus"`
		PctDone    float64 `json:"pctdone"`
	}
	path := fmt.Sprintf("/nodes/%s/tasks/%s/status", url.PathEscape(parts[1]), url.PathEscape(upid))
	if err := c.do(ctx, http.MethodGet, path, nil, &st); err != nil {
		return TaskStatus{}, err
	}
	return TaskStatus{Running: st.Status != "stopped", ExitStatus: st.ExitStatus, PctDone: st.PctDone}, nil
}

// TaskLog reads log lines from a Proxmox task, starting at line number start.
// The node is taken from the UPID.
func (c *Client) TaskLog(ctx context.Context, upid string, start int) ([]LogEntry, error) {
	parts := strings.Split(upid, ":")
	if len(parts) < 2 || parts[0] != "UPID" || parts[1] == "" {
		return nil, errors.New("invalid task id returned by proxmox")
	}
	var entries []LogEntry
	path := fmt.Sprintf("/nodes/%s/tasks/%s/log", url.PathEscape(parts[1]), url.PathEscape(upid))
	form := url.Values{"start": {strconv.Itoa(start)}, "limit": {"50"}}
	if err := c.do(ctx, http.MethodGet, path, form, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}
