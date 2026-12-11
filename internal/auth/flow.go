package auth

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/prajapati-mahendra/proxmox/internal/config"
	"github.com/prajapati-mahendra/proxmox/internal/proxmox"
)

// APIFactory builds the API client for a connection. Tests inject a fake.
type APIFactory func(proxmox.Connection) (proxmox.API, error)

// BatchOptions holds the flags of `auth --env ...`.
type BatchOptions struct {
	Home     string
	Env      string
	Host     string // optional; falls back to TPX_HOST, then the existing file
	Username string
	Password string
	TokenID  string // user!tokenname
	SecretID string
	Lookup   func(string) string
	Factory  APIFactory
}

// Batch writes credentials without prompting, then validates them.
func Batch(ctx context.Context, o BatchOptions) error {
	if err := config.ValidateEnv(o.Env); err != nil {
		return err
	}
	existing, exists, err := config.Load(o.Home, o.Env)
	if err != nil {
		return err
	}
	ps := config.ProxmoxSection{}
	if exists {
		ps = existing.Proxmox
	}
	if o.Host != "" {
		ps.Host = o.Host
	} else if h := o.Lookup(EnvHost); h != "" {
		ps.Host = h
	}
	if ps.Host == "" {
		return fmt.Errorf("no host: pass --host or set %s", EnvHost)
	}

	usingToken := o.TokenID != "" || o.SecretID != ""
	usingPassword := o.Username != "" || o.Password != ""
	switch {
	case usingToken && usingPassword:
		return errors.New("use either --username/--password or --token-id/--secret-id, not both")
	case usingToken:
		if o.TokenID == "" || o.SecretID == "" {
			return errors.New("token auth needs both --token-id and --secret-id")
		}
		user, name, ok := strings.Cut(o.TokenID, "!")
		if !ok || user == "" || name == "" {
			return errors.New("--token-id must have the form user!tokenname")
		}
		ps.User, ps.TokenName, ps.TokenValue = user, name, o.SecretID
		ps.Password = ""
	case usingPassword:
		if o.Username == "" || o.Password == "" {
			return errors.New("password auth needs both --username and --password")
		}
		ps.User, ps.Password = o.Username, o.Password
		ps.TokenName, ps.TokenValue = "", ""
	default:
		return errors.New("pass --username and --password, or --token-id and --secret-id")
	}
	return store(ctx, o.Home, o.Env, ps, o.Factory)
}

// Interactive prompts for every value, then stores and validates them.
// readSecret reads a secret from the shared reader: no echo on a terminal, a line otherwise.
func Interactive(ctx context.Context, home string, in io.Reader, out io.Writer, readSecret func(*bufio.Reader) (string, error), factory APIFactory) (string, error) {
	r := bufio.NewReader(in)
	ask := func(label, def string) (string, error) {
		if def != "" {
			fmt.Fprintf(out, "%s [%s]: ", label, def)
		} else {
			fmt.Fprintf(out, "%s: ", label)
		}
		line, err := readLineCtx(ctx, r)
		if err != nil && line == "" {
			if errors.Is(err, context.Canceled) {
				return "", err
			}
			return "", errors.New("input ended before all values were given")
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return def, nil
		}
		return line, nil
	}

	env, err := ask("Environment name", "")
	if err != nil {
		return "", err
	}
	if err := config.ValidateEnv(env); err != nil {
		return "", err
	}
	existing, exists, err := config.Load(home, env)
	if err != nil {
		return "", err
	}
	ps := config.ProxmoxSection{}
	if exists {
		ps = existing.Proxmox
		fmt.Fprintf(out, "Config for %q exists and will be replaced if validation succeeds.\n", env)
	}
	if ps.Host, err = ask("Host", ps.Host); err != nil {
		return "", err
	}
	method, err := ask("Auth method (token or password)", "token")
	if err != nil {
		return "", err
	}
	switch strings.ToLower(method) {
	case "token":
		tokenID, err := ask("Token ID (user!tokenname)", "")
		if err != nil {
			return "", err
		}
		user, name, ok := strings.Cut(tokenID, "!")
		if !ok || user == "" || name == "" {
			return "", errors.New("token ID must have the form user!tokenname")
		}
		fmt.Fprint(out, "Token secret: ")
		secret, err := readSecret(r)
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		if secret == "" {
			return "", errors.New("token secret is empty")
		}
		ps.User, ps.TokenName, ps.TokenValue, ps.Password = user, name, secret, ""
	case "password":
		if ps.User, err = ask("Username (user@realm)", ps.User); err != nil {
			return "", err
		}
		fmt.Fprint(out, "Password: ")
		pw, err := readSecret(r)
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		if pw == "" {
			return "", errors.New("password is empty")
		}
		ps.Password, ps.TokenName, ps.TokenValue = pw, "", ""
	default:
		return "", fmt.Errorf("auth method must be token or password, got %q", method)
	}
	verify, err := ask("Verify SSL certificate (true/false)", strconv.FormatBool(ps.VerifySSL))
	if err != nil {
		return "", err
	}
	if ps.VerifySSL, err = strconv.ParseBool(verify); err != nil {
		return "", fmt.Errorf("verify SSL must be true or false, got %q", verify)
	}
	if err := store(ctx, home, env, ps, factory); err != nil {
		return "", err
	}
	return env, nil
}

// store writes the config, validates it live, and rolls back on failure (spec §4.2).
// If this run created the file, it is deleted. If the file existed, its previous
// contents are restored.
func store(ctx context.Context, home, env string, ps config.ProxmoxSection, factory APIFactory) error {
	prior, existed, err := config.Load(home, env)
	if err != nil {
		return err
	}
	if err := config.Save(home, env, &config.File{Proxmox: ps, Output: outputOf(prior)}); err != nil {
		return err
	}
	path := config.Path(home, env)

	conn := proxmox.Connection{
		Host: ps.Host, User: ps.User, Password: ps.Password,
		TokenName: ps.TokenName, TokenValue: ps.TokenValue, VerifySSL: ps.VerifySSL,
	}
	api, err := factory(conn)
	if err == nil {
		err = Validate(ctx, api)
	}
	if err == nil {
		return nil
	}

	if existed {
		if rerr := config.Save(home, env, prior); rerr != nil {
			return fmt.Errorf("%w; additionally could not restore previous config %s: %v", err, path, rerr)
		}
		return fmt.Errorf("%w (previous config %s restored)", err, path)
	}
	if rerr := config.Remove(home, env); rerr != nil {
		return fmt.Errorf("%w; additionally could not remove %s: %v", err, path, rerr)
	}
	return fmt.Errorf("%w (config %s removed)", err, path)
}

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

func outputOf(f *config.File) config.OutputSection {
	if f == nil {
		return config.OutputSection{}
	}
	return f.Output
}
