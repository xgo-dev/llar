package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeVersionsJSON creates a versions.json with the given path field.
func writeVersionsJSON(t *testing.T, dir, modPath string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	data, _ := json.Marshal(map[string]any{"path": modPath})
	if err := os.WriteFile(filepath.Join(dir, "versions.json"), data, 0644); err != nil {
		t.Fatalf("write versions.json: %v", err)
	}
}

func TestResolve_CurrentDir(t *testing.T) {
	tmp := t.TempDir()
	writeVersionsJSON(t, tmp, "madler/zlib")

	t.Chdir(tmp)
	source := new(formulaSource)
	path, err := source.resolveLocal("")
	if err != nil {
		t.Fatalf("resolveLocal(\"\") failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "madler/zlib" {
		t.Errorf("path = %q, want %q", path, "madler/zlib")
	}
	if source.locals[path] != tmp {
		t.Errorf("dir = %q, want %q", source.locals[path], tmp)
	}
}

func TestResolve_CurrentDir_WalkUp(t *testing.T) {
	tmp := t.TempDir()
	writeVersionsJSON(t, tmp, "madler/zlib")

	// Create a subdirectory and resolve from there
	subdir := filepath.Join(tmp, "sub", "deep")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(subdir)
	source := new(formulaSource)
	path, err := source.resolveLocal("")
	if err != nil {
		t.Fatalf("resolveLocal from subdir failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "madler/zlib" {
		t.Errorf("path = %q, want %q", path, "madler/zlib")
	}
	if source.locals[path] != tmp {
		t.Errorf("dir = %q, want %q", source.locals[path], tmp)
	}
}

func TestResolve_CurrentDir_WalkUpNearestVersionsWins(t *testing.T) {
	tmp := t.TempDir()
	top := filepath.Join(tmp, "top")
	mid := filepath.Join(top, "mid")
	leaf := filepath.Join(mid, "leaf")
	writeVersionsJSON(t, top, "top/root")
	writeVersionsJSON(t, mid, "top/mid")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(leaf)
	source := new(formulaSource)
	path, err := source.resolveLocal("")
	if err != nil {
		t.Fatalf("resolveLocal from nested leaf failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "top/mid" {
		t.Errorf("path = %q, want %q", path, "top/mid")
	}
	if source.locals[path] != mid {
		t.Errorf("dir = %q, want %q", source.locals[path], mid)
	}
}

func TestResolve_CurrentDir_NoVersionsJSON(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	source := new(formulaSource)
	_, err := source.resolveLocal("")
	if err == nil {
		t.Fatal("expected error when no versions.json exists")
	}
}

func TestResolve_CurrentDir_EmptyPath(t *testing.T) {
	tmp := t.TempDir()
	// versions.json with empty path field
	data, _ := json.Marshal(map[string]any{"path": ""})
	os.WriteFile(filepath.Join(tmp, "versions.json"), data, 0644)

	t.Chdir(tmp)
	source := new(formulaSource)
	_, err := source.resolveLocal("")
	if err == nil {
		t.Fatal("expected error when path field is empty")
	}
}

func TestResolve_SingleLocal(t *testing.T) {
	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "madler", "zlib")
	writeVersionsJSON(t, modDir, "madler/zlib")

	t.Chdir(tmp)
	source := new(formulaSource)
	path, err := source.resolveLocal("madler/zlib")
	if err != nil {
		t.Fatalf("resolveLocal single local failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "madler/zlib" {
		t.Errorf("path = %q, want %q", path, "madler/zlib")
	}
	if source.locals[path] != modDir {
		t.Errorf("dir = %q, want %q", source.locals[path], modDir)
	}
}

func TestResolve_SingleLocal_NormalizedWithinRoot(t *testing.T) {
	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "owner", "repo")
	writeVersionsJSON(t, modDir, "owner/repo")

	t.Chdir(tmp)
	source := new(formulaSource)
	path, err := source.resolveLocal("owner/sub/../repo")
	if err != nil {
		t.Fatalf("resolveLocal normalized path failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "owner/repo" {
		t.Errorf("path = %q, want %q", path, "owner/repo")
	}
	if source.locals[path] != modDir {
		t.Errorf("dir = %q, want %q", source.locals[path], modDir)
	}
}

func TestResolve_SingleLocal_FromVersionDirParent(t *testing.T) {
	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "madler", "zlib")
	writeVersionsJSON(t, modDir, "madler/zlib")
	verDir := filepath.Join(modDir, "1.0.0")
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(verDir)
	source := new(formulaSource)
	path, err := source.resolveLocal("..")
	if err != nil {
		t.Fatalf("resolveLocal from version dir failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "madler/zlib" {
		t.Errorf("path = %q, want %q", path, "madler/zlib")
	}
	if source.locals[path] != modDir {
		t.Errorf("dir = %q, want %q", source.locals[path], modDir)
	}
}

func TestResolve_SingleLocal_AbsolutePath(t *testing.T) {
	tmp := t.TempDir()
	modDir := filepath.Join(tmp, "madler", "zlib")
	writeVersionsJSON(t, modDir, "madler/zlib")

	t.Chdir(modDir)
	source := new(formulaSource)
	path, err := source.resolveLocal(modDir)
	if err != nil {
		t.Fatalf("resolveLocal absolute path failed: %v", err)
	}
	if len(source.locals) != 1 {
		t.Fatalf("got %d modules, want 1", len(source.locals))
	}
	if path != "madler/zlib" {
		t.Errorf("path = %q, want %q", path, "madler/zlib")
	}
	if source.locals[path] != modDir {
		t.Errorf("dir = %q, want %q", source.locals[path], modDir)
	}
}

func TestResolve_SingleLocal_NotFound(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	source := new(formulaSource)
	_, err := source.resolveLocal("nonexistent/repo")
	if err == nil {
		t.Fatal("expected error for nonexistent module")
	}
}

func TestResolve_CurrentDir_InvalidJSON(t *testing.T) {
	tmp := t.TempDir()
	os.WriteFile(filepath.Join(tmp, "versions.json"), []byte("{invalid"), 0644)

	t.Chdir(tmp)
	source := new(formulaSource)
	_, err := source.resolveLocal("")
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestResolve_SingleLocal_EmptyPath(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "owner", "repo")
	os.MkdirAll(dir, 0755)
	data, _ := json.Marshal(map[string]any{"path": ""})
	os.WriteFile(filepath.Join(dir, "versions.json"), data, 0644)

	t.Chdir(tmp)
	source := new(formulaSource)
	_, err := source.resolveLocal("owner/repo")
	if err == nil {
		t.Fatal("expected error for empty path field")
	}
}

func TestValidatePattern_CaseMatrix(t *testing.T) {
	tmp := t.TempDir()
	moduleRoot := filepath.Join(tmp, "madler", "zlib")
	writeVersionsJSON(t, moduleRoot, "madler/zlib")
	verDir := filepath.Join(moduleRoot, "1.0.0")
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(tmp, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedTop := filepath.Join(tmp, "nest", "top")
	nestedRoot := filepath.Join(nestedTop, "mid")
	nestedLeaf := filepath.Join(nestedRoot, "leaf")
	writeVersionsJSON(t, nestedTop, "nest/top")
	writeVersionsJSON(t, nestedRoot, "nest/mid")
	if err := os.MkdirAll(nestedLeaf, 0o755); err != nil {
		t.Fatal(err)
	}
	absInside := moduleRoot
	absOutside, err := filepath.Abs(filepath.Join(string(os.PathSeparator), "llar-abs-pattern"))
	if err != nil {
		t.Fatalf("Abs() failed: %v", err)
	}

	tests := []struct {
		name       string
		cwd        string
		pattern    string
		wantErr    bool
		errContain string
	}{
		{"empty pattern", moduleRoot, "", false, ""},
		{"wildcard all", moduleRoot, "...", true, "wildcard"},
		{"wildcard owner", moduleRoot, "owner/...", true, "wildcard"},
		{"wildcard all with local prefix", moduleRoot, "./...", true, "wildcard"},
		{"wildcard owner with local prefix", moduleRoot, "./owner/...", true, "wildcard"},
		{"wildcard all with local prefix and version", moduleRoot, "./...@v1.0.0", true, "wildcard"},
		{"wildcard owner with local prefix and version", moduleRoot, "./owner/...@v1.0.0", true, "wildcard"},
		{"version dir to module root", verDir, "..", false, ""},
		{"version dir escapes root", verDir, "../..", true, "escapes local root"},
		{"local prefix parent escapes root", moduleRoot, "./..", true, "escapes local root"},
		{"local prefix parent escapes root nested", moduleRoot, "./../repo", true, "escapes local root"},
		{"normalize within root", moduleRoot, "sub/../repo", false, ""},
		{"rel equals dotdot", moduleRoot, "..", true, "escapes local root"},
		{"nested root allows one up", nestedLeaf, "..", false, ""},
		{"nested root blocks leaving nearest", nestedLeaf, "../..", true, "escapes local root"},
		{"absolute path within root", moduleRoot, absInside, false, ""},
		{"absolute path escapes root", moduleRoot, absOutside, true, "escapes local root"},
		{"no-root cwd escape", plain, "..", true, "escapes local root"},
		{"no-root normalize within cwd", plain, "a/../b", false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolveLocalDir(tt.cwd, tt.pattern)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveLocalDir(%q, %q) expected error", tt.cwd, tt.pattern)
				}
				if tt.errContain != "" && !strings.Contains(err.Error(), tt.errContain) {
					t.Fatalf("resolveLocalDir(%q, %q) error = %q, want contains %q", tt.cwd, tt.pattern, err.Error(), tt.errContain)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveLocalDir(%q, %q) unexpected error: %v", tt.cwd, tt.pattern, err)
			}
		})
	}
}
