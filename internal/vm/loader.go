package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Source is one parsed and validated input file.
type Source struct {
	Path string
	VM   *VirtualMachine
}

// CollectFiles returns the input list: every -f path in order, then the YAML and JSON
// files in each -d directory (non-recursive, sorted by name).
func CollectFiles(files, dirs []string) ([]string, error) {
	var out []string
	out = append(out, files...)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("reading directory %s: %w", dir, err)
		}
		var names []string
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			switch strings.ToLower(filepath.Ext(e.Name())) {
			case ".yaml", ".yml", ".json":
				names = append(names, filepath.Join(dir, e.Name()))
			}
		}
		sort.Strings(names)
		out = append(out, names...)
	}
	if len(out) == 0 {
		return nil, errNoFiles
	}
	return out, nil
}

// LoadFiles parses and validates every file. It never stops early: if any file has a
// problem, it returns a *LoadError listing all of them, and the caller creates nothing.
func LoadFiles(paths []string) ([]Source, error) {
	var sources []Source
	var bad []FileProblems
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			bad = append(bad, FileProblems{File: p, Problems: []string{"cannot read file: " + err.Error()}})
			continue
		}
		doc, err := Parse(p, data)
		if err != nil {
			bad = append(bad, FileProblems{File: p, Problems: []string{err.Error()}})
			continue
		}
		if errs := Validate(doc); len(errs) > 0 {
			fp := FileProblems{File: p}
			for _, e := range errs {
				fp.Problems = append(fp.Problems, e.Error())
			}
			bad = append(bad, fp)
			continue
		}
		sources = append(sources, Source{Path: p, VM: doc})
	}
	if len(bad) > 0 {
		return nil, &LoadError{Files: bad}
	}
	return sources, nil
}
