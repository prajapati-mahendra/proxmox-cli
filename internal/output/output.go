// Package output renders values as json, yaml, or table (spec §10).
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"text/tabwriter"

	"gopkg.in/yaml.v3"
)

// Formats lists the accepted values of output.format.
var Formats = []string{"json", "yaml", "table"}

// ValidFormat reports whether f is a supported output format.
func ValidFormat(f string) bool {
	for _, v := range Formats {
		if f == v {
			return true
		}
	}
	return false
}

// Render writes v to w in the given format. Values are converted through JSON, so
// the json struct tags define the field names for every format.
func Render(w io.Writer, format string, v any) error {
	if !ValidFormat(format) {
		return fmt.Errorf("unsupported output format %q: use json, yaml, or table", format)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding output: %w", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return fmt.Errorf("encoding output: %w", err)
	}
	switch format {
	case "json":
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(generic); err != nil {
			return err
		}
		_, err = w.Write(buf.Bytes())
		return err
	case "yaml":
		enc := yaml.NewEncoder(w)
		enc.SetIndent(2)
		defer enc.Close()
		return enc.Encode(generic)
	default:
		return renderTable(w, generic)
	}
}

// renderTable prints one PATH / VALUE row per leaf value, with keys sorted.
func renderTable(w io.Writer, v any) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PATH\tVALUE")
	for _, row := range flatten("", v) {
		fmt.Fprintf(tw, "%s\t%s\n", row[0], row[1])
	}
	return tw.Flush()
}

func flatten(prefix string, v any) [][2]string {
	join := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "." + k
	}
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var rows [][2]string
		for _, k := range keys {
			rows = append(rows, flatten(join(k), t[k])...)
		}
		return rows
	case []any:
		var rows [][2]string
		for i, item := range t {
			rows = append(rows, flatten(join(strconv.Itoa(i)), item)...)
		}
		return rows
	case nil:
		return [][2]string{{prefix, ""}}
	case string:
		return [][2]string{{prefix, t}}
	default:
		return [][2]string{{prefix, fmt.Sprint(t)}}
	}
}
