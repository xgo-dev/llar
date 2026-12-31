// Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/goplus/llar/x/vcs"
)

type formulaSyncRepo struct {
	noopVCSRepo
	syncFn func(ctx context.Context, ref, path, localDir string) error
}

func (m *formulaSyncRepo) Sync(ctx context.Context, ref, path, localDir string) error {
	if m.syncFn != nil {
		return m.syncFn(ctx, ref, path, localDir)
	}
	return nil
}

func TestFormulaSourceRoot(t *testing.T) {
	tmpDir := t.TempDir()
	repo := &formulaSyncRepo{}

	store := &formulaSource{dir: tmpDir, repo: repo}
	dir, err := store.moduleDir("madler/zlib")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(tmpDir, "madler", "zlib"); dir != want {
		t.Errorf("dir = %q, want %q", dir, want)
	}
}

func TestDefaultFormulaDir(t *testing.T) {
	dir, err := defaultFormulaDir()
	if err != nil {
		t.Fatalf("defaultFormulaDir() failed: %v", err)
	}
	if dir == "" {
		t.Error("defaultFormulaDir() returned empty string")
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Errorf("defaultFormulaDir() returned non-existent path: %v", err)
	}
	if !info.IsDir() {
		t.Errorf("defaultFormulaDir() returned non-directory path: %s", dir)
	}
}

func TestFormulaSource_ModuleFS(t *testing.T) {
	tmpDir := t.TempDir()

	// Create module directory with a test file
	modDir := filepath.Join(tmpDir, "DaveGamble", "cJSON")
	if err := os.MkdirAll(modDir, 0755); err != nil {
		t.Fatalf("failed to create module dir: %v", err)
	}
	testFile := filepath.Join(modDir, "test.txt")
	if err := os.WriteFile(testFile, []byte("hello"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	syncCalled := false
	repo := &formulaSyncRepo{
		syncFn: func(ctx context.Context, ref, path, localDir string) error {
			syncCalled = true
			if ref != "" {
				t.Errorf("syncFn ref = %q, want empty string", ref)
			}
			if path != "DaveGamble/cJSON" {
				t.Errorf("syncFn path = %q, want %q", path, "DaveGamble/cJSON")
			}
			if localDir != tmpDir {
				t.Errorf("syncFn localDir = %q, want %q", localDir, tmpDir)
			}
			return nil
		},
	}

	store := &formulaSource{dir: tmpDir, repo: repo}
	fsys, err := store.moduleFS(context.Background(), "DaveGamble/cJSON")
	if err != nil {
		t.Fatalf("ModuleFS() failed: %v", err)
	}

	if !syncCalled {
		t.Error("syncFn was not called")
	}

	// Verify fs.FS works
	f, err := fsys.Open("test.txt")
	if err != nil {
		t.Fatalf("failed to open file from fs.FS: %v", err)
	}
	f.Close()
}

func TestFormulaSource_ModuleFS_SyncError(t *testing.T) {
	tmpDir := t.TempDir()
	expectedErr := errors.New("sync failed")

	repo := &formulaSyncRepo{
		syncFn: func(ctx context.Context, ref, path, localDir string) error {
			return expectedErr
		},
	}

	store := &formulaSource{dir: tmpDir, repo: repo}
	_, err := store.moduleFS(context.Background(), "test/module")
	if err != expectedErr {
		t.Errorf("ModuleFS() error = %v, want %v", err, expectedErr)
	}
}

func TestFormulaSource_ModuleFS_InvalidModulePath(t *testing.T) {
	tests := []string{"", "../../../etc", "owner//repo"}

	for _, modPath := range tests {
		t.Run(modPath, func(t *testing.T) {
			tmpDir := t.TempDir()
			syncCalled := false
			repo := &formulaSyncRepo{
				syncFn: func(ctx context.Context, ref, path, localDir string) error {
					syncCalled = true
					return nil
				},
			}

			store := &formulaSource{dir: tmpDir, repo: repo}
			_, err := store.moduleFS(context.Background(), modPath)
			if err == nil {
				t.Fatalf("ModuleFS() expected error for invalid module path %q", modPath)
			}
			if syncCalled {
				t.Errorf("syncFn should not be called for invalid module path %q", modPath)
			}
		})
	}
}

func TestFormulaSource_ModuleFS_SerializesSync(t *testing.T) {
	tmpDir := t.TempDir()

	var mu sync.Mutex
	inSync := 0
	maxInSync := 0
	syncCalls := 0
	repo := &formulaSyncRepo{
		syncFn: func(ctx context.Context, ref, path, localDir string) error {
			mu.Lock()
			inSync++
			syncCalls++
			maxInSync = max(maxInSync, inSync)
			mu.Unlock()

			time.Sleep(50 * time.Millisecond)

			mu.Lock()
			inSync--
			mu.Unlock()
			return nil
		},
	}

	store := &formulaSource{dir: tmpDir, repo: repo}

	const calls = 8
	ready := make(chan struct{}, calls)
	start := make(chan struct{})
	errs := make(chan error, calls)
	for i := range calls {
		go func(i int) {
			ready <- struct{}{}
			<-start
			_, err := store.moduleFS(context.Background(), fmt.Sprintf("owner/mod%d", i))
			errs <- err
		}(i)
	}
	for range calls {
		<-ready
	}
	close(start)

	for range calls {
		if err := <-errs; err != nil {
			t.Fatalf("ModuleFS: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if syncCalls != calls {
		t.Fatalf("sync calls = %d, want %d", syncCalls, calls)
	}
	if maxInSync != 1 {
		t.Fatalf("max concurrent sync calls = %d, want 1", maxInSync)
	}
}

func TestFormulaSource_moduleDir(t *testing.T) {
	tmpDir := t.TempDir()
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	tests := []struct {
		modPath string
		wantDir string
	}{
		{"DaveGamble/cJSON", filepath.Join(tmpDir, "DaveGamble", "cJSON")},
		{"madler/zlib", filepath.Join(tmpDir, "madler", "zlib")},
	}

	for _, tt := range tests {
		t.Run(tt.modPath, func(t *testing.T) {
			got, err := store.moduleDir(tt.modPath)
			if err != nil {
				t.Fatalf("moduleDir() failed: %v", err)
			}
			if got != tt.wantDir {
				t.Errorf("moduleDir() = %q, want %q", got, tt.wantDir)
			}

			// Verify directory was created
			info, err := os.Stat(got)
			if err != nil {
				t.Errorf("moduleDir() directory not created: %v", err)
			}
			if !info.IsDir() {
				t.Errorf("moduleDir() path is not a directory")
			}
		})
	}
}

func TestFormulaSource_moduleDir_MkdirAllError(t *testing.T) {
	tmpDir := t.TempDir()
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	parent := filepath.Join(tmpDir, "owner")
	if err := os.WriteFile(parent, []byte("not-a-dir"), 0600); err != nil {
		t.Fatalf("failed to create parent file: %v", err)
	}

	_, err := store.moduleDir("owner/repo")
	if err == nil {
		t.Fatal("moduleDir() expected error when parent path is a file")
	}
}

func TestDefaultFormulaDir_UserCacheDirError(t *testing.T) {
	switch runtime.GOOS {
	case "darwin":
		t.Setenv("HOME", "")
	case "linux", "freebsd", "openbsd", "netbsd", "dragonfly", "solaris", "aix":
		t.Setenv("XDG_CACHE_HOME", "relative/path")
	case "windows":
		t.Setenv("LocalAppData", "")
	default:
		t.Skipf("unsupported GOOS: %s", runtime.GOOS)
	}

	_, err := defaultFormulaDir()
	if err == nil {
		t.Fatal("defaultFormulaDir() expected error from os.UserCacheDir")
	}
}

func TestDefaultFormulaDir_MkdirAllError(t *testing.T) {
	switch runtime.GOOS {
	case "darwin":
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "Library"), []byte("not-a-dir"), 0600); err != nil {
			t.Fatalf("failed to create blocking file: %v", err)
		}
		t.Setenv("HOME", home)
	case "linux", "freebsd", "openbsd", "netbsd", "dragonfly", "solaris", "aix":
		cacheFile := filepath.Join(t.TempDir(), "cache-file")
		if err := os.WriteFile(cacheFile, []byte("not-a-dir"), 0600); err != nil {
			t.Fatalf("failed to create cache file: %v", err)
		}
		t.Setenv("XDG_CACHE_HOME", cacheFile)
	case "windows":
		cacheFile := filepath.Join(t.TempDir(), "cache-file")
		if err := os.WriteFile(cacheFile, []byte("not-a-dir"), 0600); err != nil {
			t.Fatalf("failed to create cache file: %v", err)
		}
		t.Setenv("LocalAppData", cacheFile)
	default:
		t.Skipf("unsupported GOOS: %s", runtime.GOOS)
	}

	_, err := defaultFormulaDir()
	if err == nil {
		t.Fatal("defaultFormulaDir() expected MkdirAll error")
	}
}

func TestFormulaSource_LockModule(t *testing.T) {
	tmpDir := t.TempDir()
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	unlock, err := store.lockModule("DaveGamble/cJSON")
	if err != nil {
		t.Fatalf("LockModule() failed: %v", err)
	}
	defer unlock()

	// Verify lock file was created
	lockFile := filepath.Join(tmpDir, "DaveGamble", "cJSON", ".lock")
	if _, err := os.Stat(lockFile); err != nil {
		t.Errorf("lock file not created: %v", err)
	}
}

func TestFormulaSource_LockModule_Exclusive(t *testing.T) {
	tmpDir := t.TempDir()
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	unlock, err := store.lockModule("madler/zlib")
	if err != nil {
		t.Fatalf("LockModule() failed: %v", err)
	}

	// Try to acquire the same lock from another goroutine
	done := make(chan struct{})
	go func() {
		defer close(done)
		unlock2, err := store.lockModule("madler/zlib")
		if err != nil {
			t.Errorf("second LockModule() failed: %v", err)
			return
		}
		unlock2()
	}()

	// The goroutine should be blocked; give it a moment then release
	select {
	case <-done:
		t.Error("second lock acquired before first was released")
	case <-time.After(50 * time.Millisecond):
		// expected: still blocked
	}

	unlock()
	// Now the goroutine should complete
	select {
	case <-done:
		// success
	case <-time.After(5 * time.Second):
		t.Error("second lock not acquired after first was released")
	}
}

func TestFormulaSource_LockModule_InvalidPath(t *testing.T) {
	tmpDir := t.TempDir()
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	_, err := store.lockModule("")
	if err == nil {
		t.Error("LockModule() expected error for empty path")
	}
}

func TestFormulaSource_ModuleFS_RealRepo(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real repo test in short mode")
	}

	tmpDir := t.TempDir()

	// Use real vcs.Repo with llarmvp-formula repository
	repo, err := vcs.NewRepo("github.com/MeteorsLiu/llarmvp-formula")
	if err != nil {
		t.Fatalf("failed to create vcs.Repo: %v", err)
	}

	store := &formulaSource{dir: tmpDir, repo: repo}

	// Test syncing madler/zlib module (exists in llarmvp-formula)
	ctx := context.Background()
	fsys, err := store.moduleFS(ctx, "madler/zlib")
	if err != nil {
		t.Fatalf("ModuleFS() failed: %v", err)
	}

	// Verify formula file exists
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatalf("failed to read module directory: %v", err)
	}

	if len(entries) == 0 {
		t.Error("module directory is empty after sync")
	}

	// Look for formula files
	hasFormulaFile := false
	for _, entry := range entries {
		t.Logf("found entry: %s", entry.Name())
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".gox" {
			hasFormulaFile = true
		}
	}

	if !hasFormulaFile {
		// Check subdirectories for formula files
		for _, entry := range entries {
			if entry.IsDir() {
				subEntries, err := fs.ReadDir(fsys, entry.Name())
				if err != nil {
					continue
				}
				for _, subEntry := range subEntries {
					t.Logf("found subentry: %s/%s", entry.Name(), subEntry.Name())
					if filepath.Ext(subEntry.Name()) == ".gox" {
						hasFormulaFile = true
						break
					}
				}
			}
		}
	}

	if !hasFormulaFile {
		t.Error("no formula files (.gox) found in synced module")
	}
}

func TestLocalFormula_ModuleFS_Local(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a local module directory with a test file
	localDir := filepath.Join(tmpDir, "local", "testmod")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "test.txt"), []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}

	syncCalled := false
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{
		syncFn: func(ctx context.Context, ref, path, localDir string) error {
			syncCalled = true
			return nil
		},
	}}

	writeVersionsJSON(t, localDir, "test/mod")
	t.Chdir(tmpDir)
	path, err := store.resolveLocal("local/testmod")
	if err != nil {
		t.Fatal(err)
	}
	if path != "test/mod" {
		t.Fatalf("resolved module = %q, want test/mod", path)
	}

	fsys, err := store.moduleFS(context.Background(), path)
	if err != nil {
		t.Fatalf("ModuleFS() failed: %v", err)
	}
	if syncCalled {
		t.Error("remote sync should not be called for local module")
	}

	// Verify we get the local file
	f, err := fsys.Open("test.txt")
	if err != nil {
		t.Fatalf("failed to open file from local FS: %v", err)
	}
	f.Close()
}

func TestLocalFormula_ModuleFS_Remote(t *testing.T) {
	tmpDir := t.TempDir()

	// Create remote module dir
	modDir := filepath.Join(tmpDir, "remote", "mod")
	if err := os.MkdirAll(modDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "remote.txt"), []byte("remote"), 0644); err != nil {
		t.Fatal(err)
	}

	syncCalled := false
	store := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{
		syncFn: func(ctx context.Context, ref, path, localDir string) error {
			syncCalled = true
			return nil
		},
	}}

	// Only "local/mod" is in locals, not "remote/mod"
	store.locals = map[string]string{
		"local/mod": "/some/path",
	}

	_, err := store.moduleFS(context.Background(), "remote/mod")
	if err != nil {
		t.Fatalf("ModuleFS() failed: %v", err)
	}
	if !syncCalled {
		t.Error("remote sync should be called for non-local module")
	}
}

func TestLocalFormula_LockModule(t *testing.T) {
	tmpDir := t.TempDir()
	remote := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	localDir := filepath.Join(tmpDir, "local")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}

	store := *remote
	store.locals = map[string]string{
		"test/mod": localDir,
	}

	// LockModule for local module should still use shared module-path lock.
	unlock, err := store.lockModule("test/mod")
	if err != nil {
		t.Fatalf("LockModule() failed: %v", err)
	}
	defer unlock()

	// Lock file should be module-path scoped under shared store root.
	sharedLock := filepath.Join(tmpDir, "test", "mod", ".lock")
	if _, err := os.Stat(sharedLock); err != nil {
		t.Fatalf("shared lock file not created: %v", err)
	}
	// Local lock file should not be used.
	if _, err := os.Stat(filepath.Join(localDir, ".lock")); err == nil {
		t.Fatal("local .lock should not be used")
	}
}

func TestLocalFormula_LockModule_ExclusiveAcrossLocalAndRemote(t *testing.T) {
	tmpDir := t.TempDir()
	remote := &formulaSource{dir: tmpDir, repo: &formulaSyncRepo{}}

	localDir := filepath.Join(tmpDir, "local")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}

	store := *remote
	store.locals = map[string]string{
		"test/mod": localDir,
	}

	unlock, err := store.lockModule("test/mod")
	if err != nil {
		t.Fatalf("overlay LockModule() failed: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		unlock2, err := remote.lockModule("test/mod")
		if err != nil {
			t.Errorf("remote LockModule() failed: %v", err)
			return
		}
		unlock2()
	}()

	select {
	case <-done:
		t.Fatal("remote lock acquired before overlay lock released")
	case <-time.After(50 * time.Millisecond):
		// expected: blocked by the same module-path lock
	}

	unlock()

	select {
	case <-done:
		// expected
	case <-time.After(5 * time.Second):
		t.Fatal("remote lock not acquired after overlay lock released")
	}
}
