package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/goplus/llar/internal/execbroker"
	"github.com/goplus/llar/internal/metainfo"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/formula"
	classfile "github.com/goplus/llar/x/runtime/formula"
	"github.com/goplus/llar/x/vcs"
)

// Module describes one selected formula and its resolved dependencies.
type Module struct {
	Mod      module.Version
	RepoPath string
	FS       fs.FS
	Deps     []module.Version
	RunTest  bool // Run OnTest even when reusing the installed artifact.
}

// Builder keeps the results of one sequence of builds for a target matrix.
type Builder struct {
	targetMatrix classfile.Matrix
	builtResults map[module.Version]classfile.BuildResult
	stdout       io.Writer
	stderr       io.Writer
	workspaceDir string
	target       Target
	newRepo      func(repoPath string) (vcs.Repo, error) // defaults to vcs.NewRepo
}

// Result describes the installed files and metadata for one module.
type Result struct {
	Module    module.Version
	Metadata  string
	OutputDir string
}

// Options configures a Builder.
type Options struct {
	// TargetMatrix selects the output directory and the formula configuration.
	TargetMatrix classfile.Matrix
	Stdout       io.Writer
	Stderr       io.Writer
	WorkspaceDir string
	Target       Target
}

func runFormulaHook(fn func()) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if panicErr, ok := recovered.(error); ok {
				err = panicErr
				return
			}
			err = fmt.Errorf("formula hook panic: %v", recovered)
		}
	}()
	fn()
	return nil
}

// NewBuilder configures a source build for one target matrix.
func NewBuilder(opts Options) (*Builder, error) {
	workspaceDir := opts.WorkspaceDir
	if workspaceDir == "" {
		var err error
		workspaceDir, err = defaultWorkspaceDir()
		if err != nil {
			return nil, err
		}
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	return &Builder{
		targetMatrix: opts.TargetMatrix,
		builtResults: make(map[module.Version]classfile.BuildResult),
		stdout:       stdout,
		stderr:       stderr,
		workspaceDir: workspaceDir,
		target:       opts.Target,
		newRepo:      vcs.NewRepo,
	}, nil
}

// defaultWorkspaceDir returns the default LLAR workspace directory.
func defaultWorkspaceDir() (string, error) {
	userCacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	workspaceDir := filepath.Join(userCacheDir, ".llar", "workspaces")
	if err := os.MkdirAll(workspaceDir, 0o700); err != nil {
		return "", err
	}
	return workspaceDir, nil
}

// installDir returns the build output directory: workspaceDir/<escapedPath>@<version>-<matrix>.
func (b *Builder) installDir(modPath, version string) (string, error) {
	escaped, err := module.EscapePath(modPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(b.workspaceDir, fmt.Sprintf("%s@%s-%s", escaped, version, b.targetMatrix.Combinations()[0])), nil
}

// A manifest can list zlib and libpng in either order. The selected
// modules have unique paths, and both paths and versions must match.
func sameDeps(selected, recorded []module.Version) bool {
	if len(selected) != len(recorded) {
		return false
	}
	have := make(map[module.Version]bool, len(recorded))
	for _, dep := range recorded {
		have[dep] = true
	}
	for _, dep := range selected {
		if !have[dep] {
			return false
		}
	}
	return true
}

// Build runs one module. The caller builds dependencies first using the
// same Builder and coordinates access to shared output directories.
func (b *Builder) Build(ctx context.Context, target Module) (Result, error) {
	// Save current environment and restore it after OnBuild,
	// that's because OnBuild may break environment
	// TODO(MeteorsLiu): Switch to sandbox to run OnBuild
	savedEnv := os.Environ()
	defer func() {
		os.Clearenv()
		for _, env := range savedEnv {
			k, v, _ := strings.Cut(env, "=")
			os.Setenv(k, v)
		}
	}()

	result, err := b.build(ctx, target)
	if err != nil {
		return Result{}, err
	}

	// A cache hit also updates the record, e.g. after restoring a published zlib.
	var br classfile.BuildResult
	if result.Metadata != "" {
		br.SetMetadata(result.Metadata)
	}
	b.builtResults[result.Module] = br
	return result, nil
}

func (b *Builder) build(ctx context.Context, target Module) (Result, error) {
	var commandMiddleware execbroker.Middleware
	if b.target != nil {
		commandMiddleware = targetMiddleware(b.target)
	}

	mod := target.Mod
	matrixStr := b.targetMatrix.Combinations()[0]

	installDir, err := b.installDir(mod.Path, mod.Version)
	if err != nil {
		return Result{}, err
	}

	infoPath := filepath.Join(installDir, metainfo.File)
	var info metainfo.Info
	data, err := os.ReadFile(infoPath)
	if err == nil {
		info, err = metainfo.Decode(data, installDir)
	}
	hasInfo := err == nil
	reuse := hasInfo && sameDeps(target.Deps, info.Deps)
	result := Result{Module: mod, Metadata: info.Metadata, OutputDir: installDir}
	if reuse && !target.RunTest {
		return result, nil
	}

	loadedFormulas, err := formula.LoadFS(target.FS, ".")
	if err != nil {
		return Result{}, err
	}
	if len(loadedFormulas) != 1 {
		return Result{}, fmt.Errorf("expected one formula for %s@%s, found %d", mod.Path, mod.Version, len(loadedFormulas))
	}
	loadedFormula := loadedFormulas[0]
	loadedFormula.SetMatrix(b.targetMatrix)
	testThisMod := target.RunTest && loadedFormula.OnTest != nil
	if reuse && !testThisMod {
		return result, nil
	}

	// At this point we need to run OnBuild, OnTest, or both. All of
	// them expect a source checkout and a prepared build context, so
	// set those up uniformly regardless of cache state.

	// TODO(MeteorsLiu): Source cache dir (belongs in the vcs layer)
	tmpSourceDir, err := os.MkdirTemp("", fmt.Sprintf("source-%s-%s*", strings.ReplaceAll(mod.Path, "/", "-"), strings.ReplaceAll(mod.Version, "/", "-")))
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(tmpSourceDir)

	repo, err := b.newRepo(target.RepoPath)
	if err != nil {
		return Result{}, err
	}
	if err := repo.Sync(ctx, mod.Version, "", tmpSourceDir); err != nil {
		return Result{}, err
	}

	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return Result{}, err
	}

	getOutputDir := func(_ string, m module.Version) (string, error) {
		return b.installDir(m.Path, m.Version)
	}
	project := &classfile.Project{Deps: target.Deps, SourceFS: target.FS.(fs.ReadFileFS)}
	buildContext := classfile.NewContext(project, tmpSourceDir, installDir, matrixStr, getOutputDir)

	// A sibling built earlier (e.g. libpng before freetype) is not a dependency.
	for _, dep := range target.Deps {
		if br, ok := b.builtResults[dep]; ok {
			buildContext.AddBuildResult(dep, br)
		}
	}

	// If zlib changed, a failed libpng rebuild must not leave its old
	// metadata beside partially overwritten libraries.
	if hasInfo && !reuse {
		if err := os.Remove(infoPath); err != nil {
			return Result{}, err
		}
	}
	if err := execbroker.Do(execbroker.Scope{
		Dir:        tmpSourceDir,
		Stdin:      os.Stdin,
		Stdout:     b.stdout,
		Stderr:     b.stderr,
		Middleware: commandMiddleware,
	}, func() error {
		if !reuse {
			if err := runFormulaHook(func() {
				loadedFormula.OnBuild(buildContext)
			}); err != nil {
				return err
			}
			if len(buildContext.Errs) > 0 {
				return errors.Join(buildContext.Errs...)
			}
			result.Metadata = buildContext.Out.Metadata()
		}

		// Run OnTest against the just-built or cached
		// artifacts, reusing the same build context so tests see a
		// consistent environment either way.
		if testThisMod {
			if err := runFormulaHook(func() {
				loadedFormula.OnTest(buildContext)
			}); err != nil {
				return fmt.Errorf("onTest failed for %s@%s: %w", mod.Path, mod.Version, err)
			}
			if len(buildContext.Errs) > 0 {
				return fmt.Errorf("onTest failed for %s@%s: %w", mod.Path, mod.Version, buildContext.Errs.ToError())
			}
		}
		return nil
	}); err != nil {
		return Result{}, err
	}

	if !reuse {
		data, err := metainfo.Encode(metainfo.Info{Metadata: result.Metadata, Deps: target.Deps}, installDir)
		if err != nil {
			return Result{}, err
		}
		if err := os.MkdirAll(filepath.Dir(infoPath), 0o755); err != nil {
			return Result{}, err
		}
		tmp := infoPath + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return Result{}, err
		}
		if err := os.Rename(tmp, infoPath); err != nil {
			return Result{}, err
		}
	}
	return result, nil
}
