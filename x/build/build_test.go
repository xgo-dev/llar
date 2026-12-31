package build

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goplus/llar/internal/metainfo"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/modules"
	classfile "github.com/goplus/llar/x/runtime/formula"
	"github.com/goplus/llar/x/vcs"
)

// testFormulaDir and testSourceDir are resolved once at init to avoid
// issues with os.Chdir in Build() changing the working directory.
var (
	testFormulaDir string
	testSourceDir  string
)

func init() {
	testFormulaDir, _ = filepath.Abs("testdata/formulas")
	testSourceDir, _ = filepath.Abs("testdata/sources")
}

// ---------------------------------------------------------------------------
// Test helpers for Build() tests
// ---------------------------------------------------------------------------

// Each test gets its own formula tree. The builder receives only loaded modules.
func setupModuleFS(t *testing.T) func(context.Context, string) (fs.FS, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(testFormulaDir)); err != nil {
		t.Fatalf("failed to copy testdata: %v", err)
	}
	root := os.DirFS(dir)
	return func(_ context.Context, path string) (fs.FS, error) {
		return fs.Sub(root, path)
	}
}

func matrixForTest(arch, os string) classfile.Matrix {
	return classfile.Matrix{Require: map[string][]string{"arch": {arch}, "os": {os}}}
}

// setupBuilder uses an isolated workspace and mock source repositories.
func setupBuilder(t *testing.T, matrix classfile.Matrix) *Builder {
	t.Helper()
	b, err := NewBuilder(Options{TargetMatrix: matrix, WorkspaceDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b.newRepo = func(repoPath string) (vcs.Repo, error) {
		modPath := strings.TrimPrefix(repoPath, "github.com/")
		return newMockRepo(filepath.Join(testSourceDir, modPath)), nil
	}
	return b
}

func buildModules(ctx context.Context, b *Builder, mods []*modules.Module, runTest bool) ([]Result, error) {
	var results []Result
	err := modules.Visit(mods, func(m *modules.Module) error {
		result, err := b.Build(ctx, Module{
			Mod:      module.Version{Path: m.Path, Version: m.Version},
			RepoPath: m.RepoPath,
			FS:       m.FS,
			Deps:     modules.Deps(m, mods),
			RunTest:  runTest && m == mods[0],
		})
		if err != nil {
			return err
		}
		results = append(results, result)
		return nil
	})
	return results, err
}

func loadAndBuild(t *testing.T, b *Builder, moduleFS func(context.Context, string) (fs.FS, error), main module.Version, runTest bool) []Result {
	t.Helper()
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load(%s) failed: %v", main.Path, err)
	}
	results, err := buildModules(ctx, b, mods, runTest)
	if err != nil {
		t.Fatalf("Build(%s) failed: %v", main.Path, err)
	}
	return results
}

func findResult(results []Result, path string) (Result, bool) {
	for _, result := range results {
		if result.Module.Path == path {
			return result, true
		}
	}
	return Result{}, false
}

// ---------------------------------------------------------------------------
// NewBuilder tests
// ---------------------------------------------------------------------------

func TestNewBuilder(t *testing.T) {
	t.Run("with workspace dir", func(t *testing.T) {
		tmpDir := t.TempDir()
		b, err := NewBuilder(Options{
			TargetMatrix: matrixForTest("amd64", "linux"),
			WorkspaceDir: tmpDir,
		})
		if err != nil {
			t.Fatalf("NewBuilder() error = %v", err)
		}
		if b.workspaceDir != tmpDir {
			t.Errorf("workspaceDir = %q, want %q", b.workspaceDir, tmpDir)
		}
		if got := b.targetMatrix.Combinations()[0]; got != "amd64-linux" {
			t.Errorf("matrix = %q, want %q", got, "amd64-linux")
		}
		if b.newRepo == nil {
			t.Error("newRepo should be set to default")
		}
	})

	t.Run("default workspace dir", func(t *testing.T) {
		b, err := NewBuilder(Options{
			TargetMatrix: matrixForTest("arm64", "darwin"),
		})
		if err != nil {
			t.Fatalf("NewBuilder() error = %v", err)
		}
		if b.workspaceDir == "" {
			t.Error("workspaceDir should not be empty")
		}
		// Verify the default workspace directory was created
		if _, err := os.Stat(b.workspaceDir); err != nil {
			t.Errorf("default workspace dir not created: %v", err)
		}
		if !strings.Contains(b.workspaceDir, ".llar") {
			t.Errorf("workspace dir %q doesn't contain .llar", b.workspaceDir)
		}
	})
}

// ---------------------------------------------------------------------------
// Build error path tests
// ---------------------------------------------------------------------------

func TestBuild_EmptyTargets(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	results, err := buildModules(context.Background(), b, nil, false)
	if err != nil {
		t.Fatalf("buildModules(nil) error = %v", err)
	}
	if len(results) != 0 {
		t.Errorf("got %d results, want 0", len(results))
	}
}

func TestBuild_TargetMatrixIsAppliedToReloadedFormula(t *testing.T) {
	moduleFS := setupModuleFS(t)
	matrix := classfile.Matrix{
		Require: map[string][]string{"os": {"linux"}},
		Options: map[string][]string{"ssl": {"openssl"}},
	}
	b, err := NewBuilder(Options{
		TargetMatrix: matrix,
		WorkspaceDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	b.newRepo = func(repoPath string) (vcs.Repo, error) {
		modPath := strings.TrimPrefix(repoPath, "github.com/")
		return newMockRepo(filepath.Join(testSourceDir, modPath)), nil
	}
	mods, err := modules.Load(context.Background(), module.Version{Path: "test/targetmatrix", Version: "1.0.0"}, modules.Options{
		ModuleFS: moduleFS,
		Matrix:   matrix,
	})
	if err != nil {
		t.Fatal(err)
	}
	results, err := buildModules(context.Background(), b, mods, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Metadata != "linux|openssl" {
		t.Fatalf("results = %+v, want metadata linux|openssl", results)
	}
}

func TestBuild_SlashInVersion(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	wantRef := "refs/heads/feature/foo"
	wantRepoPath := "github.com/upstream/liba"
	var gotRef, gotRepoPath string
	sourceRepo := newMockRepo(filepath.Join(testSourceDir, "test/liba"))
	sourceRepo.syncRef = &gotRef
	b.newRepo = func(repoPath string) (vcs.Repo, error) {
		gotRepoPath = repoPath
		return sourceRepo, nil
	}
	root := Module{
		FS:       os.DirFS(filepath.Join(testFormulaDir, "test", "liba", "1.0.0")),
		Mod:      module.Version{Path: "test/liba", Version: wantRef},
		RepoPath: wantRepoPath,
	}

	if _, err := b.Build(context.Background(), root); err != nil {
		t.Fatalf("Build() failed for slash-containing version: %v", err)
	}
	if gotRepoPath != wantRepoPath {
		t.Fatalf("newRepo path = %q, want %q", gotRepoPath, wantRepoPath)
	}
	if gotRef != wantRef {
		t.Fatalf("repo.Sync ref = %q, want %q", gotRef, wantRef)
	}
}

func TestRunFormulaHook_RecoversPanic(t *testing.T) {
	wantErr := errors.New("hook failed")
	tests := []struct {
		name      string
		panicVal  any
		wantError string
		wantCause error
	}{
		{
			name:      "error panic",
			panicVal:  wantErr,
			wantError: wantErr.Error(),
			wantCause: wantErr,
		},
		{
			name:      "non-error panic",
			panicVal:  "unexpected failure",
			wantError: "formula hook panic: unexpected failure",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runFormulaHook(func() { panic(tt.panicVal) })
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("runFormulaHook error = %v, want error containing %q", err, tt.wantError)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Fatalf("Build error does not wrap hook error %v: %v", tt.wantCause, err)
			}
		})
	}
}

func TestBuild_RepoCreationError(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	wantErr := errors.New("repo creation failed")
	b.newRepo = func(repoPath string) (vcs.Repo, error) {
		return nil, wantErr
	}

	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}
	_, err = buildModules(ctx, b, mods, false)
	if err == nil {
		t.Fatal("Build() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "repo creation failed") {
		t.Errorf("error = %v, want it to contain %q", err, "repo creation failed")
	}
}

func TestBuild_SyncError(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	wantErr := errors.New("sync failed")
	b.newRepo = func(repoPath string) (vcs.Repo, error) {
		return &errorRepo{syncErr: wantErr}, nil
	}

	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}
	_, err = buildModules(ctx, b, mods, false)
	if err == nil {
		t.Fatal("Build() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "sync failed") {
		t.Errorf("error = %v, want it to contain %q", err, "sync failed")
	}
}

func seedModule(t *testing.T, b *Builder, mod module.Version, info metainfo.Info) string {
	t.Helper()
	dir, err := b.installDir(mod.Path, mod.Version)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, metainfo.File)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := metainfo.Encode(info, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func moduleInfo(t *testing.T, dir string) metainfo.Info {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, metainfo.File))
	if err != nil {
		t.Fatal(err)
	}
	info, err := metainfo.Decode(data, dir)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestBuild_PrePopulatedCache(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	dir := seedModule(t, b, main, metainfo.Info{Metadata: "-lPRECACHED"})
	results := loadAndBuild(t, b, setupModuleFS(t), main, false)
	want := Result{Module: main, Metadata: "-lPRECACHED", OutputDir: dir}
	if len(results) != 1 || results[0] != want {
		t.Fatalf("results = %+v, want %+v", results, want)
	}
}

func TestBuild_RestoredDependencyReplacesLocalResult(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	moduleFS := setupModuleFS(t)
	dep := module.Version{Path: "test/liba", Version: "1.0.0"}
	first := loadAndBuild(t, b, moduleFS, dep, false)
	if len(first) != 1 || first[0].Metadata != "-lA" {
		t.Fatalf("initial build = %+v, want -lA", first)
	}

	// Another worker published liba first. Visiting the restored dependency
	// must replace the local flags before depresult reads ctx.BuildResult.
	seedModule(t, b, dep, metainfo.Info{Metadata: "-lPUBLISHED"})
	root := module.Version{Path: "test/depresult", Version: "1.0.0"}
	results := loadAndBuild(t, b, moduleFS, root, false)
	if len(results) != 2 || results[0].Metadata != "-lPUBLISHED" || results[1].Metadata != "-lPUBLISHED -lDR" {
		t.Fatalf("after restore = %+v, want published dependency flags", results)
	}
}

func TestBuild_InvalidMetainfo(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	dir := seedModule(t, b, main, metainfo.Info{Metadata: "-lOLD"})
	if err := os.WriteFile(filepath.Join(dir, metainfo.File), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	results := loadAndBuild(t, b, setupModuleFS(t), main, false)
	if len(results) != 1 || results[0].Module != main || results[0].Metadata != "-lA" {
		t.Fatalf("results = %+v, want fresh liba build", results)
	}
	if info := moduleInfo(t, dir); info.Metadata != "-lA" {
		t.Fatalf("rebuilt metadata = %q, want -lA", info.Metadata)
	}
}

func TestBuild_MultipleVersions(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	loadAndBuild(t, b, moduleFS, main, false)
	other := module.Version{Path: main.Path, Version: "2.0.0"}
	dir := seedModule(t, b, other, metainfo.Info{Metadata: "-lA2"})
	results := loadAndBuild(t, b, moduleFS, main, false)
	if results[0].Metadata != "-lA" || moduleInfo(t, results[0].OutputDir).Metadata != "-lA" || moduleInfo(t, dir).Metadata != "-lA2" {
		t.Fatal("expected separate metadata for liba 1.0.0 and 2.0.0")
	}
}

func TestBuild_DependencyMetainfo(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	main := module.Version{Path: "test/depresult", Version: "1.0.0"}
	liba := module.Version{Path: "test/liba", Version: "1.0.0"}
	seedModule(t, b, main, metainfo.Info{
		Metadata: "-lOLD",
		Deps:     []module.Version{{Path: liba.Path, Version: "0.9.0"}},
	})
	results := loadAndBuild(t, b, setupModuleFS(t), main, false)
	if len(results) != 2 || results[0].Module != liba || results[1].Module != main {
		t.Fatalf("results = %+v, want liba followed by depresult", results)
	}
	if info := moduleInfo(t, results[0].OutputDir); info.Metadata != "-lA" || len(info.Deps) != 0 {
		t.Fatalf("liba metadata = %+v, want -lA and no deps", info)
	}
	if info := moduleInfo(t, results[1].OutputDir); info.Metadata != "-lA -lDR" || !slices.Equal(info.Deps, []module.Version{liba}) {
		t.Fatalf("depresult metadata = %+v, want fresh build with liba@1.0.0", info)
	}
}

func TestBuild_ReuseIgnoresDependencyOrder(t *testing.T) {
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	main := module.Version{Path: "test/diamond", Version: "1.0.0"}
	liba := module.Version{Path: "test/liba", Version: "1.0.0"}
	libb := module.Version{Path: "test/libb", Version: "1.0.0"}
	seedModule(t, b, main, metainfo.Info{Deps: []module.Version{libb, liba}})
	results := loadAndBuild(t, b, setupModuleFS(t), main, false)
	if got := results[len(results)-1]; got.Module != main || got.Metadata != "" {
		t.Fatalf("result = %+v, want to reuse diamond with empty metadata", got)
	}
}

// ---------------------------------------------------------------------------
// OnTest (RunTest) behaviour tests
// ---------------------------------------------------------------------------

// TestBuild_RunTest_DisabledSkipsOnTest verifies that OnTest callbacks are not
// invoked when Module.RunTest is false, even if the formula defines one.
func TestBuild_RunTest_DisabledSkipsOnTest(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))
	// runTest is false by default.

	main := module.Version{Path: "test/testfail", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	// test/testfail defines an OnTest hook that fails if it runs.
	results, err := buildModules(ctx, b, mods, false)
	if err != nil {
		t.Fatalf("Build() error = %v, want nil", err)
	}
	if len(results) != 1 || results[0].Metadata != "-lFAIL" {
		t.Fatalf("results = %+v, want metadata -lFAIL", results)
	}
}

// TestBuild_RunTest_EnabledSurfacesOnTestError verifies that when runTest is
// enabled, OnTest runs after OnBuild and its errors are wrapped with context
// identifying the failing module.
func TestBuild_RunTest_EnabledSurfacesOnTestError(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	main := module.Version{Path: "test/testfail", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	_, err = buildModules(ctx, b, mods, true)
	if err == nil {
		t.Fatal("Build() error = nil, want onTest failure")
	}
	if !strings.Contains(err.Error(), "onTest failed for test/testfail@1.0.0") {
		t.Errorf("error = %v, want it to describe the failing module", err)
	}
	if !strings.Contains(err.Error(), "nonexistent.txt") {
		t.Errorf("error = %v, want the missing file name", err)
	}
	dir, err := b.installDir(main.Path, main.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, metainfo.File)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("metadata after failed OnTest: %v, want no file", err)
	}
}

// TestBuild_RunTest_ReusesCacheWhenHit verifies that runTest=true reuses the
// build cache: on a cache hit, OnBuild is skipped (cached metadata is returned
// as-is) and OnTest still runs against the cached artifacts. The cache entry
// must not be rewritten since nothing was rebuilt.
func TestBuild_RunTest_ReusesCacheWhenHit(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	seedModule(t, b, module.Version{Path: "test/testhook", Version: "1.0.0"}, metainfo.Info{Metadata: "-lCACHED"})

	main := module.Version{Path: "test/testhook", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	results, err := buildModules(ctx, b, mods, true)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// OnTest must have run even though OnBuild was skipped via cache hit.
	if len(results) != 1 {
		t.Fatalf("results = %+v, want one result", results)
	}
	if data, err := os.ReadFile(filepath.Join(results[0].OutputDir, "ontest.stamp")); err != nil || string(data) != "ran" {
		t.Errorf("OnTest stamp = %q, %v; want ran", data, err)
	}
	// Result metadata should be the cached sentinel value, not the fresh
	// "-lHOOK" that OnBuild would have produced.
	if len(results) == 0 || results[len(results)-1].Metadata != "-lCACHED" {
		t.Errorf("metadata = %+v, want last entry %q (cache should be reused)", results, "-lCACHED")
	}

	entry := moduleInfo(t, results[0].OutputDir)
	if entry.Metadata != "-lCACHED" {
		t.Errorf("cache metadata = %q after cache-hit test run, want %q (no rewrite expected)", entry.Metadata, "-lCACHED")
	}
}

// TestBuild_RunTest_SavesCacheOnMiss verifies that runTest=true writes the
// build cache on a cache miss: OnBuild runs, fresh metadata is produced,
// and the result is persisted for later invocations to reuse.
func TestBuild_RunTest_SavesCacheOnMiss(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	// No pre-populated cache: this is a cache miss.

	main := module.Version{Path: "test/testhook", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	results, err := buildModules(ctx, b, mods, true)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	if len(results) != 1 {
		t.Fatalf("results = %+v, want one result", results)
	}
	if data, err := os.ReadFile(filepath.Join(results[0].OutputDir, "ontest.stamp")); err != nil || string(data) != "ran" {
		t.Errorf("OnTest stamp = %q, %v; want ran", data, err)
	}
	// OnBuild ran; result metadata should reflect the formula output.
	if results[0].Metadata != "-lHOOK" {
		t.Errorf("metadata = %+v, want last entry %q (OnBuild should run on cache miss)", results, "-lHOOK")
	}

	entry := moduleInfo(t, results[0].OutputDir)
	if entry.Metadata != "-lHOOK" {
		t.Errorf("cache metadata = %q, want %q (cache should be written)", entry.Metadata, "-lHOOK")
	}
}

// TestBuild_RunTest_DepOnTestNotInvoked verifies that when runTest is
// enabled, OnTest is invoked only on the root target. A dependency that
// happens to define OnTest must NOT see it triggered by a test run whose
// target is a downstream consumer. This matches the product design
// (issues/106 §9): "onTest runs only after the main module build".
func TestBuild_RunTest_DepOnTestNotInvoked(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	// Both test/hookdep and its dependency test/testhook define OnTest.
	main := module.Version{Path: "test/hookdep", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	results, err := buildModules(ctx, b, mods, true)
	if err != nil {
		t.Fatalf("Build() error = %v, want nil (dep OnTest must not run)", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v, want dependency and root", results)
	}
	if data, err := os.ReadFile(filepath.Join(results[1].OutputDir, "root-ontest.stamp")); err != nil || string(data) != "ran" {
		t.Errorf("root OnTest stamp = %q, %v; want ran", data, err)
	}
	if _, err := os.Stat(filepath.Join(results[0].OutputDir, "ontest.stamp")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dependency OnTest stamp stat error = %v, want file not exist", err)
	}
}

// TestBuild_RunTest_DepCacheStillUsed verifies that when runTest is enabled,
// only the root target runs OnTest. Dependencies whose entries
// exist in the cache must still short-circuit through cache lookup so test
// runs do not pay the cost of rebuilding the full dependency tree.
func TestBuild_RunTest_DepCacheStillUsed(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	seedModule(t, b, module.Version{Path: "test/liba", Version: "1.0.0"}, metainfo.Info{Metadata: "-lA-CACHED"})

	main := module.Version{Path: "test/depresult", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}

	results, err := buildModules(ctx, b, mods, true)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	libaResult, ok := findResult(results, "test/liba")
	if !ok {
		t.Fatal("missing result for test/liba")
	}
	if libaResult.Metadata != "-lA-CACHED" {
		t.Errorf("liba metadata = %q, want %q (dep cache should be consulted under runTest)", libaResult.Metadata, "-lA-CACHED")
	}
	if got := results[len(results)-1].Metadata; got != "-lA-CACHED -lDR" {
		t.Errorf("downstream metadata = %q, want restored liba flags", got)
	}
}

// ---------------------------------------------------------------------------
// Environment and workspace tests (not covered by e2e)
// ---------------------------------------------------------------------------

func TestBuild_EnvRestoration(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	const envKey = "LLAR_BUILD_TEST_ENV"
	os.Setenv(envKey, "original")
	defer os.Unsetenv(envKey)

	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	loadAndBuild(t, b, moduleFS, main, false)

	if got := os.Getenv(envKey); got != "original" {
		t.Errorf("env %s = %q after Build, want %q (restored)", envKey, got, "original")
	}
}

func TestBuild_EnvRestoration_AfterError(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	const envKey = "LLAR_BUILD_TEST_ENV_ERR"
	os.Setenv(envKey, "before_error")
	defer os.Unsetenv(envKey)

	main := module.Version{Path: "test/errmod", Version: "1.0.0"}
	ctx := context.Background()
	mods, err := modules.Load(ctx, main, modules.Options{ModuleFS: moduleFS})
	if err != nil {
		t.Fatalf("modules.Load() failed: %v", err)
	}
	_, _ = buildModules(ctx, b, mods, false)

	// Environment should still be restored even after error
	if got := os.Getenv(envKey); got != "before_error" {
		t.Errorf("env %s = %q after failed Build, want %q", envKey, got, "before_error")
	}
}

func TestBuilder_InstallDir(t *testing.T) {
	b := &Builder{workspaceDir: "/tmp/ws", targetMatrix: matrixForTest("amd64", "linux")}

	dir, err := b.installDir("madler/zlib", "1.0.0")
	if err != nil {
		t.Fatalf("installDir() failed: %v", err)
	}
	want := filepath.Join("/tmp/ws", "madler/zlib@1.0.0-amd64-linux")
	if dir != want {
		t.Errorf("installDir() = %q, want %q", dir, want)
	}
}

func TestBuilder_InstallDir_InvalidPath(t *testing.T) {
	b := &Builder{workspaceDir: "/tmp/ws", targetMatrix: matrixForTest("amd64", "linux")}

	_, err := b.installDir("", "1.0.0")
	if err == nil {
		t.Fatal("installDir('', ...) should fail")
	}

	_, err = b.installDir("/abs/path", "1.0.0")
	if err == nil {
		t.Fatal("installDir('/abs/path', ...) should fail")
	}
}

func TestBuilder_InstallDir_DifferentMatrices(t *testing.T) {
	b1 := &Builder{workspaceDir: "/tmp/ws", targetMatrix: matrixForTest("amd64", "linux")}
	b2 := &Builder{workspaceDir: "/tmp/ws", targetMatrix: matrixForTest("arm64", "darwin")}

	dir1, _ := b1.installDir("test/lib", "1.0.0")
	dir2, _ := b2.installDir("test/lib", "1.0.0")

	if dir1 == dir2 {
		t.Errorf("same installDir for different matrices: %q", dir1)
	}
	if !strings.Contains(dir1, "amd64-linux") {
		t.Errorf("dir1 %q should contain matrix string", dir1)
	}
	if !strings.Contains(dir2, "arm64-darwin") {
		t.Errorf("dir2 %q should contain matrix string", dir2)
	}
}

func TestBuilder_InstallDir_DifferentVersions(t *testing.T) {
	b := &Builder{workspaceDir: "/tmp/ws", targetMatrix: matrixForTest("amd64", "linux")}

	dir1, _ := b.installDir("test/lib", "1.0.0")
	dir2, _ := b.installDir("test/lib", "2.0.0")

	if dir1 == dir2 {
		t.Errorf("same installDir for different versions: %q", dir1)
	}
}

func TestBuild_InstallDirConvention(t *testing.T) {
	moduleFS := setupModuleFS(t)
	b := setupBuilder(t, matrixForTest("amd64", "linux"))

	main := module.Version{Path: "test/liba", Version: "1.0.0"}
	loadAndBuild(t, b, moduleFS, main, false)

	installDir, _ := b.installDir("test/liba", "1.0.0")

	// Verify the path follows workspace/<escaped>@<version>-<matrix>
	rel, err := filepath.Rel(b.workspaceDir, installDir)
	if err != nil {
		t.Fatalf("installDir not under workspace: %v", err)
	}
	want := filepath.Join("test", "liba@1.0.0-amd64-linux")
	if rel != want {
		t.Errorf("installDir rel = %q, want %q", rel, want)
	}

	// Verify directory was created
	if _, err := os.Stat(installDir); err != nil {
		t.Errorf("installDir not created: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Mock types for error testing
// ---------------------------------------------------------------------------

// errorRepo implements vcs.Repo and returns configurable errors.
type errorRepo struct {
	syncErr error
}

func (e *errorRepo) Tags(ctx context.Context) ([]vcs.Tag, error) {
	return []vcs.Tag{{Name: "v1.0.0"}}, nil
}

func (e *errorRepo) Latest(ctx context.Context) (string, error) {
	return "abc123", nil
}

func (e *errorRepo) Refs() vcs.Refs { return mockRefs{} }

func (e *errorRepo) At(ref, localDir string) fs.FS {
	return os.DirFS(".")
}

func (e *errorRepo) Sync(ctx context.Context, ref, path, destDir string) error {
	return e.syncErr
}
