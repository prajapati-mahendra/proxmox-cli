package output

import (
	"bytes"
	"strings"
	"testing"

	"github.com/prajapati-mahendra/proxmox/internal/vm"
)

func TestRenderFormatsAgreeOnContent(t *testing.T) {
	tpl := vm.Template()
	var j, y, tb bytes.Buffer
	if err := Render(&j, "json", tpl); err != nil {
		t.Fatal(err)
	}
	if err := Render(&y, "yaml", tpl); err != nil {
		t.Fatal(err)
	}
	if err := Render(&tb, "table", tpl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(j.String(), `"apiVersion": "tpx/v1beta1"`) {
		t.Errorf("json output:\n%s", j.String())
	}
	if !strings.Contains(y.String(), "apiVersion: tpx/v1beta1") {
		t.Errorf("yaml output:\n%s", y.String())
	}
	if !strings.Contains(tb.String(), "PATH") || !strings.Contains(tb.String(), "specs.cloud-init.user") {
		t.Errorf("table output:\n%s", tb.String())
	}
}

func TestRenderRejectsUnknownFormat(t *testing.T) {
	var b bytes.Buffer
	if err := Render(&b, "xml", map[string]int{"a": 1}); err == nil {
		t.Error("unknown format accepted")
	}
}
