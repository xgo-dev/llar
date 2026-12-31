// Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package remote

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const defaultArtifactBaseURL = "https://llarpackages.xgo.dev"

// Response contains an artifact and the stream of its archive bytes.
type Response struct {
	Artifact
	Body io.ReadCloser
}

// Download opens a published archive without requesting a build. Artifacts
// returned by Build use the service's URL when available. A module version
// and matrix alone select the archive under ArtifactBaseURL.
// The caller must close the response body.
func (c *Client) Download(ctx context.Context, artifact Artifact) (*Response, error) {
	rawURL := cmp.Or(artifact.url, c.ArtifactBaseURL, defaultArtifactBaseURL)
	source, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if artifact.url == "" {
		artifact.Matrix = artifact.Matrix.withDefaults()
		artifact.Type = "tar.gz"
		key := url.URL{Path: artifact.kodoKey()}
		source = source.JoinPath(key.EscapedPath())
	} else if !source.IsAbs() {
		baseURL, err := c.serviceURL()
		if err != nil {
			return nil, err
		}
		source = baseURL.ResolveReference(source)
	}
	if source.Scheme != "http" && source.Scheme != "https" || source.Host == "" {
		return nil, fmt.Errorf("invalid artifact URL %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		resp.Body.Close()
		return nil, fmt.Errorf("download returned %s", resp.Status)
	}
	return &Response{Artifact: artifact, Body: resp.Body}, nil
}

// Published Kodo keys use arch[-libc]-os and option values in key order.
// For example, shared=ON for Linux/arm64 gives arm64-linux|ON.tar.gz.
func (a Artifact) kodoKey() string {
	req := a.Matrix.Require
	name := req.Arch
	if req.Libc != "" {
		name += "-" + req.Libc
	}
	name += "-" + req.OS
	if len(a.Matrix.Options) > 0 {
		values := make([]string, 0, len(a.Matrix.Options))
		for _, key := range slices.Sorted(maps.Keys(a.Matrix.Options)) {
			values = append(values, a.Matrix.Options[key])
		}
		name += "|" + strings.Join(values, "-")
	}
	return strings.Trim(a.Module.Path, "/") + "/" + strings.Trim(a.Module.Version, "/") + "/" + name + ".tar.gz"
}
