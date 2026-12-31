package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goplus/llar/internal/metainfo"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/runtime/formula"
	"github.com/goplus/llar/x/vcs"
)

func TestParseModuleArg(t *testing.T) {
	// parseModuleArg only parses CLI shape (local detection + @version split).
	// Pattern filtering (e.g. wildcard/escape checks) is covered in local_test.go.
	tests := []struct {
		arg         string
		wantPattern string
		wantVersion string
		wantIsLocal bool
	}{
		{"owner/repo@v1.0.0", "owner/repo", "v1.0.0", false},
		{"owner/repo@1.0.0", "owner/repo", "1.0.0", false},
		{"owner/repo@", "owner/repo", "", false},
		{"owner/repo", "owner/repo", "", false},
		{"@", "", "", false},
		{"org/owner/repo@v2.0.0", "org/owner/repo", "v2.0.0", false},
		{"simple@latest", "simple", "latest", false},
		{"no-version", "no-version", "", false},
		{"multiple@at@signs", "multiple@at", "signs", false},
		// Local patterns
		{".", "", "", true},
		{"./", "", "", true},
		{"./@", "", "", true},
		{"./@v1.0.0", "", "v1.0.0", true},
		{"..", "..", "", true},
		{"../owner/repo", "../owner/repo", "", true},
		{"..@v1.0.0", "..", "v1.0.0", true},
		{"./owner/repo", "owner/repo", "", true},
		{"./owner/../repo", "repo", "", true},
		{"./owner/repo@", "owner/repo", "", true},
		{"./owner/repo@v1.0.0", "owner/repo", "v1.0.0", true},
		{"../owner/repo@v1.0.0", "../owner/repo", "v1.0.0", true},
	}

	for _, tt := range tests {
		t.Run(tt.arg, func(t *testing.T) {
			pattern, version, isLocal, err := parseModuleArg(tt.arg)
			if err != nil {
				t.Fatalf("parseModuleArg(%q) unexpected error: %v", tt.arg, err)
			}
			if pattern != tt.wantPattern {
				t.Errorf("parseModuleArg(%q) pattern = %q, want %q", tt.arg, pattern, tt.wantPattern)
			}
			if version != tt.wantVersion {
				t.Errorf("parseModuleArg(%q) version = %q, want %q", tt.arg, version, tt.wantVersion)
			}
			if isLocal != tt.wantIsLocal {
				t.Errorf("parseModuleArg(%q) isLocal = %v, want %v", tt.arg, isLocal, tt.wantIsLocal)
			}
		})
	}

	absDir := filepath.Join(t.TempDir(), "absmod")
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", absDir, err)
	}
	absCases := []struct {
		arg         string
		wantPattern string
		wantVersion string
	}{
		{absDir, filepath.Clean(absDir), ""},
		{absDir + "@v1.2.3", filepath.Clean(absDir), "v1.2.3"},
	}
	for _, tt := range absCases {
		t.Run(tt.arg, func(t *testing.T) {
			pattern, version, isLocal, err := parseModuleArg(tt.arg)
			if err != nil {
				t.Fatalf("parseModuleArg(%q) unexpected error: %v", tt.arg, err)
			}
			if !isLocal {
				t.Fatalf("parseModuleArg(%q) isLocal = false, want true", tt.arg)
			}
			if pattern != tt.wantPattern {
				t.Fatalf("parseModuleArg(%q) pattern = %q, want %q", tt.arg, pattern, tt.wantPattern)
			}
			if version != tt.wantVersion {
				t.Fatalf("parseModuleArg(%q) version = %q, want %q", tt.arg, version, tt.wantVersion)
			}
		})
	}
}

func TestParseModuleArg_InvalidDotVersion(t *testing.T) {
	invalidArgs := []string{
		".@v1.0.0",
		".@latest",
	}
	for _, arg := range invalidArgs {
		t.Run(arg, func(t *testing.T) {
			_, _, _, err := parseModuleArg(arg)
			if err == nil {
				t.Errorf("parseModuleArg(%q) expected error, got nil", arg)
			}
		})
	}
}

func TestRunMakeReturnsParseErrorBeforeStore(t *testing.T) {
	origStore := newFormulaSource
	storeCalled := false
	newFormulaSource = func() (*formulaSource, error) {
		storeCalled = true
		return nil, fmt.Errorf("unexpected store call")
	}
	defer func() { newFormulaSource = origStore }()

	err := runMake(makeCmd, []string{".@latest"})
	if err == nil {
		t.Fatal("runMake error = nil, want parse error")
	}
	if !strings.Contains(err.Error(), "invalid local pattern") {
		t.Fatalf("runMake error = %v, want invalid local pattern", err)
	}
	if storeCalled {
		t.Fatal("newFormulaSource called after parse error")
	}
}

func TestRunMakeReturnsMatrixErrorBeforeStore(t *testing.T) {
	origArgs := os.Args
	os.Args = []string{"llar", "make", "owner/repo@v1.0.0", "--os"}
	defer func() { os.Args = origArgs }()

	origStore := newFormulaSource
	storeCalled := false
	newFormulaSource = func() (*formulaSource, error) {
		storeCalled = true
		return nil, fmt.Errorf("unexpected store call")
	}
	defer func() { newFormulaSource = origStore }()

	err := runMake(makeCmd, []string{"owner/repo@v1.0.0"})
	if err == nil {
		t.Fatal("runMake error = nil, want matrix error")
	}
	if !strings.Contains(err.Error(), "missing value for matrix flag --os") {
		t.Fatalf("runMake error = %v, want missing matrix value", err)
	}
	if storeCalled {
		t.Fatal("newFormulaSource called after matrix error")
	}
}

func TestBuildModuleRejectsCrossTargetTest(t *testing.T) {
	targetOS, targetArch := "linux", "amd64"
	if runtime.GOOS == targetOS && runtime.GOARCH == targetArch {
		targetArch = "arm64"
	}
	matrix := formula.Matrix{Require: map[string][]string{
		"os":   {targetOS},
		"arch": {targetArch},
	}}

	err := buildModule(context.Background(), nil, "owner/repo", "v1.0.0", matrix, true)
	want := fmt.Sprintf("llar test cannot run %s/%s target on %s/%s host", targetOS, targetArch, runtime.GOOS, runtime.GOARCH)
	if err == nil || err.Error() != want {
		t.Fatalf("buildModule error = %v, want %q", err, want)
	}
}

func TestBuildModuleRejectsCrossTargetMake(t *testing.T) {
	targetOS, targetArch := "linux", "amd64"
	if runtime.GOOS == targetOS && runtime.GOARCH == targetArch {
		targetArch = "arm64"
	}
	matrix := formula.Matrix{Require: map[string][]string{
		"os":   {targetOS},
		"arch": {targetArch},
	}}

	err := buildModule(context.Background(), nil, "owner/repo", "v1.0.0", matrix, false)
	want := fmt.Sprintf("llar make cannot build %s/%s target on %s/%s host", targetOS, targetArch, runtime.GOOS, runtime.GOARCH)
	if err == nil || err.Error() != want {
		t.Fatalf("buildModule error = %v, want %q", err, want)
	}
}

func TestNewFormulaSource(t *testing.T) {
	isolatedWorkspaceDir(t)
	store, err := newFormulaSource()
	if err != nil {
		t.Fatal(err)
	}
	if store == nil {
		t.Fatal("newFormulaSource() returned nil")
	}
}

// Integration tests that run the real `llar make` command.
// Requires network, git, and cmake.

func runMakeCmdStreams(t *testing.T, args ...string) (string, string, error) {
	t.Helper()

	// Save and restore cwd — builder.Build may os.Chdir during build
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	defer os.Chdir(origDir)

	// Reset flags to defaults before each run
	origMakeVerbose := makeVerbose
	origMakeOutput := makeOutput
	origMakeJSON := makeJSON
	makeVerbose = true
	makeOutput = ""
	makeJSON = false
	defer func() {
		makeVerbose = origMakeVerbose
		makeOutput = origMakeOutput
		makeJSON = origMakeJSON
	}()

	// Set os.Args to match what Cobra will see, so resolveMatrix works.
	origArgs := os.Args
	os.Args = append([]string{"llar", "make"}, args...)
	defer func() { os.Args = origArgs }()

	// Execute rootCmd in-process to keep test coverage. Capture command output
	// streams with pipes and drain them concurrently to avoid blocking on full
	// pipe buffers.
	oldStdout := os.Stdout
	stdoutR, stdoutW, _ := os.Pipe()
	os.Stdout = stdoutW
	defer func() { os.Stdout = oldStdout }()

	oldStderr := os.Stderr
	stderrR, stderrW, _ := os.Pipe()
	os.Stderr = stderrW
	defer func() { os.Stderr = oldStderr }()

	var stdoutBuf, stderrBuf bytes.Buffer
	stdoutDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&stdoutBuf, stdoutR)
		stdoutDone <- copyErr
	}()
	stderrDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&stderrBuf, stderrR)
		stderrDone <- copyErr
	}()

	cmd := rootCmd
	cmd.SetArgs(append([]string{"make"}, args...))
	err = cmd.Execute()

	_ = stdoutW.Close()
	if copyErr := <-stdoutDone; copyErr != nil {
		t.Fatalf("failed to capture stdout: %v", copyErr)
	}
	_ = stderrW.Close()
	if copyErr := <-stderrDone; copyErr != nil {
		t.Fatalf("failed to capture stderr: %v", copyErr)
	}
	return stdoutBuf.String(), stderrBuf.String(), err
}

func runMakeCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := runMakeCmdStreams(t, args...)
	return stdout, err
}

func captureProcessStreams(t *testing.T) (*bytes.Buffer, *bytes.Buffer, func()) {
	t.Helper()

	oldStdout := os.Stdout
	stdoutR, stdoutW, _ := os.Pipe()
	os.Stdout = stdoutW

	oldStderr := os.Stderr
	stderrR, stderrW, _ := os.Pipe()
	os.Stderr = stderrW

	var stdoutBuf, stderrBuf bytes.Buffer
	stdoutDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&stdoutBuf, stdoutR)
		stdoutDone <- copyErr
	}()
	stderrDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&stderrBuf, stderrR)
		stderrDone <- copyErr
	}()

	return &stdoutBuf, &stderrBuf, func() {
		_ = stdoutW.Close()
		if copyErr := <-stdoutDone; copyErr != nil {
			t.Fatalf("failed to capture stdout: %v", copyErr)
		}
		os.Stdout = oldStdout

		_ = stderrW.Close()
		if copyErr := <-stderrDone; copyErr != nil {
			t.Fatalf("failed to capture stderr: %v", copyErr)
		}
		os.Stderr = oldStderr
	}
}

// skipLlarhubIntegration temporarily skips tests that read zlib from
// goplus/llarhub. Re-enable them after its main branch adopts the context-only
// onBuild hook required by this LLAR branch.
func skipLlarhubIntegration(t *testing.T) {
	t.Helper()
	t.Skip("goplus/llarhub/main still uses the legacy three-argument onBuild hook")
}

func TestMakeReal_Verbose(t *testing.T) {
	skipLlarhubIntegration(t)

	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	out, err := runMakeCmd(t, "-v", "madler/zlib@v1.3.1")
	if err != nil {
		t.Fatalf("llar make -v failed: %v", err)
	}
	if !strings.Contains(out, "-lz") {
		t.Errorf("expected metadata '-lz' in output, got: %s", out)
	}
}

func TestMakeReal_Silent(t *testing.T) {
	skipLlarhubIntegration(t)

	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	out, err := runMakeCmd(t, "madler/zlib@v1.3.1")
	if err != nil {
		t.Fatalf("llar make failed: %v", err)
	}
	// Should only have metadata, no cmake output
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 || strings.TrimSpace(lines[0]) != "-lz" {
		t.Errorf("expected only '-lz', got %d lines: %q", len(lines), out)
	}
}

func TestMakeReal_OutputZip(t *testing.T) {
	skipLlarhubIntegration(t)

	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	dest := filepath.Join(t.TempDir(), "zlib.zip")
	_, err := runMakeCmd(t, "-o", dest, "madler/zlib@v1.3.1")
	if err != nil {
		t.Fatalf("llar make -o zip failed: %v", err)
	}

	r, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer r.Close()

	hasLib := false
	hasInclude := false
	for _, f := range r.File {
		if strings.HasPrefix(f.Name, "lib/") {
			hasLib = true
		}
		if strings.HasPrefix(f.Name, "include/") {
			hasInclude = true
		}
	}
	if !hasLib {
		t.Error("zip missing lib/ entries")
	}
	if !hasInclude {
		t.Error("zip missing include/ entries")
	}
}

func TestMakeLocal_RealDemoWithRemoteZlibDep(t *testing.T) {
	skipLlarhubIntegration(t)

	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if _, err := exec.LookPath("cmake"); err != nil {
		t.Skip("cmake not found, skipping integration test")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found, skipping integration test")
	}

	formulaDir := setupLocalFormulas(t)

	origDir, _ := os.Getwd()
	os.Chdir(formulaDir)
	defer os.Chdir(origDir)

	workspaceDir := isolatedWorkspaceDir(t)
	matrixStr := computeMatrixStr()

	out, err := runMakeCmd(t, "-v", "./MeteorsLiu/llarzdepdemo@0.1.0")
	if err != nil {
		t.Fatalf("llar make local demo lib failed: %v", err)
	}
	t.Logf("llar make output:\n%s", out)
	if !strings.Contains(out, "-lzshim") {
		t.Errorf("expected metadata '-lzshim' in output, got: %s", out)
	}

	zlibInstall := filepath.Join(workspaceDir, fmt.Sprintf("madler/zlib@v1.3.1-%s", matrixStr))
	if _, err := os.Stat(filepath.Join(zlibInstall, "include", "zlib.h")); err != nil {
		t.Fatalf("remote zlib dependency not built correctly at %s: %v", zlibInstall, err)
	}

	demoInstall := filepath.Join(workspaceDir, fmt.Sprintf("MeteorsLiu/llarzdepdemo@0.1.0-%s", matrixStr))
	if _, err := os.Stat(filepath.Join(demoInstall, "include", "zshim.h")); err != nil {
		t.Fatalf("demo lib not built correctly at %s: %v", demoInstall, err)
	}
	if _, err := os.Stat(filepath.Join(demoInstall, "lib", "libzshim.a")); err != nil {
		// Some platforms may produce only shared library.
		if _, err2 := os.Stat(filepath.Join(demoInstall, "lib", "libzshim.dylib")); err2 != nil {
			t.Fatalf("demo lib artifact not found at %s: %v", demoInstall, err)
		}
	}
}

// TestBuildModule_WorkspaceDirError covers failure to resolve the default workspace.
func TestBuildModule_WorkspaceDirError(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	store := &formulaSource{
		dir: formulaDir, repo: &noopVCSRepo{},
		locals: map[string]string{"test/liba": filepath.Join(formulaDir, "test", "liba")},
	}

	home := filepath.Join(t.TempDir(), "home")
	if err := os.WriteFile(home, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	err := buildModule(context.Background(), store, "test/liba", "1.0.0", computeMatrix(), false)
	if err == nil || !strings.Contains(err.Error(), "failed to get workspace dir") {
		t.Fatalf("buildModule error = %v, want workspace dir error", err)
	}
}

func TestMakeReal_InvalidModule(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	_, err := runMakeCmd(t, "nonexistent/fakepkg@v0.0.1")
	if err == nil {
		t.Fatal("expected error for nonexistent module")
	}
	if !strings.Contains(err.Error(), "failed to load modules") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestMakeReal_NoVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	// No version specified — modules.Load should still work (resolves latest)
	// or fail gracefully
	_, err := runMakeCmd(t, "nonexistent/fakepkg")
	if err == nil {
		t.Fatal("expected error for nonexistent module without version")
	}
}

// TODO: resolve dynamic library symlink issue
// func TestMakeReal_OutputDir(t *testing.T) {
// 	if testing.Short() {
// 		t.Skip("skipping integration test in short mode")
// 	}
//
// 	dest := filepath.Join(t.TempDir(), "zlib-out")
// 	_, err := runMakeCmd(t, "-o", dest, "madler/zlib@v1.3.1")
// 	if err != nil {
// 		t.Fatalf("llar make -o dir failed: %v", err)
// 	}
//
// 	// Verify lib and include directories exist
// 	if _, err := os.Stat(filepath.Join(dest, "lib")); err != nil {
// 		t.Errorf("missing lib/: %v", err)
// 	}
// 	if _, err := os.Stat(filepath.Join(dest, "include")); err != nil {
// 		t.Errorf("missing include/: %v", err)
// 	}
// }

// ---------------------------------------------------------------------------
// Local pattern tests (no network required)
// ---------------------------------------------------------------------------

type noopVCSRepo struct{}

type noopRefs struct{}

func (noopRefs) CompareFunc(a, b string, compareTag func(a, b string) int) int {
	return compareTag(a, b)
}

func (m *noopVCSRepo) Tags(ctx context.Context) ([]vcs.Tag, error)                { return nil, nil }
func (m *noopVCSRepo) Latest(ctx context.Context) (string, error)                 { return "", nil }
func (m *noopVCSRepo) Refs() vcs.Refs                                             { return noopRefs{} }
func (m *noopVCSRepo) At(ref, localDir string) fs.FS                              { return nil }
func (m *noopVCSRepo) Sync(ctx context.Context, ref, path, localDir string) error { return nil }

// Keep source-build fixtures offline without intercepting local install servers.
func offlineBuilds(t *testing.T) {
	t.Helper()
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "llarpackages.xgo.dev" {
			return nil, fmt.Errorf("offline")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	t.Cleanup(func() { http.DefaultClient = previous })
}

func withMockFormulaSource(t *testing.T, store *formulaSource) {
	t.Helper()
	offlineBuilds(t)
	orig := newFormulaSource
	newFormulaSource = func() (*formulaSource, error) { return store, nil }
	t.Cleanup(func() { newFormulaSource = orig })
}

// testdataFormulasDir returns the absolute path to testdata/formulas,
// immune to cwd changes caused by builder.Build.
func testdataFormulasDir(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to get caller info")
	}
	return filepath.Join(filepath.Dir(filename), "testdata", "formulas")
}

func setupLocalFormulas(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	if err := os.CopyFS(tmp, os.DirFS(testdataFormulasDir(t))); err != nil {
		t.Fatalf("failed to copy testdata: %v", err)
	}
	return tmp
}

func computeMatrix() formula.Matrix {
	return formula.Matrix{
		Require: map[string][]string{
			"os":   {runtime.GOOS},
			"arch": {runtime.GOARCH},
		},
	}
}

// computeMatrixStr returns the matrix string derived from the host matrix.
func computeMatrixStr() string {
	matrix := computeMatrix()
	return matrix.Combinations()[0]
}

func prepopulateArtifact(t *testing.T, workspaceDir, modPath, version, matrixStr, metadata string, deps ...module.Version) {
	t.Helper()
	installDir := filepath.Join(workspaceDir, fmt.Sprintf("%s@%s-%s", filepath.FromSlash(modPath), version, matrixStr))
	data, err := metainfo.Encode(metainfo.Info{Metadata: metadata, Deps: deps}, installDir)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(installDir, metainfo.File)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(installDir, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "lib", "liba.a"), []byte("testlib"), 0644); err != nil {
		t.Fatal(err)
	}
}

// isolatedWorkspaceDir redirects HOME to a temp dir so the default workspace
// dir is isolated. Returns the workspace dir path.
func isolatedWorkspaceDir(t *testing.T) string {
	t.Helper()
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpHome)
	t.Cleanup(func() { os.Setenv("HOME", origHome) })

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	return filepath.Join(cacheDir, ".llar", "workspaces")
}

func TestMake_RemoteStoreError(t *testing.T) {
	orig := newFormulaSource
	newFormulaSource = func() (*formulaSource, error) {
		return nil, fmt.Errorf("mock store creation failed")
	}
	defer func() { newFormulaSource = orig }()

	_, err := runMakeCmd(t, "owner/repo@v1.0.0")
	if err == nil {
		t.Fatal("expected error when newFormulaSource fails")
	}
	if got := err.Error(); got != "mock store creation failed" {
		t.Errorf("error = %q, want %q", got, "mock store creation failed")
	}
}

func TestBuildRestoresPublishedArtifacts(t *testing.T) {
	for _, cmd := range []struct {
		name string
		run  func(*testing.T, ...string) (string, error)
	}{
		{"make", runMakeCmd},
		{"test", runTestCmd},
	} {
		t.Run(cmd.name, func(t *testing.T) {
			workspace := isolatedWorkspaceDir(t)
			withMockFormulaSource(t, &formulaSource{dir: setupLocalFormulas(t), repo: &noopVCSRepo{}})
			matrix := computeMatrixStr()
			root := "/test/jsonroot/1.0.0/" + matrix + ".tar.gz"
			dep := "/test/jsondep/1.2.3/" + matrix + ".tar.gz"
			archives := map[string][]byte{
				root: makeInstallArtifact(t, ".tar.gz", "include/root.h", "root", "/build/root", "-lpublished",
					[]module.Version{{Path: "test/jsondep", Version: "1.2.3"}}),
				dep: makeInstallArtifact(t, ".tar.gz", "include/dep.h", "dep", "/build/dep", "-lpublisheddep", nil),
			}
			requests := make(map[string]int)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests[r.URL.Path]++
				body, ok := archives[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(body)
			}))
			defer server.Close()
			redirectDefaultHTTPClient(t, server)

			for range 2 {
				out, err := cmd.run(t, "test/jsonroot@1.0.0")
				if err != nil || strings.TrimSpace(out) != "-lpublished" {
					t.Fatalf("%s = %q, %v, want published root", cmd.name, out, err)
				}
			}
			if len(requests) != 2 || requests[root] != 1 || requests[dep] != 1 {
				t.Fatalf("requests = %v, want one per module", requests)
			}
			assertInstallFile(t, filepath.Join(workspace, "test/jsonroot@1.0.0-"+matrix, "include/root.h"), "root")
			assertInstallFile(t, filepath.Join(workspace, "test/jsondep@1.2.3-"+matrix, "include/dep.h"), "dep")
		})
	}
}

func TestMakePublishedArtifactOutput(t *testing.T) {
	workspace := isolatedWorkspaceDir(t)
	withMockFormulaSource(t, &formulaSource{dir: setupLocalFormulas(t), repo: &noopVCSRepo{}})
	body := makeInstallArtifact(t, ".tar.gz", "include/a.h", "published", "/build", "-lpublished", nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test/liba/1.0.0/"+computeMatrixStr()+"|ON.tar.gz" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	redirectDefaultHTTPClient(t, server)

	dest := filepath.Join(t.TempDir(), "out")
	_, err := runMakeCmd(t, "-o", dest, "--os", runtime.GOOS, "--arch", runtime.GOARCH, "--option", "shared=ON", "test/liba@1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	assertInstallFile(t, filepath.Join(dest, "include/a.h"), "published")
	if _, err := os.Stat(filepath.Join(workspace, "test/liba@1.0.0-"+computeMatrixStr()+"|ON")); !os.IsNotExist(err) {
		t.Fatalf("make -o wrote to the default workspace: %v", err)
	}
}

func TestMakeArtifactFallback(t *testing.T) {
	for _, tt := range []struct {
		name                   string
		custom, stale, corrupt bool
	}{
		{name: "missing"},
		{name: "custom require", custom: true},
		{name: "stale dependencies", stale: true},
		{name: "corrupt archive", corrupt: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupLocalLiba(t)
			var body []byte
			if tt.stale {
				body = makeInstallArtifact(t, ".tar.gz", "include/a.h", "old", "/build", "-lold",
					[]module.Version{{Path: "test/olddep", Version: "1.0.0"}})
			}
			if tt.corrupt {
				body = []byte("corrupt archive")
			}
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if body == nil {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(body)
			}))
			defer server.Close()
			redirectDefaultHTTPClient(t, server)

			args := []string{"./@1.0.0"}
			if tt.custom {
				args = append(args, "--os", runtime.GOOS, "--arch", runtime.GOARCH, "--require", "debug=true")
			}
			out, err := runMakeCmd(t, args...)
			if tt.custom && requests != 0 || !tt.custom && requests != 1 {
				t.Fatalf("unexpected download count %d", requests)
			}
			if tt.corrupt {
				if err == nil || !strings.Contains(err.Error(), "install artifact test/liba@1.0.0") {
					t.Fatalf("make = %q, %v, want archive error", out, err)
				}
				return
			}
			if err != nil || strings.TrimSpace(out) != "-lA" {
				t.Fatalf("make = %q, %v, want locally built -lA", out, err)
			}
		})
	}
}

func TestMakeLocal_BuildSuccess(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(filepath.Join(formulaDir, "test", "liba"))
	defer os.Chdir(origDir)

	// Isolate workspace and pre-populate cache
	workspaceDir := isolatedWorkspaceDir(t)
	matrixStr := computeMatrixStr()
	installDir := filepath.Join(workspaceDir, fmt.Sprintf("test/liba@1.0.0-%s", matrixStr))
	value := "-L" + filepath.Join(installDir, "lib") + " -lA"
	prepopulateArtifact(t, workspaceDir, "test/liba", "1.0.0", matrixStr, value)

	out, err := runMakeCmd(t, "-v", "./@1.0.0")
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}

	// Verify stdout contains exactly the metadata
	got := strings.TrimSpace(out)
	if got != value {
		t.Errorf("stdout = %q, want %q", got, value)
	}

	if _, err := os.Stat(filepath.Join(installDir, metainfo.File)); err != nil {
		t.Fatalf("missing module metadata: %v", err)
	}

	// Verify install dir was used
	libFile := filepath.Join(installDir, "lib", "liba.a")
	data, err := os.ReadFile(libFile)
	if err != nil {
		t.Fatalf("install dir missing lib/liba.a: %v", err)
	}
	if string(data) != "testlib" {
		t.Errorf("lib/liba.a content = %q, want %q", data, "testlib")
	}
}

func TestMakeLocal_JSONOutput(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(filepath.Join(formulaDir, "test", "jsonroot"))
	defer os.Chdir(origDir)

	workspaceDir := isolatedWorkspaceDir(t)
	matrixStr := computeMatrixStr()
	prepopulateArtifact(t, workspaceDir, "test/jsondep", "1.2.3", matrixStr, "-ljsondep")
	prepopulateArtifact(t, workspaceDir, "test/jsonroot", "1.0.0", matrixStr, "-ljsonroot", module.Version{Path: "test/jsondep", Version: "1.2.3"})

	out, err := runMakeCmd(t, "--json", "./@1.0.0")
	if err != nil {
		t.Fatalf("llar make --json failed: %v", err)
	}

	var got struct {
		Path    string `json:"path"`
		Version string `json:"version"`
		Dir     string `json:"dir"`
		Deps    []struct {
			Path    string `json:"path"`
			Version string `json:"version"`
			Dir     string `json:"dir"`
		} `json:"deps"`
		Metadata string `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\nstdout:\n%s", err, out)
	}
	if got.Path != "test/jsonroot" {
		t.Fatalf("path = %q, want %q", got.Path, "test/jsonroot")
	}
	if got.Version != "1.0.0" {
		t.Fatalf("version = %q, want %q", got.Version, "1.0.0")
	}
	rootDir := filepath.Join(workspaceDir, fmt.Sprintf("test/jsonroot@1.0.0-%s", matrixStr))
	if got.Dir != rootDir {
		t.Fatalf("dir = %q, want %q", got.Dir, rootDir)
	}
	if got.Metadata != "-ljsonroot" {
		t.Fatalf("metadata = %q, want %q", got.Metadata, "-ljsonroot")
	}
	if len(got.Deps) != 1 {
		t.Fatalf("deps len = %d, want 1", len(got.Deps))
	}
	if got.Deps[0].Path != "test/jsondep" || got.Deps[0].Version != "1.2.3" {
		t.Fatalf("deps[0] = %+v, want test/jsondep@1.2.3", got.Deps[0])
	}
	depDir := filepath.Join(workspaceDir, fmt.Sprintf("test/jsondep@1.2.3-%s", matrixStr))
	if got.Deps[0].Dir != depDir {
		t.Fatalf("deps[0].dir = %q, want %q", got.Deps[0].Dir, depDir)
	}
}

func TestBuildModuleReturnsOutputPackagingError(t *testing.T) {
	offlineBuilds(t)
	formulaDir := setupLocalFormulas(t)
	store := &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}}

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	sourceRoot := t.TempDir()
	sourceRepo := filepath.Join(sourceRoot, "liba.git")
	sourceWork := filepath.Join(sourceRoot, "work")
	runGit("init", "--bare", sourceRepo)
	runGit("init", sourceWork)
	runGit("-C", sourceWork, "config", "user.email", "test@example.com")
	runGit("-C", sourceWork, "config", "user.name", "llar test")
	if err := os.WriteFile(filepath.Join(sourceWork, "source.txt"), []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("-C", sourceWork, "add", "source.txt")
	runGit("-C", sourceWork, "commit", "-m", "initial")
	runGit("-C", sourceWork, "tag", "1.0.0")
	runGit("-C", sourceWork, "push", sourceRepo, "1.0.0")

	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	runGit("config", "--file", gitConfig,
		fmt.Sprintf("url.file://%s.insteadOf", sourceRepo),
		"https://github.com/test/liba.git")
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)

	blockedParent := filepath.Join(t.TempDir(), "parent")
	if err := os.WriteFile(blockedParent, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	originalOutput := makeOutput
	makeOutput = filepath.Join(blockedParent, "liba.zip")
	t.Cleanup(func() { makeOutput = originalOutput })

	_, _, restoreStreams := captureProcessStreams(t)
	defer restoreStreams()
	if err := buildModule(context.Background(), store, "test/liba", "1.0.0", computeMatrix(), false); err == nil || !strings.Contains(err.Error(), "failed to write output") {
		t.Fatalf("buildModule() error = %v, want output packaging error", err)
	}
}

func setupLocalLiba(t *testing.T) {
	t.Helper()
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	// Avoid a cache hit: OnBuild must run to test where its output goes.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Setenv("LocalAppData", t.TempDir())
	}
	isolatedWorkspaceDir(t)

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	sourceRoot := t.TempDir()
	sourceRepo := filepath.Join(sourceRoot, "liba.git")
	sourceWork := filepath.Join(sourceRoot, "work")
	runGit("init", "--bare", sourceRepo)
	runGit("init", sourceWork)
	runGit("-C", sourceWork, "config", "user.email", "test@example.com")
	runGit("-C", sourceWork, "config", "user.name", "llar test")
	if err := os.WriteFile(filepath.Join(sourceWork, "source.txt"), []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("-C", sourceWork, "add", "source.txt")
	runGit("-C", sourceWork, "commit", "-m", "initial")
	runGit("-C", sourceWork, "tag", "1.0.0")
	runGit("-C", sourceWork, "push", sourceRepo, "1.0.0")

	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	runGit("config", "--file", gitConfig,
		fmt.Sprintf("url.file://%s.insteadOf", sourceRepo),
		"https://github.com/test/liba.git")
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)

	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Join(formulaDir, "test", "liba")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalDir) })
}

func TestMakeLocal_VerboseWritesBuildOutputToStderr(t *testing.T) {
	setupLocalLiba(t)
	stdout, stderr, err := runMakeCmdStreams(t, "-v", "./@1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(stdout); got != "-lA" {
		t.Fatalf("stdout = %q, want metadata -lA", got)
	}
	if !strings.Contains(stderr, "verbose build output") {
		t.Fatalf("stderr = %q, want verbose build output", stderr)
	}
}

func TestBuildModule_SilentSuccess(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	store := &formulaSource{
		dir: formulaDir, repo: &noopVCSRepo{},
		locals: map[string]string{"test/liba": filepath.Join(formulaDir, "test", "liba")},
	}

	workspaceDir := isolatedWorkspaceDir(t)
	matrixStr := computeMatrixStr()
	prepopulateArtifact(t, workspaceDir, "test/liba", "1.0.0", matrixStr, "-lA")

	// Silent mode discards build output while preserving metadata stdout.
	savedJSON := makeJSON
	makeVerbose = false
	makeOutput = ""
	makeJSON = false
	defer func() {
		makeVerbose = true
		makeJSON = savedJSON
	}()

	// Capture stdout to verify metadata output
	origDir, _ := os.Getwd()
	defer os.Chdir(origDir)

	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := buildModule(context.Background(), store, "test/liba", "1.0.0", computeMatrix(), false)

	w.Close()
	os.Stdout = old

	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	got := strings.TrimSpace(buf.String())
	if got != "-lA" {
		t.Errorf("stdout = %q, want %q", got, "-lA")
	}
}

func TestMakeLocal_BuildSuccessOutputZip(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(filepath.Join(formulaDir, "test", "liba"))
	defer os.Chdir(origDir)

	// With -o flag, buildModule creates a fresh temp workspace (no cache).
	// Build fails at git clone. Verify:
	// 1. Error is a build error (module resolution succeeded)
	// 2. Output zip was NOT created (build failed before output packaging)
	dest := filepath.Join(t.TempDir(), "out.zip")
	_, err := runMakeCmd(t, "-v", "-o", dest, "./@1.0.0")
	if err == nil {
		t.Fatal("expected build error for mock module with -o flag")
	}
	if !strings.Contains(err.Error(), "failed to build test/liba@1.0.0") {
		t.Errorf("expected build error, got: %v", err)
	}
	// Zip should not exist since build failed
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("output zip %s should not exist after build failure", dest)
	}
}

func TestMakeLocal_DotPattern(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(filepath.Join(formulaDir, "test", "liba"))
	defer os.Chdir(origDir)

	// ./@1.0.0: module resolution succeeds via overlay, build fails (no real git repo)
	_, err := runMakeCmd(t, "-v", "./@1.0.0")
	if err == nil {
		t.Fatal("expected build error for mock module")
	}
	// Must fail at build stage (git clone), not at module resolution
	if !strings.Contains(err.Error(), "failed to build test/liba@1.0.0") {
		t.Errorf("expected 'failed to build test/liba@1.0.0', got: %v", err)
	}
}

func TestMakeLocal_DotPatternNoVersion(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(filepath.Join(formulaDir, "test", "liba"))
	defer os.Chdir(origDir)

	// "." without version: modules.Load tries latestVersion via real vcs.NewRepo,
	// git ls-remote fails for nonexistent github.com/test/liba
	_, err := runMakeCmd(t, "-v", ".")
	if err == nil {
		t.Fatal("expected error for module without version and no real git repo")
	}
	if !strings.Contains(err.Error(), "failed to load modules") {
		t.Errorf("expected 'failed to load modules' error, got: %v", err)
	}
}

func TestMakeLocal_ExplicitPath(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(formulaDir)
	defer os.Chdir(origDir)

	// ./test/liba@1.0.0: resolution succeeds, build fails (no real git repo)
	_, err := runMakeCmd(t, "-v", "./test/liba@1.0.0")
	if err == nil {
		t.Fatal("expected build error for mock module")
	}
	if !strings.Contains(err.Error(), "failed to build test/liba@1.0.0") {
		t.Errorf("expected 'failed to build test/liba@1.0.0', got: %v", err)
	}
}

func TestMakeLocal_AbsolutePath(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(formulaDir)
	defer os.Chdir(origDir)

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	absModDir := filepath.Join(cwd, "test", "liba")

	// absolute local path + pinned version: resolution succeeds, build fails (no real git repo)
	_, err = runMakeCmd(t, "-v", absModDir+"@1.0.0")
	if err == nil {
		t.Fatal("expected build error for mock module")
	}
	if !strings.Contains(err.Error(), "failed to build test/liba@1.0.0") {
		t.Errorf("expected 'failed to build test/liba@1.0.0', got: %v", err)
	}
}

func TestMakeLocal_NotFound(t *testing.T) {
	formulaDir := setupLocalFormulas(t)
	withMockFormulaSource(t, &formulaSource{dir: formulaDir, repo: &noopVCSRepo{}})

	origDir, _ := os.Getwd()
	os.Chdir(formulaDir)
	defer os.Chdir(origDir)

	_, err := runMakeCmd(t, "-v", "./nonexistent/repo@1.0.0")
	if err == nil {
		t.Fatal("expected error for nonexistent local module")
	}
	// Must fail at versions.json parsing (file not found)
	if !strings.Contains(err.Error(), "failed to parse") {
		t.Errorf("expected 'failed to parse' error, got: %v", err)
	}
}

func TestMakeLocal_InvalidDotSyntax(t *testing.T) {
	_, err := runMakeCmd(t, "-v", ".@v1.0.0")
	if err == nil {
		t.Fatal("expected error for .@version syntax")
	}
	want := `invalid local pattern ".@v1.0.0": use "./@version" instead of ".@version"`
	if got := err.Error(); got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}
