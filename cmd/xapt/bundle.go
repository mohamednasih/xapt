package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// The dpkg manifest defines which files to copy. Limit the shared application
// tree to program and data directories, excluding configuration and live state.
func appPayloadPath(name string) bool {
	top, _, _ := strings.Cut(name, "/")
	switch top {
	case "usr", "opt", "bin", "sbin", "lib", "lib32", "lib64", "libx32":
		return filepath.Clean(name) == name
	}
	return false
}

// A package with no public command can still supply another package's runtime.
func (p *publisher) stagePackageFiles(paths []string) error {
	for _, path := range paths {
		name, ok := strings.CutPrefix(path, "/")
		if !ok || !appPayloadPath(name) {
			continue
		}
		if err := p.stageAppEntry(name); err != nil {
			return fmt.Errorf("stage %s: %w", path, err)
		}
	}
	return nil
}

// Include the resolved entry even if dpkg only lists its public symlink.
func (p *publisher) linkAppProgram(rel, link string) error {
	if err := p.stageAppEntry(rel); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return err
	}
	target, err := filepath.Rel(filepath.Dir(link), filepath.Join(p.apps.Name(), rel))
	if err != nil {
		return err
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	info, err := os.Stat(link)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("published launcher target is not executable: /%s", rel)
	}
	return nil
}

func (p *publisher) stageAppEntry(name string) error {
	info, err := p.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil // dpkg can list optional files removed after installation.
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return p.apps.MkdirAll(name, 0755)
	}
	if _, err := p.apps.Lstat(name); err == nil {
		return nil // Another public command may share the same payload.
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(name)
	if err := p.apps.MkdirAll(parent, 0755); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// Resolve inside the installer, where absolute links and intermediate
		// directory links have the package's original meaning.
		resolved, err := inRoot("readlink", "-m", "--", "/"+name)
		if err != nil {
			return err
		}
		target := strings.TrimPrefix(resolved, "/")
		if !appPayloadPath(target) {
			return nil
		}
		link, err := filepath.Rel(parent, target)
		if err != nil {
			return err
		}
		return p.apps.Symlink(link, name)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	src, err := p.root.Open(name)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := p.apps.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	// Private runtimes can contain tens of thousands of small modules.
	// Copy these directly, reserving external reflink probes for large files.
	if info.Size() < 128*1024 {
		_, err = io.Copy(dst, src)
	} else {
		err = copyAppFile(src, dst, p.layers, name)
	}
	if err == nil {
		err = dst.Chmod(info.Mode().Perm())
	}
	if err == nil {
		// Packaged Python bytecode validates the source file's timestamp.
		err = p.apps.Chtimes(name, info.ModTime(), info.ModTime())
	}
	return errors.Join(err, dst.Close())
}

// The overlay and the publication are distinct mounts. Reflink a backing file
// when possible, checking its cloned contents against the merged view. This
// keeps old generations independent when dpkg replaces or edits a large file.
func copyAppFile(src, dst *os.File, layers []*os.Root, name string) error {
	for _, layer := range layers {
		backing, err := layer.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		info, err := backing.Stat()
		if err == nil && info.Mode().IsRegular() {
			clone := exec.Command("cp", "--reflink=always", "--", "/proc/self/fd/3", "/proc/self/fd/4")
			clone.ExtraFiles = []*os.File{backing, dst}
			err = clone.Run()
			backing.Close()
			if err == nil {
				equal := exec.Command("cmp", "-s", "/proc/self/fd/3", "/proc/self/fd/4")
				equal.ExtraFiles = []*os.File{src, dst}
				if equal.Run() == nil {
					return nil
				}
			}
		} else {
			backing.Close()
		}
	}
	if err := dst.Truncate(0); err != nil {
		return err
	}
	_, err := io.Copy(dst, src)
	return err
}
