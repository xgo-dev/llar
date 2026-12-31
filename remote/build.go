// Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package remote provides a client for building and downloading LLAR artifacts.
package remote

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/goplus/llar/mod/module"
	"github.com/qiniu/x/cmdjsonl"
)

const defaultServiceURL = "https://llar.xgo.dev"

// Client uses LLAR's public endpoints for fields left empty.
type Client struct {
	ServiceURL      string // Build service and base for relative URLs returned by Build.
	ArtifactBaseURL string // Direct downloads, optionally under a path prefix.
}

// Options configures Build. Progress optionally receives a copy of progress messages.
type Options struct {
	Matrix   Matrix
	Progress io.Writer
}

// Artifact identifies a published archive for a resolved module version.
type Artifact struct {
	Module module.Version
	Matrix Matrix
	Type   string // "tar.gz" or "zip"

	url string
}

// Each subscriber can edit its artifact (e.g. shared=OFF) independently of Wait.
func (a Artifact) clone() Artifact {
	a.Matrix.Options = maps.Clone(a.Matrix.Options)
	return a
}

type artifactMessage struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

// Event carries one progress message, published artifact, or error.
type Event struct {
	Info     string
	Artifact *Artifact
	Err      error
}

const eventCapacity = 64

// Stream reports the events and final result of a single build.
type Stream struct {
	mu      sync.Mutex
	events  [eventCapacity]Event
	seq     int64
	changed chan struct{}

	done      chan struct{}
	artifacts []Artifact
	err       error
}

// Event subscribes to the build, starting with the oldest retained event.
// The stream retains the last 64 events. Slow readers skip overwritten events.
// Cancel ctx when leaving early, e.g. after reading only the first artifact.
func (s *Stream) Event(ctx context.Context) <-chan Event {
	out := make(chan Event)
	go func() {
		defer close(out)
		var next int64
		for ctx.Err() == nil {
			s.mu.Lock()
			if next == s.seq {
				if s.changed == nil {
					s.changed = make(chan struct{})
				}
				changed := s.changed
				s.mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-s.done:
					// The last event and completion can wake us together.
					// Once done is closed, the producer no longer writes seq.
					if next == s.seq {
						return
					}
				case <-changed:
				}
				continue
			}
			next = max(next, s.seq-eventCapacity)
			event := s.events[next%eventCapacity]
			next++
			s.mu.Unlock()

			if event.Artifact != nil {
				artifact := event.Artifact.clone()
				event.Artifact = &artifact
			}
			select {
			case out <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// Wait returns the full build result without consuming events. Concurrent
// and repeated calls share the same result.
func (s *Stream) Wait() ([]Artifact, error) {
	<-s.done
	return s.artifacts, s.err
}

// Build starts a remote build of mod and its dependencies. The build proceeds
// even if no one subscribes to its events.
func (c *Client) Build(ctx context.Context, mod module.Version, opts Options) *Stream {
	s := &Stream{done: make(chan struct{})}
	opts.Matrix = opts.Matrix.withDefaults()
	opts.Matrix.Options = maps.Clone(opts.Matrix.Options)
	req, err := c.buildRequest(ctx, mod, opts.Matrix)
	go func() {
		defer close(s.done)
		if err == nil {
			err = s.run(req, opts)
		}
		if err != nil {
			s.artifacts = nil
			// Service errors were already sent individually, e.g. two failed dependencies.
			if s.err == nil {
				s.err = err
				s.send(ctx, Event{Err: err})
			}
		}
	}()
	return s
}

func (s *Stream) send(ctx context.Context, event Event) error {
	s.mu.Lock()
	s.events[s.seq%eventCapacity] = event
	s.seq++
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
	s.mu.Unlock()
	return ctx.Err()
}

func (c *Client) serviceURL() (*url.URL, error) {
	serviceURL := c.ServiceURL
	if serviceURL == "" {
		serviceURL = defaultServiceURL
	}
	baseURL, err := url.Parse(serviceURL)
	if err != nil || baseURL.Scheme != "http" && baseURL.Scheme != "https" || baseURL.Host == "" {
		return nil, fmt.Errorf("invalid llard service URL %q", serviceURL)
	}
	return baseURL, nil
}

func (c *Client) buildRequest(ctx context.Context, mod module.Version, matrix Matrix) (*http.Request, error) {
	if mod.Path == "" || mod.Path == "." {
		return nil, fmt.Errorf("invalid module path %q", mod.Path)
	}
	if _, err := module.EscapePath(mod.Path); err != nil {
		return nil, fmt.Errorf("invalid module path %q: %w", mod.Path, err)
	}
	endpoint, err := c.serviceURL()
	if err != nil {
		return nil, err
	}

	require := matrix.Require
	query := url.Values{"arch": {require.Arch}, "os": {require.OS}}
	if require.Libc != "" {
		query.Set("libc", require.Libc)
	}
	for key, value := range matrix.Options {
		if key == "" {
			return nil, fmt.Errorf("matrix key is required")
		}
		if value == "" {
			return nil, fmt.Errorf("matrix %q requires exactly one value", key)
		}
		if key == "os" || key == "arch" || key == "libc" {
			return nil, fmt.Errorf("matrix %q is duplicated", key)
		}
		query.Set(key, value)
	}

	target := mod.Path
	if mod.Version != "" {
		target += "@" + mod.Version
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/v1/artifacts/" + target
	endpoint.RawQuery = query.Encode()
	endpoint.Fragment = ""
	return http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
}

func (message artifactMessage) artifact(matrix Matrix) (Artifact, error) {
	parsed, err := url.Parse(message.ID)
	if err != nil {
		return Artifact{}, fmt.Errorf("invalid artifact id %q: %w", message.ID, err)
	}
	index := strings.LastIndexByte(parsed.Path, '@')
	if index <= 0 || index == len(parsed.Path)-1 {
		return Artifact{}, fmt.Errorf("invalid artifact id %q", message.ID)
	}
	resolved := module.Version{Path: parsed.Path[:index], Version: parsed.Path[index+1:]}
	if _, err := module.EscapePath(resolved.Path); err != nil {
		return Artifact{}, fmt.Errorf("invalid artifact id %q: %w", message.ID, err)
	}
	return Artifact{Module: resolved, Matrix: matrix, Type: message.Type, url: message.URL}, nil
}

func (s *Stream) run(req *http.Request, opts Options) error {
	ctx := req.Context()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("llard returned %s", resp.Status)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-cmdjsonl" {
		return fmt.Errorf("llard returned content type %q, want application/x-cmdjsonl", resp.Header.Get("Content-Type"))
	}
	progress := opts.Progress
	if progress == nil {
		progress = io.Discard
	}

	var responseErrs []error
	var parser cmdjsonl.Parser
	if err := parser.HandleFunc("info", func(message string) error {
		fmt.Fprintln(progress, message)
		return s.send(ctx, Event{Info: message})
	}); err != nil {
		return err
	}
	if err := parser.HandleFunc("error", func(message string) error {
		err := fmt.Errorf("llard: %s", message)
		responseErrs = append(responseErrs, err)
		return s.send(ctx, Event{Err: err})
	}); err != nil {
		return err
	}
	if err := parser.HandleFunc("artifact", func(message artifactMessage) error {
		if message.ID == "" || message.Type == "" {
			return fmt.Errorf("invalid llard artifact")
		}
		artifact, err := message.artifact(opts.Matrix)
		if err != nil {
			return err
		}
		s.artifacts = append(s.artifacts, artifact.clone())
		return s.send(ctx, Event{Artifact: &artifact})
	}); err != nil {
		return err
	}
	parseErr := parser.Parse(resp.Body, bufio.MaxScanTokenSize)
	if len(responseErrs) > 0 {
		s.err = errors.Join(responseErrs...)
		return s.err
	}
	if parseErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return parseErr
	}
	if len(s.artifacts) == 0 {
		return fmt.Errorf("llard returned no artifacts")
	}
	return nil
}
