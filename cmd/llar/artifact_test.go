package main

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/goplus/llar/internal/metainfo"
	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/remote"
	"github.com/goplus/llar/x/runtime/formula"
)

func TestInstallConfigurations(t *testing.T) {
	tests := []struct {
		name   string
		input  formula.Matrix
		query  url.Values
		matrix string
	}{
		{
			name:   "host defaults",
			input:  hostMatrix(),
			query:  url.Values{"arch": {runtime.GOARCH}, "os": {runtime.GOOS}},
			matrix: runtime.GOARCH + "-" + runtime.GOOS,
		},
		{
			name:   "OS override",
			input:  formula.Matrix{Require: map[string][]string{"os": {"testos"}}},
			query:  url.Values{"arch": {runtime.GOARCH}, "os": {"testos"}},
			matrix: runtime.GOARCH + "-testos",
		},
		{
			name:   "architecture override",
			input:  formula.Matrix{Require: map[string][]string{"arch": {"testarch"}}},
			query:  url.Values{"arch": {"testarch"}, "os": {runtime.GOOS}},
			matrix: "testarch-" + runtime.GOOS,
		},
		{
			name: "linux musl with options",
			input: formula.Matrix{
				Require: map[string][]string{"os": {"linux"}, "arch": {"arm64"}, "libc": {"musl"}},
				Options: map[string][]string{"zlib": {"system"}, "ssl": {"openssl"}},
			},
			query:  url.Values{"arch": {"arm64"}, "libc": {"musl"}, "os": {"linux"}, "ssl": {"openssl"}, "zlib": {"system"}},
			matrix: "arm64-musl-linux|openssl-system",
		},
		{
			name:   "linux service libc default",
			input:  formula.Matrix{Require: map[string][]string{"os": {"linux"}, "arch": {"amd64"}}},
			query:  url.Values{"arch": {"amd64"}, "os": {"linux"}},
			matrix: "amd64-linux",
		},
		{
			name:   "darwin",
			input:  formula.Matrix{Require: map[string][]string{"os": {"darwin"}, "arch": {"arm64"}}},
			query:  url.Values{"arch": {"arm64"}, "os": {"darwin"}},
			matrix: "arm64-darwin",
		},
		{
			name:   "windows",
			input:  formula.Matrix{Require: map[string][]string{"os": {"windows"}, "arch": {"amd64"}}},
			query:  url.Values{"arch": {"amd64"}, "os": {"windows"}},
			matrix: "amd64-windows",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace := isolatedWorkspaceDir(t)
			archive := makeInstallArtifact(t, ".zip", "include/root.h", "root", "/build/root", "-I/build/root/include -lroot", nil)
			requests, downloads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/artifacts/test/root@v1.0.0":
					requests++
					if got := r.URL.Query(); !reflect.DeepEqual(got, tt.query) {
						t.Errorf("query = %v, want %v", got, tt.query)
					}
					w.Header().Set("Content-Type", "application/x-cmdjsonl")
					writeInstallCommand(t, w, "info", "installing")
					archiveURL := "/root.zip"
					if requests == 2 {
						archiveURL = "%" // A cache hit must not parse the download URL.
					}
					writeInstallCommand(t, w, "artifact", map[string]string{
						"id": "test/root@v1.0.0?" + tt.query.Encode(), "type": "zip", "url": archiveURL,
					})
				case "/root.zip":
					downloads++
					_, _ = w.Write(archive)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			before := maps.Clone(tt.input.Require)
			var progress bytes.Buffer
			mod := module.Version{Path: "test/root", Version: "v1.0.0"}
			first, err := install(t.Context(), &progress, server.URL, "test/root@v1.0.0", tt.input)
			if err != nil {
				t.Fatal(err)
			}
			wantDir := filepath.Join(workspace, "test/root@v1.0.0-"+tt.matrix)
			if first.Module != mod || first.OutputDir != wantDir || first.Metadata != "-I"+filepath.Join(wantDir, "include")+" -lroot" {
				t.Fatalf("result = %+v, want %v installed in %s", first, mod, wantDir)
			}
			assertInstallFile(t, filepath.Join(first.OutputDir, "include", "root.h"), "root")
			second, err := install(t.Context(), nil, server.URL, "test/root@v1.0.0", tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first, second) || requests != 2 || downloads != 1 {
				t.Fatalf("cache reuse: first=%+v second=%+v requests=%d downloads=%d", first, second, requests, downloads)
			}
			if progress.String() != "installing\n" || !reflect.DeepEqual(tt.input.Require, before) {
				t.Fatalf("progress=%q require=%+v, want unchanged %+v", progress.String(), tt.input.Require, before)
			}
		})
	}
}

func TestDownloadInstallArtifactResponses(t *testing.T) {
	archive := makeInstallArtifact(t, ".zip", "include/root.h", "root", "/build/root", "-lroot", nil)
	tests := []struct {
		name string
		kind string
		url  string
		ctx  func() context.Context
		want string
	}{
		{name: "success", kind: "zip", url: "/artifact.zip"},
		{name: "type", kind: "tar.zst", url: "/artifact", want: `unsupported artifact type "tar.zst"`},
		{name: "URL parse", kind: "zip", url: "%", want: "invalid URL escape"},
		{name: "URL scheme", kind: "zip", url: "file:///tmp/artifact.zip", want: "invalid artifact URL"},
		{name: "status", kind: "zip", url: "/unavailable.zip", want: "download returned 503 Service Unavailable"},
		{name: "canceled", kind: "zip", url: "/artifact.zip", ctx: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, want: "context canceled"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base/v1/artifacts/test/root":
			w.Header().Set("Content-Type", "application/x-cmdjsonl")
			for i, tt := range tests {
				writeInstallCommand(t, w, "artifact", map[string]string{
					"id": fmt.Sprintf("test/lib%d@v1.0.0", i), "type": tt.kind, "url": tt.url,
				})
			}
		case "/artifact.zip":
			_, _ = w.Write(archive)
		case "/unavailable.zip":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := remote.Client{ServiceURL: server.URL + "/base/"}
	artifacts, err := client.Build(t.Context(), module.Version{Path: "test/root"}, remote.Options{}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != len(tests) {
		t.Fatalf("got %d artifacts, want %d", len(artifacts), len(tests))
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.ctx != nil {
				ctx = tt.ctx()
			}
			installDir := filepath.Join(t.TempDir(), "install")
			info, err := downloadInstallArtifact(ctx, &client, artifacts[i], installDir)
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("downloadInstallArtifact() error = %v, want %q", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if info.Metadata != "-lroot" {
				t.Fatalf("metadata = %q", info.Metadata)
			}
			assertInstallFile(t, filepath.Join(installDir, "include", "root.h"), "root")
		})
	}

	t.Run("install preserves symlinks", func(t *testing.T) {
		for _, ext := range []string{".zip", ".tar.gz"} {
			t.Run(ext, func(t *testing.T) {
				var archive string
				data := []byte(`{"metadata":"-lfoo"}`)
				if ext == ".zip" {
					archive = writeTestZip(t,
						zipTestEntry{name: "libfoo.so.1", mode: 0o644, body: []byte("library")},
						zipTestEntry{name: "libfoo.so", mode: fs.ModeSymlink | 0o777, body: []byte("libfoo.so.1")},
						zipTestEntry{name: metainfo.File, mode: 0o644, body: data},
					)
				} else {
					archive = writeTestTarGz(t,
						tarTestEntry{header: tar.Header{Name: "libfoo.so.1", Mode: 0o644}, body: []byte("library")},
						tarTestEntry{header: tar.Header{Name: "libfoo.so", Typeflag: tar.TypeSymlink, Linkname: "libfoo.so.1"}},
						tarTestEntry{header: tar.Header{Name: metainfo.File, Mode: 0o644}, body: data},
					)
				}
				dest := filepath.Join(t.TempDir(), "install")
				if _, err := installDownloadedArtifact(archive, dest); err != nil {
					t.Fatal(err)
				}
				assertInstallFile(t, filepath.Join(dest, metainfo.File), string(data))
				target, err := os.Readlink(filepath.Join(dest, "libfoo.so"))
				if err != nil || target != "libfoo.so.1" {
					t.Fatalf("installed symlink target = %q, error = %v", target, err)
				}
				assertInstallFile(t, filepath.Join(dest, "libfoo.so"), "library")
			})
		}
	})

	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if _, err := downloadInstallArtifact(context.Background(), &client, artifacts[0], filepath.Join(t.TempDir(), "install")); err == nil {
		t.Fatal("downloadInstallArtifact() succeeded with an unavailable temporary directory")
	}
}

func TestInstallDownloadedArtifactErrors(t *testing.T) {
	t.Run("parent", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "parent")
		if err := os.WriteFile(parent, []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := installDownloadedArtifact("artifact.zip", filepath.Join(parent, "install")); err == nil {
			t.Fatal("installDownloadedArtifact() succeeded with an invalid parent")
		}
	})

	t.Run("metadata", func(t *testing.T) {
		archive := writeTestZip(t,
			zipTestEntry{name: "root.h", mode: 0o644, body: []byte("root")},
			zipTestEntry{name: metainfo.File, mode: 0o644, body: []byte(`{}`)},
		)
		if _, err := installDownloadedArtifact(archive, filepath.Join(t.TempDir(), "install")); err == nil || !strings.Contains(err.Error(), "metadata is required") {
			t.Fatalf("installDownloadedArtifact() error = %v, want metadata error", err)
		}
	})
}
