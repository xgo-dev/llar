package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	modversions "github.com/goplus/llar/mod/versions"
)

// A local checkout named ./my-zlib may declare "madler/zlib". Register
// that identity so subsequent lookups use this directory for the same path.
func (s *formulaSource) resolveLocal(pattern string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}
	dir, err := resolveLocalDir(cwd, pattern)
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, "versions.json")
	v, err := modversions.Parse(file, nil)
	if err != nil {
		return "", fmt.Errorf("failed to parse %s: %w", file, err)
	}
	if v.Path == "" {
		return "", fmt.Errorf("versions.json at %s has no path field", dir)
	}

	s.locals = map[string]string{v.Path: dir}
	return v.Path, nil
}

// "." (an empty pattern) searches upward. Explicit paths such as
// "./owner/repo" must stay within the nearest module, or cwd outside a module.
func resolveLocalDir(cwd, pattern string) (string, error) {
	if strings.Contains(pattern, "...") {
		return "", fmt.Errorf("invalid local pattern %q: \"...\" wildcard is not supported", pattern)
	}
	root, found := findLocalRoot(cwd)
	if pattern == "" {
		if !found {
			return "", fmt.Errorf("no versions.json found in %s or any parent directory", cwd)
		}
		return root, nil
	}

	dir := filepath.Clean(pattern)
	if !filepath.IsAbs(pattern) {
		dir = filepath.Join(cwd, pattern)
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return "", fmt.Errorf("invalid local pattern %q: %w", pattern, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("invalid local pattern %q: path escapes local root %q", pattern, root)
	}
	return dir, nil
}

// findLocalRoot returns the nearest ancestor directory containing versions.json.
// If none is found, cwd itself is treated as the root boundary.
func findLocalRoot(cwd string) (string, bool) {
	dir := filepath.Clean(cwd)
	for {
		if _, err := os.Stat(filepath.Join(dir, "versions.json")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return cwd, false
		}
		dir = parent
	}
}
