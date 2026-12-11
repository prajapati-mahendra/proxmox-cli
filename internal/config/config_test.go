package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHomeDefaultsAndOverride(t *testing.T) {
	h, err := Home(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(h) != "tpx" || filepath.Base(filepath.Dir(h)) != ".config" {
		t.Errorf("default home = %q, want ~/.config/tpx", h)
	}
	h, _ = Home(func(k string) string {
		if k == EnvHome {
			return "/tmp/x"
		}
		return ""
	})
	if h != "/tmp/x" {
		t.Errorf("override home = %q", h)
	}
}

func TestPathResolution(t *testing.T) {
	if got := Path("/h", "staging"); got != filepath.Join("/h", "staging", "config.yaml") {
		t.Errorf("Path = %q", got)
	}
}

func TestValidateEnv(t *testing.T) {
	for _, ok := range []string{"staging", "non-prod", "prod_1"} {
		if err := ValidateEnv(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../etc", "a/b", "my env"} {
		if err := ValidateEnv(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSaveLoadModesAndRoundTrip(t *testing.T) {
	home := filepath.Join(t.TempDir(), "proxmox")
	f := &File{Proxmox: ProxmoxSection{Host: "h", User: "root@pam", Password: "pw"}}
	if err := Save(home, "staging", f); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(Path(home, "staging"))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %o, want 600", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Join(home, "staging"))
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", di.Mode().Perm())
	}
	got, exists, err := Load(home, "staging")
	if err != nil || !exists {
		t.Fatalf("Load: exists=%v err=%v", exists, err)
	}
	if got.Proxmox.Password != "pw" || got.Proxmox.User != "root@pam" {
		t.Errorf("round trip mismatch: %+v", got.Proxmox)
	}
	if got.OutputFormat() != DefaultFormat {
		t.Errorf("default format = %q", got.OutputFormat())
	}
}

func TestLoadMissing(t *testing.T) {
	_, exists, err := Load(t.TempDir(), "prod")
	if err != nil || exists {
		t.Errorf("missing file: exists=%v err=%v", exists, err)
	}
}

func TestRemoveMissingIsNoop(t *testing.T) {
	if err := Remove(t.TempDir(), "prod"); err != nil {
		t.Errorf("Remove missing: %v", err)
	}
}
