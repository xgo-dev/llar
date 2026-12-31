// Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package remote

import "runtime"

// Require identifies the operating system, architecture, and C library selected
// for a build. For example, linux/arm64 with libc set to musl selects
// the corresponding native artifacts.
type Require struct {
	OS   string
	Arch string
	Libc string
}

// Matrix selects one build combination. For example, shared=ON is a
// single option selection, even when a formula offers both ON and OFF.
type Matrix struct {
	Require Require
	Options map[string]string
}

func (m Matrix) withDefaults() Matrix {
	if m.Require.OS == "" {
		m.Require.OS = runtime.GOOS
	}
	if m.Require.Arch == "" {
		m.Require.Arch = runtime.GOARCH
	}
	return m
}
