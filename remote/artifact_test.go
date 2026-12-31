package remote

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/goplus/llar/mod/module"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestBuildRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		want        string
	}{
		{name: "status", status: http.StatusServiceUnavailable, contentType: "application/x-cmdjsonl", want: "llard returned 503 Service Unavailable"},
		{name: "content type", contentType: "text/plain", body: "artifact {}\n", want: `llard returned content type "text/plain", want application/x-cmdjsonl`},
		{name: "content type syntax", contentType: "application/x-cmdjsonl; invalid", body: "artifact {}\n", want: `llard returned content type "application/x-cmdjsonl; invalid", want application/x-cmdjsonl`},
		{name: "line", contentType: "application/x-cmdjsonl", body: "invalid\n", want: "1: parse error when ParseCommand: no space found"},
		{name: "info JSON", contentType: "application/x-cmdjsonl", body: "info {\n", want: "1: parse error when UnmarshalParam: unexpected end of JSON input"},
		{name: "error JSON", contentType: "application/x-cmdjsonl", body: "error {\n", want: "1: parse error when UnmarshalParam: unexpected end of JSON input"},
		{name: "artifact JSON", contentType: "application/x-cmdjsonl", body: "artifact {\n", want: "1: parse error when UnmarshalParam: unexpected end of JSON input"},
		{name: "artifact fields", contentType: "application/x-cmdjsonl", body: "artifact {\"id\":\"test/root@v1?os=linux\"}\n", want: "1: parse error when CallHandler artifact: invalid llard artifact"},
		{name: "command", contentType: "application/x-cmdjsonl", body: "done {}\n", want: "1: parse error when ParseCommand: unknown command 'done'"},
		{name: "no artifacts", contentType: "application/x-cmdjsonl", body: "info \"checking\"\n", want: "llard returned no artifacts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.contentType != "" {
					w.Header().Set("Content-Type", tt.contentType)
				}
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()
			client := Client{ServiceURL: server.URL}
			opts := Options{Matrix: Matrix{Require: Require{OS: "linux"}}}
			_, err := client.Build(t.Context(), module.Version{Path: "test/root"}, opts).Wait()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Build().Wait() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestBuildReturnsTransportError(t *testing.T) {
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})}
	t.Cleanup(func() { http.DefaultClient = previous })

	client := Client{ServiceURL: "https://llard.example"}
	opts := Options{Matrix: Matrix{Require: Require{OS: "linux"}}}
	stream := client.Build(t.Context(), module.Version{Path: "test/root"}, opts)
	_, err := stream.Wait()
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("Build().Wait() error = %v, want transport error", err)
	}
	event := <-stream.Event(t.Context())
	if failure, ok := event.(Failure); !ok || failure.Err != err {
		t.Fatalf("event = %+v, want Failure with %v", event, err)
	}
}

func TestBuildRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-cmdjsonl")
		_, _ = io.WriteString(w, strings.Repeat("x", bufio.MaxScanTokenSize+1)+"\n")
	}))
	defer server.Close()

	client := Client{ServiceURL: server.URL}
	opts := Options{Matrix: Matrix{Require: Require{OS: "linux"}}}
	_, err := client.Build(t.Context(), module.Version{Path: "test/root"}, opts).Wait()
	if err == nil || err.Error() != "1: parse error when ReadLine: line too long" {
		t.Fatalf("Build().Wait() error = %v, want oversized line error", err)
	}
}

func TestClientRejectsInvalidOptions(t *testing.T) {
	tests := []struct {
		options map[string]string
		want    string
	}{
		{map[string]string{"": "ON"}, "matrix key is required"},
		{map[string]string{"ssl": ""}, `matrix "ssl" requires exactly one value`},
		{map[string]string{"os": "linux"}, `matrix "os" is duplicated`},
		{map[string]string{"arch": "arm64"}, `matrix "arch" is duplicated`},
		{map[string]string{"libc": "musl"}, `matrix "libc" is duplicated`},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			client := Client{ServiceURL: "https://invalid.example"}
			_, err := client.Build(t.Context(), module.Version{Path: "test/root"}, Options{Matrix: Matrix{Options: tt.options}}).Wait()
			if err == nil || err.Error() != tt.want {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestClientDefaultService(t *testing.T) {
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.URL.Scheme + "://" + r.URL.Host; got != defaultServiceURL {
			t.Errorf("service URL = %q, want %q", got, defaultServiceURL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/x-cmdjsonl"}},
			Body:       http.NoBody,
		}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = previous })
	var client Client
	_, err := client.Build(t.Context(), module.Version{Path: "test/root"}, Options{}).Wait()
	if err == nil || !strings.Contains(err.Error(), "llard returned no artifacts") {
		t.Fatalf("error = %v, want empty service response", err)
	}
}

func TestDownloadKodo(t *testing.T) {
	mod := module.Version{Path: "madler/zlib", Version: "v1.3.1"}
	matrix := Matrix{
		Require: Require{Arch: "arm64", OS: "linux", Libc: "musl"},
		Options: map[string]string{"zlib": "system", "shared": "ON"},
	}
	var requests []string
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.String())
		if r.URL.Host == "llard.example" && strings.HasPrefix(r.URL.Path, "/v1/artifacts/") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-cmdjsonl"}},
				Body:       io.NopCloser(strings.NewReader("artifact {\"id\":\"madler/zlib@v1.3.1\",\"type\":\"tar.gz\"}\n")),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("archive"))}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = previous })

	client := Client{ServiceURL: "https://llard.example"}
	download := func(artifact Artifact) {
		t.Helper()
		resp, err := client.Download(t.Context(), artifact)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != "archive" || resp.Module != mod || resp.Type != "tar.gz" {
			t.Fatalf("download = %+v, body = %q, error = %v", resp.Artifact, body, err)
		}
	}
	download(Artifact{Module: mod, Matrix: matrix})
	download(Artifact{Module: mod})

	stream := client.Build(t.Context(), mod, Options{Matrix: matrix})
	event := <-stream.Event(t.Context())
	if artifact, ok := event.(Artifact); !ok || artifact.Module != mod {
		t.Fatalf("expected artifact for %v, got %+v", mod, event)
	}
	artifacts, err := stream.Wait()
	if err != nil || len(artifacts) != 1 {
		t.Fatalf("Wait() = %v, %v", artifacts, err)
	}
	got := artifacts[0].Matrix
	if got.Require != matrix.Require || !maps.Equal(got.Options, matrix.Options) {
		t.Fatalf("matrix = %+v, want %+v", got, matrix)
	}
	download(artifacts[0])

	client.ArtifactBaseURL = "https://cdn.example.com/llar/packages/"
	download(Artifact{Module: mod, Matrix: matrix})
	client.ArtifactBaseURL = "https://cdn.example.com/llar/packages"
	download(artifacts[0])
	download(Artifact{Module: mod, Type: "tar.gz", url: "/build/zlib.tar.gz"})
	download(Artifact{Module: mod, Type: "tar.gz", url: "https://llarpackages.xgo.dev/build/zlib.tar.gz"})

	const mirror = "GET https://cdn.example.com/llar/packages/madler/zlib/v1.3.1/arm64-musl-linux%7CON-system.tar.gz"
	const archive = "GET https://llarpackages.xgo.dev/madler/zlib/v1.3.1/arm64-musl-linux%7CON-system.tar.gz"
	want := []string{
		archive,
		"GET https://llarpackages.xgo.dev/madler/zlib/v1.3.1/" + runtime.GOARCH + "-" + runtime.GOOS + ".tar.gz",
		"GET https://llard.example/v1/artifacts/madler/zlib@v1.3.1?arch=arm64&libc=musl&os=linux&shared=ON&zlib=system",
		archive,
		mirror,
		mirror,
		"GET https://llard.example/build/zlib.tar.gz",
		"GET https://llarpackages.xgo.dev/build/zlib.tar.gz",
	}
	if !slices.Equal(requests, want) {
		t.Fatalf("requests = %v, want %v", requests, want)
	}
}

func TestStreamSubscribers(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/x-cmdjsonl"}},
			Body:       reader,
		}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = previous })

	ctx := t.Context()
	matrix := Matrix{Options: map[string]string{"shared": "ON"}}
	stream := new(Client).Build(ctx, module.Version{Path: "test/root"}, Options{Matrix: matrix})
	fast := stream.Event(ctx)
	slowCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	slow := stream.Event(slowCtx)

	const count = 2*eventCapacity + 3
	var waiters sync.WaitGroup
	for range 2 {
		waiters.Go(func() {
			artifacts, err := stream.Wait()
			if err != nil || len(artifacts) != count {
				t.Errorf("Wait() returned %d artifacts, %v, want %d", len(artifacts), err, count)
			}
		})
	}

	for i := range count {
		if _, err := fmt.Fprintf(writer, "artifact {\"id\":\"test/lib%d@v1\",\"type\":\"tar.gz\"}\n", i); err != nil {
			t.Fatal(err)
		}
		event := <-fast
		artifact, ok := event.(Artifact)
		if !ok || artifact.Module.Path != fmt.Sprintf("test/lib%d", i) {
			t.Fatalf("fast reader event %d = %+v", i, event)
		}
		if i == 0 {
			first := <-slow
			other, ok := first.(Artifact)
			if !ok || other.Module.Path != "test/lib0" {
				t.Fatalf("slow reader first event = %+v", first)
			}
		}
	}
	writer.Close()
	waiters.Wait()
	if _, ok := <-fast; ok {
		t.Fatal("fast reader received an extra event")
	}
	cancel()
	for range slow {
	}

	next := count - eventCapacity
	for event := range stream.Event(ctx) {
		artifact, ok := event.(Artifact)
		if !ok || artifact.Module.Path != fmt.Sprintf("test/lib%d", next) {
			t.Fatalf("late reader event %d = %+v", next, event)
		}
		next++
	}
	if next != count {
		t.Fatalf("late reader stopped at %d, want %d", next, count)
	}
}

func TestStreamCancelSubscription(t *testing.T) {
	stream := &Stream{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	events := stream.Event(ctx)
	cancel()
	if _, ok := <-events; ok {
		t.Fatal("canceled subscription received an event")
	}

	other := stream.Event(t.Context())
	stream.send(t.Context(), Info("building"))
	close(stream.done)
	if event := <-other; event != Info("building") {
		t.Fatalf("other subscription got %+v", event)
	}
	if _, ok := <-other; ok {
		t.Fatal("other subscription received an extra event")
	}
}
