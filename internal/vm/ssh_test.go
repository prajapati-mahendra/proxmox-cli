package vm

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// ubTestDoc is the input document used for the SSH key tests.
const ubTestDoc = "../../examples/ub26test.yaml"

// sampleKey has the characters that need care in transit: spaces, '+', '/', '=', and '@'.
const sampleKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPlus+Slash/Key== alice@example.com"

// wireSSHKeys returns the sshkeys value as Proxmox receives it. The client form-encodes the
// parameters into the request body, and the server decodes that body once.
func wireSSHKeys(t *testing.T, p url.Values) (string, bool) {
	t.Helper()
	body := p.Encode()
	received, err := url.ParseQuery(body)
	if err != nil {
		t.Fatalf("parsing request body %q: %v", body, err)
	}
	v, ok := received["sshkeys"]
	if !ok || len(v) == 0 {
		return "", false
	}
	return v[0], true
}

// keyFromWire recovers the public key the way Proxmox does: the sshkeys value holds the
// key percent-encoded, so it is decoded once more.
func keyFromWire(t *testing.T, p url.Values) string {
	t.Helper()
	raw, ok := wireSSHKeys(t, p)
	if !ok {
		t.Fatal("sshkeys was not sent")
	}
	key, err := url.PathUnescape(raw)
	if err != nil {
		t.Fatalf("sshkeys %q is not valid percent-encoding: %v", raw, err)
	}
	return key
}

func TestUbTestDocumentIsValid(t *testing.T) {
	doc := load(t, ubTestDoc)
	if errs := Validate(doc); len(errs) > 0 {
		t.Fatalf("test document has errors: %v", errs)
	}
}

func TestSSHKeyInlineReachesProxmoxIntact(t *testing.T) {
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: sampleKey}

	p := cloudInitParams(doc.Specs.CloudInit)
	if got := keyFromWire(t, p); got != sampleKey {
		t.Errorf("key after round trip = %q, want %q", got, sampleKey)
	}
}

// TestSSHKeyValueIsFullyPercentEncoded checks the value Proxmox receives. Proxmox rejects
// sshkeys unless every character is unreserved (A-Za-z0-9-._~) or part of a %XX escape, so
// characters such as '@', '+', and spaces must be encoded.
func TestSSHKeyValueIsFullyPercentEncoded(t *testing.T) {
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: sampleKey}

	raw, ok := wireSSHKeys(t, cloudInitParams(doc.Specs.CloudInit))
	if !ok {
		t.Fatal("sshkeys was not sent")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '%':
		default:
			t.Fatalf("sshkeys value %q contains unencoded %q at %d", raw, c, i)
		}
	}
}

func TestSSHKeyFromFileIsReadAndTrimmed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "id_ed25519.pub")
	if err := os.WriteFile(path, []byte(sampleKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: path}

	p := cloudInitParams(doc.Specs.CloudInit)
	if got := keyFromWire(t, p); got != sampleKey {
		t.Errorf("key from file = %q, want %q (trailing newline must be removed)", got, sampleKey)
	}
}

func TestSSHKeyTildePathIsExpanded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte(sampleKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: "~/.ssh/id_ed25519.pub"}

	p := cloudInitParams(doc.Specs.CloudInit)
	if got := keyFromWire(t, p); got != sampleKey {
		t.Errorf("key from ~/ path = %q, want %q", got, sampleKey)
	}
}

func TestSSHKeyPathThatDoesNotExistIsSentAsGiven(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.pub")
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: missing}

	p := cloudInitParams(doc.Specs.CloudInit)
	if got := keyFromWire(t, p); got != missing {
		t.Errorf("missing file: sent %q, want the value as given %q", got, missing)
	}
}

func TestNoSSHBlockMeansNoSSHKeysParam(t *testing.T) {
	doc := load(t, ubTestDoc) // the test document has no ssh block
	p := cloudInitParams(doc.Specs.CloudInit)
	if _, ok := wireSSHKeys(t, p); ok {
		t.Error("sshkeys was sent although the document has no ssh.publicKey")
	}
}

// TestSSHKeyOnCreateReachesCloneConfig runs the whole create flow with the test document and
// an inline key, and checks the key in the PUT that sets cloud-init.
func TestSSHKeyOnCreateReachesCloneConfig(t *testing.T) {
	doc := load(t, ubTestDoc)
	doc.Specs.CloudInit.SSH = &SSH{PublicKey: sampleKey}
	// The fake cluster has template 9000 only, so clone from that template for this run.
	doc.Specs.Image = "9000"

	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ub26test.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	api := newFake()
	h := newHarness(t, "", api)
	if err := Create(context.Background(), h.rt, []string{path}, nil, CreateOptions{}); err != nil {
		t.Fatalf("Create: %v\nstderr: %s", err, h.stderr.String())
	}
	ci := api.setParams[1]
	if got := keyFromWire(t, ci); got != sampleKey {
		t.Errorf("key sent on create = %q, want %q", got, sampleKey)
	}
}
