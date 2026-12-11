package vm

import "strings"

// osPrefixes are the OS tag prefixes copied from the template (spec §6).
var osPrefixes = []string{"windows", "ubuntu", "kali"}

// SplitTags splits Proxmox's tag string. Proxmox separates tags with ';' (and ',' in older releases).
func SplitTags(s string) []string {
	f := func(r rune) bool { return r == ';' || r == ',' }
	var out []string
	for _, t := range strings.FieldsFunc(s, f) {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// IsWindowsTag reports whether an OS tag marks a Windows template (for example "windows-2022").
func IsWindowsTag(tag string) bool {
	return strings.HasPrefix(strings.ToLower(tag), "windows")
}

// FindOSTag returns the first template tag whose name starts with windows, ubuntu, or kali.
func FindOSTag(templateTags string) (string, bool) {
	for _, t := range SplitTags(templateTags) {
		lower := strings.ToLower(t)
		for _, p := range osPrefixes {
			if strings.HasPrefix(lower, p) {
				return t, true
			}
		}
	}
	return "", false
}

// BuildTags returns the complete tag set for a new VM (spec §6). The template's own tags
// are never included: the caller replaces them all. Duplicates are removed, keeping order.
func BuildTags(creator, templateID, osTag, team string, custom []string) []string {
	candidates := []string{creator, templateID, osTag, team}
	candidates = append(candidates, custom...)
	seen := make(map[string]bool, len(candidates))
	var out []string
	for _, t := range candidates {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}
