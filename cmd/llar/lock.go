package main

import (
	"context"
	"sort"

	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/build"
	"github.com/goplus/llar/x/modules"
)

// Keep shared dependencies locked until all consumers finish. For example,
// libpng and freetype both read zlib after its own build step returns.
// Lock X and Y in the same order even if two matrices reverse their edges.
func buildWithLocks(ctx context.Context, opts *build.Options, mods []*modules.Module, lockModule func(string) (func(), error), runTest bool) ([]build.Result, error) {
	paths := make([]string, len(mods))
	for i, mod := range mods {
		paths[i] = mod.Path
	}
	sort.Strings(paths)
	for _, path := range paths {
		unlock, err := lockModule(path)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	builder, err := build.NewBuilder(*opts)
	if err != nil {
		return nil, err
	}
	if err := restoreArtifacts(ctx, mods, opts.WorkspaceDir, opts.TargetMatrix); err != nil {
		return nil, err
	}

	var results []build.Result
	err = modules.Visit(mods, func(mod *modules.Module) error {
		// By MVS convention mods[0] is the main module. Match its path and
		// version so a dependency's OnTest never runs for a downstream test.
		root := mods[0]
		result, err := builder.Build(ctx, build.Module{
			Mod:      module.Version{Path: mod.Path, Version: mod.Version},
			RepoPath: mod.RepoPath,
			FS:       mod.FS,
			Deps:     modules.Deps(mod, mods),
			RunTest:  runTest && mod.Path == root.Path && mod.Version == root.Version,
		})
		if err != nil {
			return err
		}
		results = append(results, result)
		return nil
	})
	return results, err
}
