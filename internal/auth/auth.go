// Package auth resolves per-environment credentials and stores them (spec §3.3, §4).
package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

// Environment variable names (spec §3.3). Each is derived from config.EnvPrefix.
var (
	EnvHost     = config.EnvName("HOST")
	EnvEnv      = config.EnvName("ENV")
	EnvUser     = config.EnvName("USER")
	EnvPassword = config.EnvName("PASSWORD")
	EnvTokenID  = config.EnvName("TOKEN_ID")
	EnvSecretID = config.EnvName("SECRET_ID")
	EnvConfig   = config.EnvName("CONFIG")
)

// Resolution is the outcome of resolving one environment.
type Resolution struct {
	Env          string
	Conn         proxmox.Connection
	Format       string // output.format from the file, or the default
	Path         string
	SavedFromEnv bool // true when no file existed and env credentials were written to it
}

// Resolve loads credentials for env.
//
// Precedence (spec §4.1):
//  1. TPX_CONFIG points directly to a config file (highest priority).
//  2. The per-env config file at ${home}/<env>/config.yaml.
//  3. Environment variables override its values for this run only. The file is never modified.
//  4. If no file exists, env variables are used and saved to ${home}/<env>/config.yaml.
//
// Token auth is preferred over password auth within the merged values.
func Resolve(home, env string, lookup func(string) string) (Resolution, error) {
	if err := config.ValidateEnv(env); err != nil {
		return Resolution{}, err
	}
	path := config.Path(home, env)
	ov, err := overridesFromEnv(lookup)
	if err != nil {
		return Resolution{}, err
	}

	// TPX_CONFIG overrides the per-env file location.
	file, exists, err := loadConfigFile(home, env, lookup)
	if err != nil {
		return Resolution{}, err
	}

	if exists {
		merged := *file
		ov.applyTo(&merged.Proxmox)
		conn, err := connectionFrom(merged.Proxmox, path)
		if err != nil {
			return Resolution{}, err
		}
		return Resolution{Env: env, Conn: conn, Format: file.OutputFormat(), Path: path}, nil
	}

	// No file: env credentials must be complete, and they are saved.
	var missing []string
	if ov.host == "" {
		missing = append(missing, EnvHost)
	}
	hasToken := ov.tokenName != "" && ov.tokenValue != ""
	hasPassword := ov.password != ""
	if !hasToken && !hasPassword {
		missing = append(missing, EnvPassword+" or "+EnvTokenID+" and "+EnvSecretID)
	}
	if !hasToken && ov.user == "" {
		missing = append(missing, EnvUser)
	}
	if len(missing) > 0 {
		return Resolution{}, fmt.Errorf("no config file at %s and missing environment variables: %s",
			path, strings.Join(missing, ", "))
	}
	ps := config.ProxmoxSection{Host: ov.host, User: ov.user, Password: ov.password,
		TokenName: ov.tokenName, TokenValue: ov.tokenValue}
	conn, err := connectionFrom(ps, path)
	if err != nil {
		return Resolution{}, err
	}
	if err := config.Save(home, env, &config.File{Proxmox: ps}); err != nil {
		return Resolution{}, err
	}
	return Resolution{Env: env, Conn: conn, Format: config.DefaultFormat, Path: path, SavedFromEnv: true}, nil
}

// loadConfigFile returns the config file for env. When TPX_CONFIG is set, that
// path is used instead of ${home}/<env>/config.yaml.
func loadConfigFile(home, env string, lookup func(string) string) (*config.File, bool, error) {
	if p := lookup(EnvConfig); p != "" {
		return config.LoadPath(p)
	}
	return config.Load(home, env)
}

// connectionFrom checks that the merged values can authenticate and builds a Connection.
// Either (user + password) or (token_name + token_value) is required, not both.
// For token auth, if token_name contains "!" it is split into user and token name.
func connectionFrom(p config.ProxmoxSection, path string) (proxmox.Connection, error) {
	if p.Host == "" {
		return proxmox.Connection{}, fmt.Errorf("config %s: proxmox.host is required", path)
	}

	// Token auth path: token_name + token_value.
	if p.TokenName != "" && p.TokenValue != "" {
		user := p.User
		tokenName := p.TokenName
		// Allow token_name to carry the full "user!tokenname" form.
		if u, n, ok := strings.Cut(p.TokenName, "!"); ok {
			user, tokenName = u, n
		}
		if user == "" {
			return proxmox.Connection{}, fmt.Errorf("config %s: token auth needs proxmox.user or a token_name in user!tokenname form", path)
		}
		return proxmox.Connection{
			Host: p.Host, User: user, TokenName: tokenName, TokenValue: p.TokenValue, VerifySSL: p.VerifySSL,
		}, nil
	}
	if p.TokenName != "" || p.TokenValue != "" {
		return proxmox.Connection{}, fmt.Errorf("config %s: token auth needs both token_name and token_value", path)
	}

	// Password auth path: user + password.
	if p.User == "" {
		return proxmox.Connection{}, fmt.Errorf("config %s: proxmox.user is required for password auth", path)
	}
	if p.Password == "" {
		return proxmox.Connection{}, fmt.Errorf("config %s: set proxmox.password, or proxmox.token_name and proxmox.token_value", path)
	}
	return proxmox.Connection{
		Host: p.Host, User: p.User, Password: p.Password, VerifySSL: p.VerifySSL,
	}, nil
}

// overrides holds env-variable values. Empty fields mean "not set".
type overrides struct {
	host, user, password, tokenName, tokenValue string
}

func overridesFromEnv(lookup func(string) string) (overrides, error) {
	ov := overrides{
		host:       lookup(EnvHost),
		user:       lookup(EnvUser),
		password:   lookup(EnvPassword),
		tokenValue: lookup(EnvSecretID),
	}
	if id := lookup(EnvTokenID); id != "" {
		user, name, ok := strings.Cut(id, "!")
		if !ok || user == "" || name == "" {
			return overrides{}, fmt.Errorf("%s must have the form user!tokenname", EnvTokenID)
		}
		ov.user, ov.tokenName = user, name
	}
	return ov, nil
}

// applyTo copies non-empty env values onto p. This changes only the in-memory copy.
func (ov overrides) applyTo(p *config.ProxmoxSection) {
	if ov.host != "" {
		p.Host = ov.host
	}
	if ov.user != "" {
		p.User = ov.user
	}
	if ov.password != "" {
		p.Password = ov.password
	}
	if ov.tokenName != "" {
		p.TokenName = ov.tokenName
	}
	if ov.tokenValue != "" {
		p.TokenValue = ov.tokenValue
	}
}

// Validate makes a live API call to confirm the credentials work.
func Validate(ctx context.Context, api proxmox.API) error {
	if err := api.Version(ctx); err != nil {
		return fmt.Errorf("credential validation failed: %w", err)
	}
	return nil
}

// ErrNoEnv is returned when a command needs an environment and none was given.
var ErrNoEnv = errors.New("no environment selected: pass --env, set " + EnvEnv + ", or configure a default with auth --set-default")

// EnvName resolves the environment name. Precedence:
//  1. --env flag
//  2. TPX_ENV variable
//  3. default_env from ${TPX_HOME}/config.yaml
func EnvName(flagEnv, home string, lookup func(string) string) (string, error) {
	if flagEnv != "" {
		return flagEnv, nil
	}
	if e := lookup(EnvEnv); e != "" {
		return e, nil
	}
	dc, err := config.LoadDefault(home)
	if err != nil {
		return "", err
	}
	if dc.DefaultEnv != "" {
		return dc.DefaultEnv, nil
	}
	return "", ErrNoEnv
}
