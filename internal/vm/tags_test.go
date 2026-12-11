package vm

import (
	"reflect"
	"testing"
)

func TestFindOSTag(t *testing.T) {
	cases := map[string]string{
		"template;ubuntu-22.04": "ubuntu-22.04",
		"Windows-2022;template": "Windows-2022",
		"kali-2024":             "kali-2024",
		"debian;template":       "",
	}
	for in, want := range cases {
		got, ok := FindOSTag(in)
		if want == "" {
			if ok {
				t.Errorf("FindOSTag(%q) = %q, want none", in, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("FindOSTag(%q) = %q,%v; want %q", in, got, ok, want)
		}
	}
}

func TestSplitTagsAcceptsBothSeparators(t *testing.T) {
	got := SplitTags("a;b,c")
	if !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("SplitTags = %v", got)
	}
}

func TestBuildTagsReplacesTemplateTagsAndDedupes(t *testing.T) {
	got := BuildTags("alice", "9000", "ubuntu-22.04", "platform", []string{"web", "web", "9000"})
	want := []string{"alice", "9000", "ubuntu-22.04", "platform", "web"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BuildTags = %v, want %v", got, want)
	}
}

func TestBuildTagsOmitsMissingOSTag(t *testing.T) {
	got := BuildTags("alice", "9000", "", "platform", nil)
	want := []string{"alice", "9000", "platform"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BuildTags = %v, want %v", got, want)
	}
}
