package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/config"
)

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	env := map[string]string{config.EnvHome: t.TempDir()}
	code := Run(context.Background(), args, strings.NewReader(""), &out, &errb, func(k string) string { return env[k] })
	return code, out.String(), errb.String()
}

func TestUsageErrorsExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"delete"},
		{"delete", "abc"},
		{"create", "vm"},
		{"get", "vm"},
		{"auth", "--username", "u", "--password", "p"}, // batch without --env
	} {
		if code, _, _ := run(t, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestVersionPrintsVersionAndExitsZero(t *testing.T) {
	code, out, errs := run(t, "version")
	if code != 0 {
		t.Fatalf("exit %d, stderr = %s", code, errs)
	}
	if want := "tpx version 1.0.0\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

func TestGetTemplateExitsZeroAndPrintsDocument(t *testing.T) {
	code, out, _ := run(t, "get", "vm", "template")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "tpx/v1beta1") {
		t.Errorf("stdout = %s", out)
	}
}

func TestCreateWithMissingFileExitsOne(t *testing.T) {
	code, _, errs := run(t, "create", "vm", "-f", "/no/such/file.yaml")
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(errs, "/no/such/file.yaml") {
		t.Errorf("stderr = %s", errs)
	}
}

func TestInterruptExits130(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errb bytes.Buffer
	home := t.TempDir()
	code := Run(ctx, []string{"delete", "101"}, strings.NewReader(""), &out, &errb,
		func(k string) string {
			if k == config.EnvHome {
				return home
			}
			return ""
		})
	if code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("stderr = %q, want 'interrupted'", errb.String())
	}
}

func TestDeleteWithoutEnvIsError(t *testing.T) {
	var out, errb bytes.Buffer
	home := t.TempDir()
	code := Run(context.Background(), []string{"delete", "101"}, strings.NewReader(""), &out, &errb,
		func(k string) string {
			if k == config.EnvHome {
				return home
			}
			return ""
		})
	if code != 1 || !strings.Contains(errb.String(), "no environment selected") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}
