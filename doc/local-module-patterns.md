Local Module Patterns for `llar make`
====

## Overview

`llar make` supports local filesystem patterns to build formulas from the local
working directory instead of fetching them from the remote llarhub repository.
This is primarily used in CI within the llarhub repo itself, where formulas
under development need to be built locally while their dependencies are still
resolved from remote.

## Supported Patterns

| Pattern | Meaning | Version |
|---------|---------|---------|
| `owner/repo@ver` | Remote module | Specified by `@ver` |
| `owner/repo` | Remote module | Resolved to latest via git tags |
| `.` | Current directory module | Resolved to latest via git tags |
| `..` | Parent directory module (subject to local root boundary) | Resolved to latest via git tags |
| `./@ver` | Current directory module | Specified by `@ver` |
| `../repo@ver` | Relative local module path | Specified by `@ver` |
| `./owner/repo` | Module at specified path | Resolved to latest via git tags |
| `./owner/repo@ver` | Module at specified path | Specified by `@ver` |
| `/abs/path/to/module@ver` | Absolute local module path (subject to local root boundary) | Specified by `@ver` |

Local patterns follow Go-style filesystem forms (`.`, `..`, `./x`, `../x`,
absolute paths). `.` is shorthand for current directory.
The syntax `.@version` is **invalid** and produces an error — use `./@version`
instead, which aligns with `./owner/repo@version`.

For safety, local patterns are still constrained by the nearest local module
root (`versions.json`): paths escaping that root are rejected.

When version is omitted, `modules.Load` resolves the latest version from the
module's source repository git tags using the formula-defined comparator.

### Planned (TODO)

| Pattern | Meaning | Version |
|---------|---------|---------|
| `./owner/...` | All modules under an owner | Cannot specify; each resolved to latest |
| `./...` | All modules in current tree | Cannot specify; each resolved to latest |

These wildcard patterns are not yet supported because there is no way to
specify per-module versions.

## Architecture

`llar make` and `llar test` share the same formula lookup path in `cmd/llar`. The CLI chooses where each module's formulas come from. The loader chooses a formula version and resolves its dependencies.

1. `parseModuleArg` separates the pattern and optional version.
2. For a local pattern, `source.resolveLocal` reads the module path from `versions.json`, registers the directory under that path, and returns the path to the command.
3. `runBuild` passes the resulting formula source to `buildModule`, which supplies `source.moduleFS` to `modules.Load`.
4. As the dependency graph grows, `source.moduleFS` returns the local directory for a matching module path. For other paths it calls `vcs.Repo.Sync` on the shared llarhub checkout and opens the requested module directory.

## Pattern Resolution Details

### `.` / `..` / relative / absolute local paths

Walks **up** from `cwd` looking for `versions.json`. Reads its `path` field
to determine the module path. For non-empty local patterns, resolves a target
directory from `(cwd, pattern)` (absolute patterns stay absolute; relative
patterns are joined to `cwd`) and reads `targetDir/versions.json`. The `path` field determines
the module path (which may differ from the directory structure).

## Formula lookup

```go
opts := modules.Options{
    ModuleFS: source.moduleFS,
    Matrix:   matrix,
}
mods, err := modules.Load(ctx, main, opts)
```

`ModuleFS` takes a context and a module path. The returned filesystem is rooted at the module's formula directory and must implement `fs.ReadFileFS`. Dependency lookups can run concurrently. The CLI serializes Git updates to the shared sparse checkout with `.sync.lock`.

The CLI locks the module paths returned by `modules.Load` in sorted order before calling `Builder.Build`. The locks live under the shared formula directory, so local and remote builds of the same module share a lock. The CLI releases them in reverse order when the build returns or lock acquisition fails. Output formatting and export happen after release.

## Execution Flow

```text
llar make ./madler/zlib@v1.3.1

1. parseModuleArg("./madler/zlib@v1.3.1")
   -> pattern="madler/zlib", version="v1.3.1", isLocal=true

2. source.resolveLocal("madler/zlib")
   -> reads cwd/madler/zlib/versions.json
   -> registers the directory and returns "madler/zlib"

3. modules.Load(ctx, main, opts)
   -> reads the local zlib formula
   -> fetches other modules' formulas from llarhub as needed

4. buildWithLocks(ctx, builder, mods, source.lockModule)
   -> locks the selected module paths in sorted order
   -> builder.Build(ctx, mods) builds dependencies first
   -> releases the locks before writing the result
```
