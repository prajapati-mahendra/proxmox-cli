package proxmox

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tokenConn() Connection {
	return Connection{Host: "pve", User: "root@pam", TokenName: "tok", TokenValue: "s3cret-token"}
}

func TestTokenAuthHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "PVEAPIToken=root@pam!tok=s3cret-token" {
			t.Errorf("Authorization = %q", got)
		}
		if r.URL.Path != "/api2/json/version" {
			t.Errorf("path = %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"data":{"version":"8.2"}}`)
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, tokenConn())
	if err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordTicketAndCSRF(t *testing.T) {
	var logins, versions, writes int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/ticket":
			atomic.AddInt32(&logins, 1)
			_ = r.ParseForm()
			if r.Form.Get("password") != "pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":{"ticket":"TKT","CSRFPreventionToken":"CSRF"}}`)
		case "/api2/json/version":
			atomic.AddInt32(&versions, 1)
			c, err := r.Cookie("PVEAuthCookie")
			if err != nil || c.Value != "TKT" {
				t.Errorf("missing ticket cookie: %v", err)
			}
			fmt.Fprint(w, `{"data":{}}`)
		case "/api2/json/nodes/pve1/qemu/100/config":
			atomic.AddInt32(&writes, 1)
			if r.Header.Get("CSRFPreventionToken") != "CSRF" {
				t.Errorf("CSRF header = %q", r.Header.Get("CSRFPreventionToken"))
			}
			fmt.Fprint(w, `{"data":null}`)
		}
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, Connection{Host: "pve", User: "root@pam", Password: "pw"})
	ctx := context.Background()
	if err := c.Version(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Version(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.SetConfig(ctx, "pve1", 100, url.Values{"cores": {"2"}}); err != nil {
		t.Fatal(err)
	}
	if logins != 1 || versions != 2 || writes != 1 {
		t.Errorf("logins=%d versions=%d writes=%d; want 1,2,1 (ticket cached)", logins, versions, writes)
	}
}

// A failing API call must be sent exactly once. No retries (spec §8.1, §11).
func TestNoRetryOnAPIFailure(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "boom")
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, tokenConn())
	if _, err := c.Clone(context.Background(), "pve1", 9000, CloneRequest{NewID: 100, Name: "x"}); err == nil {
		t.Fatal("expected error")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("request count = %d, want exactly 1", n)
	}
}

func TestErrorsNeverContainSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate a server that echoes the credential back in its error body.
		w.WriteHeader(http.StatusUnauthorized)
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "rejected %s %s", r.Header.Get("Authorization"), string(body))
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, tokenConn())
	err := c.Version(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "s3cret-token") {
		t.Errorf("error leaks token secret: %v", err)
	}
}

func TestListVMsFiltersQemuAndDecodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") != "vm" {
			t.Errorf("type query = %q", r.URL.Query().Get("type"))
		}
		fmt.Fprint(w, `{"data":[
			{"type":"qemu","vmid":9000,"node":"pve1","name":"tpl","tags":"template;ubuntu","template":1},
			{"type":"lxc","vmid":200,"node":"pve1","name":"ct"}]}`)
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, tokenConn())
	vms, err := c.ListVMs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 1 || vms[0].VMID != 9000 || vms[0].Tags != "template;ubuntu" {
		t.Errorf("vms = %+v", vms)
	}
}

func TestTaskStatusUsesNodeFromUPID(t *testing.T) {
	upid := "UPID:pve2:0001:0002:0003:qmclone:100:root@pam:"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api2/json/nodes/pve2/tasks/") {
			t.Errorf("wrong node in path: %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
	}))
	defer srv.Close()
	c := newClient(srv.URL+apiPrefix, tokenConn())
	st, err := c.TaskStatus(context.Background(), upid)
	if err != nil || st.Running || st.ExitStatus != "OK" {
		t.Errorf("status = %+v, err=%v", st, err)
	}
}

func TestWaitTaskPollsUntilOK(t *testing.T) {
	f := &fakeTasks{states: []TaskStatus{{Running: true}, {Running: true}, {ExitStatus: "OK"}}}
	polls := 0
	err := WaitTask(context.Background(), f, "UPID:pve1:x", time.Second, time.Millisecond, func(TaskStatus) { polls++ })
	if err != nil {
		t.Fatal(err)
	}
	if polls != 3 {
		t.Errorf("polls = %d, want 3", polls)
	}
}

func TestWaitTaskFailureAndTimeout(t *testing.T) {
	f := &fakeTasks{states: []TaskStatus{{ExitStatus: "clone failed: no space"}}}
	if err := WaitTask(context.Background(), f, "UPID:pve1:x", time.Second, time.Millisecond, nil); err == nil ||
		!strings.Contains(err.Error(), "no space") {
		t.Errorf("want failure error, got %v", err)
	}
	slow := &fakeTasks{states: []TaskStatus{{Running: true}}, repeat: true}
	if err := WaitTask(context.Background(), slow, "UPID:pve1:x", 20*time.Millisecond, time.Millisecond, nil); err == nil ||
		!strings.Contains(err.Error(), "did not finish") {
		t.Errorf("want timeout error, got %v", err)
	}
}

func TestWaitTaskEmptyUPIDIsNoop(t *testing.T) {
	if err := WaitTask(context.Background(), &fakeTasks{}, "", time.Second, time.Millisecond, nil); err != nil {
		t.Error(err)
	}
}

func TestNormalizeHostAddsDefaultPort(t *testing.T) {
	got, _ := normalizeHost("pve.example.com")
	if got != "pve.example.com:8006" {
		t.Errorf("got %q", got)
	}
	got, _ = normalizeHost("pve.example.com:9443")
	if got != "pve.example.com:9443" {
		t.Errorf("got %q", got)
	}
}

type fakeTasks struct {
	states []TaskStatus
	repeat bool
	i      int
}

func (f *fakeTasks) TaskStatus(context.Context, string) (TaskStatus, error) {
	if f.i >= len(f.states) {
		if f.repeat {
			return f.states[len(f.states)-1], nil
		}
		return TaskStatus{}, fmt.Errorf("no more states")
	}
	s := f.states[f.i]
	f.i++
	return s, nil
}

// The real client must satisfy the API interface. This guards against interface drift.
var _ API = (*Client)(nil)
