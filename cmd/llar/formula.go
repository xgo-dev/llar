// Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/goplus/llar/internal/lockedfile"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/vcs"
)

type formulaSource struct {
	dir    string
	repo   vcs.Repo
	locals map[string]string
}

var newFormulaSource = func() (*formulaSource, error) {
	dir, err := defaultFormulaDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get formula dir: %w", err)
	}
	repo, err := vcs.NewRepo("github.com/goplus/llarhub")
	if err != nil {
		return nil, err
	}
	return &formulaSource{dir: dir, repo: repo}, nil
}

// For "llar make ./libpng", use the local formula and fetch dependencies
// such as madler/zlib from the shared sparse checkout.
func (s *formulaSource) moduleFS(ctx context.Context, modPath string) (fs.FS, error) {
	if dir, ok := s.locals[modPath]; ok {
		return os.DirFS(dir), nil
	}
	modDir, err := s.moduleDir(modPath)
	if err != nil {
		return nil, err
	}

	// Sync to the repository root directory, not the module directory.
	// The vcs.Repo.Sync will create the module path structure within the destination.
	unlock, err := lockedfile.MutexAt(filepath.Join(s.dir, ".sync.lock")).Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.repo.Sync(ctx, "", modPath, s.dir); err != nil {
		return nil, err
	}

	return os.DirFS(modDir), nil
}

// moduleDir returns the directory path for a module within the repository.
// It creates the directory with 0700 permissions if it doesn't exist.
func (s *formulaSource) moduleDir(modPath string) (string, error) {
	escapedModPath, err := module.EscapePath(modPath)
	if err != nil {
		return "", err
	}
	moduleDir := filepath.Join(s.dir, escapedModPath)

	if err := os.MkdirAll(moduleDir, 0700); err != nil {
		return "", err
	}
	return moduleDir, nil
}

func defaultFormulaDir() (string, error) {
	userCacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	formulaDir := filepath.Join(userCacheDir, ".llar", "formulas")

	if err := os.MkdirAll(formulaDir, 0700); err != nil {
		return "", err
	}
	return formulaDir, nil
}

// Local and remote formulas for the same module write to the same output.
// Both use the shared lock, never a .lock in the user's local checkout.
func (s *formulaSource) lockModule(modPath string) (unlock func(), err error) {
	modDir, err := s.moduleDir(modPath)
	if err != nil {
		return nil, err
	}
	lockFile := filepath.Join(modDir, ".lock")
	return lockedfile.MutexAt(lockFile).Lock()
}
