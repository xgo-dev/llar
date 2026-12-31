package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/goplus/llar/mod/module"
	"github.com/goplus/llar/x/build"
	"github.com/goplus/llar/x/modules"
)

func mod(path, version string, deps ...*modules.Module) *modules.Module {
	return &modules.Module{
		Path:    path,
		Version: version,
		Deps:    deps,
	}
}

func seedGraph(t *testing.T, dir string, mods ...*modules.Module) {
	t.Helper()
	for _, m := range mods {
		var deps []module.Version
		for _, dep := range m.Deps {
			deps = append(deps, module.Version{Path: dep.Path, Version: dep.Version})
		}
		prepopulateArtifact(t, dir, m.Path, m.Version, computeMatrixStr(), m.Path, deps...)
	}
}

func cachedBuildOptions(t *testing.T, mods ...*modules.Module) *build.Options {
	t.Helper()
	dir := t.TempDir()
	seedGraph(t, dir, mods...)
	return &build.Options{TargetMatrix: computeMatrix(), WorkspaceDir: dir}
}

func TestBuildLocksFormulaDirectory(t *testing.T) {
	source := &formulaSource{dir: t.TempDir()}
	root := mod("test/liba", "1.0.0")
	opts := cachedBuildOptions(t, root)
	if _, err := buildWithLocks(context.Background(), opts, []*modules.Module{root}, source.lockModule, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(source.dir, "test", "liba", ".lock")); err != nil {
		t.Errorf("build did not lock the configured formula directory: %v", err)
	}
}

type graphLockStore struct {
	held     map[string]bool
	events   []string
	failPath string
	failErr  error
}

func (s *graphLockStore) lockModule(path string) (func(), error) {
	s.events = append(s.events, "lock "+path)
	if path == s.failPath {
		return nil, s.failErr
	}
	if s.held == nil {
		s.held = make(map[string]bool)
	}
	if s.held[path] {
		return nil, fmt.Errorf("module %s is already locked", path)
	}
	s.held[path] = true
	return func() {
		delete(s.held, path)
		s.events = append(s.events, "unlock "+path)
	}, nil
}

type oppositeGraphLocks struct {
	mu           sync.Mutex
	locks        map[string]chan struct{}
	attempts     [2]string
	attempted    chan struct{}
	acquired     int
	bothAcquired chan struct{}
}

func newOppositeGraphLocks() *oppositeGraphLocks {
	return &oppositeGraphLocks{
		locks:        make(map[string]chan struct{}),
		attempted:    make(chan struct{}),
		bothAcquired: make(chan struct{}),
	}
}

func (l *oppositeGraphLocks) lock(path string) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	lock := l.locks[path]
	if lock == nil {
		lock = make(chan struct{}, 1)
		lock <- struct{}{}
		l.locks[path] = lock
	}
	return lock
}

func (l *oppositeGraphLocks) recordAttempt(id int, path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[id] = path
	if l.attempts[0] != "" && l.attempts[1] != "" {
		close(l.attempted)
	}
}

func (l *oppositeGraphLocks) attemptsDiffer() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts[0] != l.attempts[1]
}

func (l *oppositeGraphLocks) recordAcquired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.acquired++
	if l.acquired == 2 {
		close(l.bothAcquired)
	}
}

type oppositeGraphStore struct {
	id    int
	locks *oppositeGraphLocks
	seen  bool
}

func (s *oppositeGraphStore) lockModule(path string) (func(), error) {
	firstShared := !s.seen && (path == "test/x" || path == "test/y")
	if firstShared {
		s.seen = true
		s.locks.recordAttempt(s.id, path)
		<-s.locks.attempted
	}

	lock := s.locks.lock(path)
	<-lock
	if firstShared && s.locks.attemptsDiffer() {
		s.locks.recordAcquired()
		<-s.locks.bothAcquired
	}
	return func() { lock <- struct{}{} }, nil
}

func TestBuild_LocksEntireDependencyGraph(t *testing.T) {
	depA := mod("a/dep", "1.0.0")
	depZ := mod("z/dep", "1.0.0")
	root := mod("m/root", "1.0.0", depZ, depA)
	mods := []*modules.Module{root, depZ, depA}
	store := &graphLockStore{}
	dir := t.TempDir()
	opts := &build.Options{TargetMatrix: computeMatrix(), WorkspaceDir: dir}

	// Make all three artifacts readable only while every lock is held.
	lock := func(path string) (func(), error) {
		unlock, err := store.lockModule(path)
		if err != nil || len(store.held) != len(mods) {
			return unlock, err
		}
		seedGraph(t, dir, mods...)
		return func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
			unlock()
		}, nil
	}
	results, err := buildWithLocks(context.Background(), opts, mods, lock, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(mods) {
		t.Fatalf("Build returned %d results, want %d", len(results), len(mods))
	}
	for _, result := range results {
		if result.Metadata != result.Module.Path {
			t.Fatalf("missing prebuilt result for %s", result.Module.Path)
		}
	}
	wantEvents := []string{
		"lock a/dep", "lock m/root", "lock z/dep",
		"unlock z/dep", "unlock m/root", "unlock a/dep",
	}
	if !slices.Equal(store.events, wantEvents) {
		t.Fatalf("lock events = %q, want %q", store.events, wantEvents)
	}
	if len(store.held) != 0 {
		t.Fatalf("locks remain held after Build: %v", store.held)
	}
}

func TestBuild_ReleasesGraphLocksAfterLockError(t *testing.T) {
	dep := mod("a/dep", "1.0.0")
	root := mod("m/root", "1.0.0", dep)
	wantErr := errors.New("lock failed")
	store := &graphLockStore{failPath: "m/root", failErr: wantErr}
	// Nil options make any build or restore before all locks succeed observable.
	if results, err := buildWithLocks(context.Background(), nil, []*modules.Module{root, dep}, store.lockModule, false); !errors.Is(err, wantErr) || results != nil {
		t.Fatalf("Build returned %v, %v, want no results and %v", results, err, wantErr)
	}
	wantEvents := []string{"lock a/dep", "lock m/root", "unlock a/dep"}
	if !slices.Equal(store.events, wantEvents) {
		t.Fatalf("lock events = %q, want %q", store.events, wantEvents)
	}
	if len(store.held) != 0 {
		t.Fatalf("locks remain held after failure: %v", store.held)
	}
}

func TestBuild_OppositeGraphOrdersDoNotDeadlock(t *testing.T) {
	x1 := mod("test/x", "1.0.0")
	y1 := mod("test/y", "1.0.0")
	x1.Deps = []*modules.Module{y1}
	root1 := mod("test/root1", "1.0.0", x1, y1)

	x2 := mod("test/x", "1.0.0")
	y2 := mod("test/y", "1.0.0")
	y2.Deps = []*modules.Module{x2}
	root2 := mod("test/root2", "1.0.0", y2, x2)

	locks := newOppositeGraphLocks()
	store1 := &oppositeGraphStore{id: 0, locks: locks}
	store2 := &oppositeGraphStore{id: 1, locks: locks}
	opts1 := cachedBuildOptions(t, root1, x1, y1)
	opts2 := cachedBuildOptions(t, root2, y2, x2)

	start := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		<-start
		_, err := buildWithLocks(context.Background(), opts1, []*modules.Module{root1, x1, y1}, store1.lockModule, false)
		done <- err
	}()
	go func() {
		<-start
		_, err := buildWithLocks(context.Background(), opts2, []*modules.Module{root2, y2, x2}, store2.lockModule, false)
		done <- err
	}()
	close(start)

	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Build deadlocked while acquiring opposite graph orders")
		}
	}
}
