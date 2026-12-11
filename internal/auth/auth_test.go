package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/config"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func seed(t *testing.T, home, name string, p config.ProxmoxSection) {
	t.Helper()
	if err := config.Save(home, name, &config.File{Proxmox: p}); err != nil {
		t.Fatal(err)
	}
}

func TestConfigFileUsedWhenPresent(t *testing.T) {
	home := t.TempDir()
	seed(t, home, "staging", config.ProxmoxSection{Host: "h.example", User: "root@pam", Password: "filepw"})
	res, err := Resolve(home, "staging", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Conn.Host != "h.example" || res.Conn.Password != "filepw" || res.SavedFromEnv {
		t.Errorf("unexpected resolution: %+v", res)
	}
}

func TestEnvOverridesForOneRunAndNeverWritesFile(t *testing.T) {
	home := t.TempDir()
	seed(t, home, "staging", config.ProxmoxSection{Host: "h.example", User: "root@pam", Password: "filepw"})
	path := config.Path(home, "staging")
	before, _ := os.ReadFile(path)

	res, err := Resolve(home, "staging", env(map[string]string{EnvPassword: "envpw"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Conn.Password != "envpw" {
		t.Errorf("override not applied: %q", res.Conn.Password)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("config file was modified by an env override")
	}
	// A later run without the env var sees the file value again.
	res, _ = Resolve(home, "staging", env(nil))
	if res.Conn.Password != "filepw" {
		t.Errorf("override leaked into later run: %q", res.Conn.Password)
	}
}

func TestTokenPreferredOverPassword(t *testing.T) {
	home := t.TempDir()
	seed(t, home, "prod", config.ProxmoxSection{Host: "h", User: "root@pam", Password: "pw"})
	res, err := Resolve(home, "prod", env(map[string]string{
		EnvTokenID: "root@pam!ci", EnvSecretID: "secret",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Conn.UseToken() || res.Conn.TokenID() != "root@pam!ci" {
		t.Errorf("token not preferred: %+v", res.Conn)
	}
}

func TestFileTokenPreferredOverFilePassword(t *testing.T) {
	home := t.TempDir()
	seed(t, home, "prod", config.ProxmoxSection{Host: "h", User: "root@pam", Password: "pw",
		TokenName: "tok", TokenValue: "sec"})
	res, err := Resolve(home, "prod", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Conn.UseToken() {
		t.Error("file token should win over file password")
	}
}

func TestPartialTokenWithoutPasswordIsError(t *testing.T) {
	home := t.TempDir()
	seed(t, home, "prod", config.ProxmoxSection{Host: "h", User: "root@pam", TokenName: "tok"})
	if _, err := Resolve(home, "prod", env(nil)); err == nil {
		t.Error("expected error for token_name without token_value")
	}
}

func TestNoFileEnvCredentialsAreSaved(t *testing.T) {
	home := filepath.Join(t.TempDir(), "proxmox")
	res, err := Resolve(home, "staging", env(map[string]string{
		EnvHost: "h.example", EnvUser: "root@pam", EnvPassword: "pw",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.SavedFromEnv {
		t.Error("SavedFromEnv should be true")
	}
	fi, err := os.Stat(config.Path(home, "staging"))
	if err != nil {
		t.Fatalf("config not saved: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("saved mode = %o", fi.Mode().Perm())
	}
	saved, _, _ := config.Load(home, "staging")
	if saved.Proxmox.Password != "pw" || saved.Proxmox.Host != "h.example" {
		t.Errorf("saved content wrong: %+v", saved.Proxmox)
	}
}

func TestNoFileAndIncompleteEnvNamesMissingVariablesAndWritesNothing(t *testing.T) {
	home := t.TempDir()
	_, err := Resolve(home, "staging", env(map[string]string{EnvHost: "h"}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{EnvUser, EnvPassword} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	if _, statErr := os.Stat(config.Path(home, "staging")); statErr == nil {
		t.Error("a config file was written despite missing credentials")
	}
}

func TestErrorNeverContainsSecretValue(t *testing.T) {
	_, err := Resolve(t.TempDir(), "staging", env(map[string]string{
		EnvUser: "root@pam", EnvPassword: "super-secret-value", EnvTokenID: "bad-no-bang",
	}))
	if err == nil || strings.Contains(err.Error(), "super-secret-value") {
		t.Errorf("error missing or leaks secret: %v", err)
	}
}

func TestInvalidEnvNameRejected(t *testing.T) {
	if _, err := Resolve(t.TempDir(), "../x", env(nil)); err == nil {
		t.Error("path-like env name accepted")
	}
}

func TestEnvNameFlagThenVariable(t *testing.T) {
	home := t.TempDir()
	if got, _ := EnvName("a", home, env(map[string]string{EnvEnv: "b"})); got != "a" {
		t.Errorf("flag should win, got %q", got)
	}
	if got, _ := EnvName("", home, env(map[string]string{EnvEnv: "b"})); got != "b" {
		t.Errorf("%s not used, got %q", EnvEnv, got)
	}
	if _, err := EnvName("", home, env(nil)); err == nil {
		t.Error("no env must be an error")
	}
}
