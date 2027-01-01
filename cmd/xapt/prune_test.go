package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPruneKeepsCurrentAndMappedLegacyFiles(t *testing.T) {
	state := filepath.Join(t.TempDir(), "xapt-data")
	if err := put(state, "state.json", []byte(`{"Format":1,"ID":"00112233445566778899aabbccddeeff","Image":"local"}`), 0600); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(state, "published")
	generation := func(char string) string {
		t.Helper()
		digest := strings.Repeat(char, 64)
		dir := filepath.Join(pub, "gen-"+digest)
		if err := put(dir, "generation", []byte(digest), 0644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	active, unused, busy, invalid := generation("1"), generation("2"), generation("3"), generation("4")
	if err := os.WriteFile(filepath.Join(invalid, "generation"), []byte("unrelated"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := put(unused, "tools/runner", []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(unused, "tools/runner"), filepath.Join(unused, "another-runner")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(unused, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pub, "gen-"+strings.Repeat("a", 64))); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(pub, "current")
	if err := os.Symlink(filepath.Base(active), current); err != nil {
		t.Fatal(err)
	}

	// Keep a mapping with no remaining file descriptor, like a loaded library
	// in a command that predates generation pinning.
	if err := put(busy, "lib", []byte("mapped"), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(busy, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	mem, err := syscall.Mmap(int(f.Fd()), 0, 6, syscall.PROT_READ, syscall.MAP_PRIVATE)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if mem != nil {
			syscall.Munmap(mem)
		}
	}()
	// Check procfs detection even on filesystems where a lease alone suffices.
	refs, err := referencedGenerations(pub)
	if err != nil {
		t.Fatal(err)
	}
	if !refs[filepath.Base(busy)] {
		t.Fatal("mapped library missing from process references")
	}
	if err := prune(state, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unused); err != nil {
		t.Fatal("dry run removed a generation", err)
	}

	// A missing active link or a competing install must abort before removal.
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if err := prune(state, false); err == nil {
		t.Fatal("pruned with no current link")
	}
	if err := os.Symlink(filepath.Base(active), current); err != nil {
		t.Fatal(err)
	}
	lock, err := lockDir(state)
	if err != nil {
		t.Fatal(err)
	}
	err = prune(state, false)
	lock.Close()
	if err == nil {
		t.Fatal("pruned during publication")
	}
	if _, err := os.Stat(unused); err != nil {
		t.Fatal(err)
	}

	// Simulate a previous prune interrupted after the rename.
	retired := generation("5")
	trash := filepath.Join(pub, ".pruning-"+filepath.Base(retired))
	if err := os.Rename(retired, trash); err != nil {
		t.Fatal(err)
	}
	if err := prune(state, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{unused, trash} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be gone: %v", path, err)
		}
	}
	for _, path := range []string{active, current, busy, invalid, outside, filepath.Join(pub, "gen-"+strings.Repeat("a", 64))} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Munmap(mem); err != nil {
		t.Fatal(err)
	}
	mem = nil
	if err := prune(state, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(busy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unmapped generation still present: %v", err)
	}
}
