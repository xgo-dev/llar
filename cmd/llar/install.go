package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/goplus/llar/internal/metainfo"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/remote"
	"github.com/goplus/llar/x/runtime/formula"
	"github.com/spf13/cobra"
)

const llardServiceURL = "https://llar.xgo.dev"

var installVerbose bool
var installOutput string
var installJSON bool

var installCmd = &cobra.Command{
	Use:                "install [module@version]",
	Short:              "Install a module from LLAR Cloud",
	Long:               `Install obtains the selected module build from LLAR Cloud and installs it with its dependencies into the local LLAR workspace. Missing builds are produced on demand and shared for future installs.`,
	Args:               cobra.ExactArgs(1),
	FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
	RunE:               runInstall,
}

func init() {
	installCmd.Flags().BoolVarP(&installVerbose, "verbose", "v", false, "Enable verbose build output")
	installCmd.Flags().StringVarP(&installOutput, "output", "o", "", "Output path (directory, .zip file, or .tar.gz file)")
	installCmd.Flags().BoolVarP(&installJSON, "json", "j", false, "Print module result as JSON")
	rootCmd.AddCommand(installCmd)
}

func runInstall(cmd *cobra.Command, args []string) error {
	var err error
	if installOutput != "" {
		installOutput, err = filepath.Abs(installOutput)
		if err != nil {
			return fmt.Errorf("failed to resolve output path: %w", err)
		}
	}
	matrix, err := resolveMatrix(cmd)
	if err != nil {
		return err
	}
	var progress io.Writer
	if installVerbose {
		progress = cmd.ErrOrStderr()
	}
	result, err := install(cmd.Context(), progress, llardServiceURL, args[0], matrix)
	if err != nil {
		return err
	}
	if err := writeModuleResult(cmd.OutOrStdout(), result, installJSON); err != nil {
		return err
	}
	if installOutput != "" {
		// TODO: Let install clients request the remote artifact compression format.
		// Until then, .zip and .tar.gz outputs repackage the installed root while
		// directory outputs, for example "-o ./zlib-out", copy its files directly.
		if err := writeModuleOutput(result, installOutput); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}
	}
	return nil
}

func install(ctx context.Context, progress io.Writer, serviceURL, arg string, matrix formula.Matrix) (moduleOutputResult, error) {
	modPath, version, isLocal, err := parseModuleArg(arg)
	if err != nil {
		return moduleOutputResult{}, err
	}
	if isLocal {
		return moduleOutputResult{}, fmt.Errorf("llar install does not support local formulas: %q", arg)
	}
	target, err := remoteMatrix(matrix)
	if err != nil {
		return moduleOutputResult{}, err
	}
	client := remote.Client{ServiceURL: serviceURL}
	stream := client.Build(ctx, module.Version{Path: modPath, Version: version}, remote.Options{Matrix: target})
	if progress != nil {
		for event := range stream.Event(ctx) {
			if event.Artifact == nil && event.Err == nil {
				fmt.Fprintln(progress, event.Info)
			}
		}
	}
	artifacts, err := stream.Wait()
	if err != nil {
		return moduleOutputResult{}, err
	}

	workspace, err := defaultWorkspaceDir()
	if err != nil {
		return moduleOutputResult{}, err
	}
	selected := hostMatrix()
	maps.Copy(selected.Require, matrix.Require)
	selected.Options = matrix.Options
	var result moduleOutputResult
	matrixStr := selected.Combinations()[0]
	for _, artifact := range artifacts {
		mod := artifact.Module
		dir, err := artifactDir(workspace, mod, matrixStr)
		if err != nil {
			return moduleOutputResult{}, err
		}
		info, err := localArtifact(dir)
		if err != nil {
			info, err = downloadInstallArtifact(ctx, &client, artifact, dir)
			if err != nil {
				return moduleOutputResult{}, fmt.Errorf("install artifact %s@%s: %w", mod.Path, mod.Version, err)
			}
		}
		if mod.Path == modPath {
			result.Module = mod
			result.Metadata = info.Metadata
			result.OutputDir = dir
		} else {
			result.Deps = append(result.Deps, moduleOutputDep{Module: mod, OutputDir: dir})
		}
	}
	return result, nil
}

func remoteMatrix(matrix formula.Matrix) (remote.Matrix, error) {
	if len(matrix.Require) == 0 && len(matrix.Options) == 0 {
		return remote.Matrix{}, fmt.Errorf("build matrix is required")
	}
	var target remote.Matrix
	for key, values := range matrix.Require {
		if key == "" {
			return remote.Matrix{}, fmt.Errorf("matrix key is required")
		}
		if len(values) != 1 || values[0] == "" {
			return remote.Matrix{}, fmt.Errorf("matrix %q requires exactly one value", key)
		}
		switch key {
		case "os":
			target.Require.OS = values[0]
		case "arch":
			target.Require.Arch = values[0]
		case "libc":
			target.Require.Libc = values[0]
		default:
			return remote.Matrix{}, fmt.Errorf("llar install does not support require %q; use os, arch, or libc", key)
		}
	}
	target.Options = make(map[string]string, len(matrix.Options))
	for key, values := range matrix.Options {
		if key == "" {
			return remote.Matrix{}, fmt.Errorf("matrix key is required")
		}
		if len(values) != 1 || values[0] == "" {
			return remote.Matrix{}, fmt.Errorf("matrix %q requires exactly one value", key)
		}
		target.Options[key] = values[0]
	}
	return target, nil
}

func defaultWorkspaceDir() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	workspace := filepath.Join(cacheDir, ".llar", "workspaces")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return "", err
	}
	return workspace, nil
}

func artifactDir(workspace string, mod module.Version, matrix string) (string, error) {
	escaped, err := module.EscapePath(mod.Path)
	if err != nil {
		return "", fmt.Errorf("invalid module path %q: %w", mod.Path, err)
	}
	return filepath.Join(workspace, fmt.Sprintf("%s@%s-%s", escaped, mod.Version, matrix)), nil
}

func localArtifact(dir string) (metainfo.Info, error) {
	data, err := os.ReadFile(filepath.Join(dir, metainfo.File))
	if err != nil {
		return metainfo.Info{}, err
	}
	return metainfo.Decode(data, dir)
}

func downloadInstallArtifact(ctx context.Context, client *remote.Client, artifact remote.Artifact, installDir string) (metainfo.Info, error) {
	if artifact.Type != "tar.gz" && artifact.Type != "zip" {
		return metainfo.Info{}, fmt.Errorf("unsupported artifact type %q", artifact.Type)
	}

	resp, err := client.Download(ctx, artifact)
	if err != nil {
		return metainfo.Info{}, err
	}
	return installResponse(resp, installDir)
}

func installResponse(resp *remote.Response, installDir string) (metainfo.Info, error) {
	defer resp.Body.Close()

	file, err := os.CreateTemp("", "llar-install-*."+resp.Type)
	if err != nil {
		return metainfo.Info{}, err
	}
	defer file.Close()
	defer os.Remove(file.Name())
	if _, err := io.Copy(file, resp.Body); err != nil {
		return metainfo.Info{}, err
	}
	return installDownloadedArtifact(file.Name(), installDir)
}

func installDownloadedArtifact(fileName, installDir string) (metainfo.Info, error) {
	parent := filepath.Dir(installDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return metainfo.Info{}, err
	}
	stagingDir, err := os.MkdirTemp(parent, ".llar-install-*")
	if err != nil {
		return metainfo.Info{}, err
	}
	defer os.RemoveAll(stagingDir)
	if err := os.Chmod(stagingDir, 0o755); err != nil {
		return metainfo.Info{}, err
	}

	data, err := unpack(fileName, stagingDir)
	if err != nil {
		return metainfo.Info{}, err
	}
	info, err := metainfo.Decode(data, installDir)
	if err != nil {
		return metainfo.Info{}, err
	}
	// Keep {{.InstallDir}} in the file so a relocated module expands its own path.
	root, err := os.OpenRoot(stagingDir)
	if err != nil {
		return metainfo.Info{}, err
	}
	err = writeUnpackedFile(root, filepath.FromSlash(metainfo.File), 0o644, bytes.NewReader(data))
	root.Close()
	if err != nil {
		return metainfo.Info{}, err
	}
	if err := os.RemoveAll(installDir); err != nil {
		return metainfo.Info{}, err
	}
	if err := os.Rename(stagingDir, installDir); err != nil {
		return metainfo.Info{}, err
	}
	return info, nil
}
