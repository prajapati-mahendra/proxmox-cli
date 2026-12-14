// Package config reads and writes per-environment config files under TPX_HOME.
//
// Layout (spec §3.1):
//
//	${TPX_HOME}/<env>/config.yaml
//
// Directories are created with mode 0700 and files with mode 0600 (spec §3.2).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultFormat is the output format used when output.format is not set (spec §3.2).
const DefaultFormat = "json"

// EnvPrefix is the prefix of every environment variable tpx reads. Change it here to rename
// all of them at once; every variable name is derived from this value.
const EnvPrefix = "TPX"

// EnvName returns the full environment variable name for suffix. For example, "HOST" becomes
// "TPX_HOST". A suffix that already starts with the prefix is not prefixed again, so
// "TPX_HOST" stays "TPX_HOST" and never becomes "TPX_TPX_HOST".
func EnvName(suffix string) string {
	if strings.HasPrefix(suffix, EnvPrefix+"_") {
		return suffix
	}
	return EnvPrefix + "_" + suffix
}

// Environment variables that set the config directory and cloud-init fallbacks.
var (
	EnvHome              = EnvName("HOME")
	EnvCloudInitUsername = EnvName("CLOUD_INIT_USERNAME")
	EnvCloudInitPassword = EnvName("CLOUD_INIT_PASSWORD")
	EnvWinRMPassword     = EnvName("WINRM_PASSWORD")
)

var envNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// File is the on-disk schema of config.yaml (spec §3.2).
type File struct {
	Proxmox ProxmoxSection `yaml:"proxmox"`
	Output  OutputSection  `yaml:"output,omitempty"`
}

// ProxmoxSection holds connection and credential settings.
type ProxmoxSection struct {
	Host       string `yaml:"host"`
	User       string `yaml:"user,omitempty"`
	Password   string `yaml:"password,omitempty"`
	TokenName  string `yaml:"token_name,omitempty"`
	TokenValue string `yaml:"token_value,omitempty"`
	VerifySSL  bool   `yaml:"verify_ssl"`
}

// OutputSection holds presentation settings.
type OutputSection struct {
	Format string `yaml:"format,omitempty"`
}

// OutputFormat returns the configured output format, or DefaultFormat when unset.
func (f *File) OutputFormat() string {
	if f == nil || f.Output.Format == "" {
		return DefaultFormat
	}
	return f.Output.Format
}

// ValidateEnv rejects environment names that are unsafe as directory names.
func ValidateEnv(env string) error {
	if env == "" {
		return errors.New("environment name is empty")
	}
	if !envNamePattern.MatchString(env) {
		return fmt.Errorf("invalid environment name %q: use only letters, digits, '_' and '-'", env)
	}
	return nil
}

// Home returns TPX_HOME. The value comes from the TPX_HOME variable when set,
// otherwise from ~/.config/tpx.
func Home(lookup func(string) string) (string, error) {
	if h := lookup(EnvHome); h != "" {
		return h, nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(userHome, ".config", "tpx"), nil
}

// Path returns ${home}/<env>/config.yaml.
func Path(home, env string) string {
	return filepath.Join(home, env, "config.yaml")
}

// LoadPath reads a config file from an arbitrary path. The bool reports whether the file exists.
func LoadPath(path string) (*File, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading config %s: %w", path, err)
	}
	var f File
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, true, fmt.Errorf("config %s is not valid YAML", path)
	}
	return &f, true, nil
}

// Load reads the config for env. The bool reports whether the file exists.
func Load(home, env string) (*File, bool, error) {
	if err := ValidateEnv(env); err != nil {
		return nil, false, err
	}
	path := Path(home, env)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading config %s: %w", path, err)
	}
	var f File
	if err := yaml.Unmarshal(data, &f); err != nil {
		// Do not include yaml error text: it can quote file content, which holds secrets.
		return nil, true, fmt.Errorf("config %s is not valid YAML", path)
	}
	return &f, true, nil
}

// Save writes the config for env with mode 0600 inside a 0700 directory.
// The write is atomic: a temporary file is renamed over the target.
func Save(home, env string, f *File) error {
	if err := ValidateEnv(env); err != nil {
		return err
	}
	dir := filepath.Join(home, env)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	// MkdirAll does not change the mode of existing directories, so enforce it.
	if err := os.Chmod(home, 0o700); err != nil {
		return fmt.Errorf("setting mode on %s: %w", home, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("setting mode on %s: %w", dir, err)
	}
	data, err := yaml.Marshal(f)
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp") // CreateTemp uses mode 0600
	if err != nil {
		return fmt.Errorf("creating temporary config in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("setting mode on config: %w", err)
	}
	if err := os.Rename(tmpName, Path(home, env)); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	return nil
}

// DefaultConfig is the top-level config.yaml at TPX_HOME that stores the default env.
type DefaultConfig struct {
	DefaultEnv string `yaml:"default_env,omitempty"`
}

// DefaultConfigPath returns ${home}/config.yaml.
func DefaultConfigPath(home string) string {
	return filepath.Join(home, "config.yaml")
}

// LoadDefault reads the default config from ${home}/config.yaml.
func LoadDefault(home string) (*DefaultConfig, error) {
	path := DefaultConfigPath(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &DefaultConfig{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var dc DefaultConfig
	if err := yaml.Unmarshal(data, &dc); err != nil {
		return nil, fmt.Errorf("config %s is not valid YAML", path)
	}
	return &dc, nil
}

// SaveDefault writes the default config to ${home}/config.yaml.
func SaveDefault(home string, dc *DefaultConfig) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", home, err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return fmt.Errorf("setting mode on %s: %w", home, err)
	}
	data, err := yaml.Marshal(dc)
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	path := DefaultConfigPath(home)
	tmp, err := os.CreateTemp(home, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temporary config in %s: %w", home, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("setting mode on config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	return nil
}

// Remove deletes the config file for env. A missing file is not an error.
func Remove(home, env string) error {
	if err := ValidateEnv(env); err != nil {
		return err
	}
	err := os.Remove(Path(home, env))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing config: %w", err)
	}
	// Remove the environment directory too, but only if it is now empty.
	_ = os.Remove(filepath.Join(home, env))
	return nil
}
