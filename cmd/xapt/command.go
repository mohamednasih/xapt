//go:build linux

package main

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Keep filesystem identities so uninstall can distinguish an object we created
// from an unrelated replacement at the same path.
type ownedPath struct {
	Path     string
	Dev, Ino uint64
}

func identity(path string, fi os.FileInfo) ownedPath {
	st := fi.Sys().(*syscall.Stat_t)
	return ownedPath{path, uint64(st.Dev), st.Ino}
}

func makeDirs(path string, perm os.FileMode, created *[]ownedPath) error {
	if fi, err := os.Stat(path); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := makeDirs(filepath.Dir(path), perm, created); err != nil {
		return err
	}
	if err := os.Mkdir(path, perm); err != nil {
		if errors.Is(err, os.ErrExist) {
			fi, statErr := os.Stat(path)
			if statErr == nil && fi.IsDir() {
				return nil
			}
		}
		return err
	}
	fi, err := os.Lstat(path)
	if err == nil {
		*created = append(*created, identity(path, fi))
	}
	return err
}

func removeEmptyDirs(created []ownedPath) error {
	for _, dir := range slices.Backward(created) {
		fi, err := os.Lstat(dir.Path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.IsDir() && identity(dir.Path, fi) == dir {
			err = syscall.Rmdir(dir.Path)
			if err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// Prefer the user's conventional bin directories over toolchain-specific PATH entries.
func commandDirectory(home, path, state string, created *[]ownedPath) (string, error) {
	local := filepath.Join(home, ".local", "bin")
	entries := filepath.SplitList(path)
	for i, dir := range entries {
		if filepath.IsAbs(dir) {
			entries[i] = filepath.Clean(dir)
		}
	}
	for _, dir := range []string{local, filepath.Join(home, "bin")} {
		if slices.Contains(entries, dir) {
			if err := makeDirs(dir, 0755, created); err == nil && writableUserDir(dir) {
				return dir, nil
			}
		}
	}
	for _, dir := range entries {
		// Published package generations can disappear after another install.
		if strings.HasPrefix(dir, home+string(os.PathSeparator)) &&
			dir != state && !strings.HasPrefix(dir, state+string(os.PathSeparator)) && writableUserDir(dir) {
			return dir, nil
		}
	}
	if err := makeDirs(local, 0755, created); err != nil {
		return "", err
	}
	if !writableUserDir(local) {
		return "", fmt.Errorf("cannot install xapt in %s: a writable user-owned directory is required", local)
	}
	return local, nil
}

func writableUserDir(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir() &&
		info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) &&
		syscall.Access(dir, 2|1) == nil // write and directory search permission
}

func installCommand(exe, state string, created *[]ownedPath) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir, err := commandDirectory(home, os.Getenv("PATH"), state, created)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, "xapt")
	if err := copyCommand(exe, dest); err != nil {
		return "", err
	}
	fmt.Fprintln(os.Stderr, "Installed xapt at", dest)
	found, err := exec.LookPath("xapt")
	want, statErr := os.Stat(dest)
	if err == nil && statErr == nil {
		if actual, err := os.Stat(found); err == nil && os.SameFile(want, actual) {
			return dest, nil
		}
	}
	// The child process cannot change PATH in the caller's shell.
	fmt.Fprintf(os.Stderr, "To use this copy in your shell, run\n  export PATH='%s'${PATH:+\":$PATH\"}\n", strings.ReplaceAll(dir, "'", "'\\''"))
	return dest, nil
}

func copyCommand(exe, dest string) error {
	src, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer src.Close()
	sourceInfo, err := src.Stat()
	if err != nil {
		return err
	}
	existing, err := os.Lstat(dest)
	switch {
	case err == nil:
		if target, err := os.Stat(dest); err == nil && os.SameFile(sourceInfo, target) {
			return nil
		}
		if !existing.Mode().IsRegular() {
			return fmt.Errorf("command path already in use: %s", dest)
		}
		info, err := buildinfo.ReadFile(dest)
		if err != nil || info.Path != "xapt/cmd/xapt" {
			return fmt.Errorf("command path already in use: %s", dest)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".xapt-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, src)
	if err == nil {
		err = tmp.Chmod(0755)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if existing == nil {
		// An unrelated command created since the check above must survive.
		return os.Link(tmp.Name(), dest)
	}
	return os.Rename(tmp.Name(), dest)
}
