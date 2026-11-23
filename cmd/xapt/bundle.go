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

// A command in /usr/bin can be a link to a vendor's wrapper under /opt.
// Such wrappers use their real filename to locate sibling programs and data.
func stageAppScript(root *os.Root, rel, tool string, listing []string) error {
	parts := strings.SplitN(rel, "/", 3)
	if len(parts) != 3 || parts[0] != "opt" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(tool, "shebang.json")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	const apps = "/out/apps"
	if err := os.MkdirAll(apps, 0755); err != nil {
		return err
	}
	out, err := os.OpenRoot(apps)
	if err != nil {
		return err
	}
	defer out.Close()
	var layers []*os.Root
	for _, path := range []string{"/xapt-upper", "/baseline"} {
		layer, err := os.OpenRoot(path)
		if err == nil {
			defer layer.Close()
			layers = append(layers, layer)
		}
	}
	prefix := "opt/" + parts[1] + "/"
	// Include the resolved entry even if dpkg only lists its public symlink.
	if err := stageAppEntry(root, out, layers, rel, prefix); err != nil {
		return err
	}
	for _, path := range listing {
		name, ok := strings.CutPrefix(path, "/")
		if !ok || !strings.HasPrefix(name, prefix) || filepath.Clean(name) != name {
			continue
		}
		if err := stageAppEntry(root, out, layers, name, prefix); err != nil {
			return fmt.Errorf("publish %s: %w", path, err)
		}
	}
	target, err := filepath.Rel(tool, filepath.Join(apps, rel))
	if err != nil {
		return err
	}
	program := filepath.Join(tool, "program")
	if err := os.Remove(program); err != nil {
		return err
	}
	return os.Symlink(target, program)
}

func stageAppEntry(root, out *os.Root, layers []*os.Root, name, prefix string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil // dpkg can list optional files removed after installation.
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return out.MkdirAll(name, 0755)
	}
	if _, err := out.Lstat(name); err == nil {
		return nil // Another public command may share the same payload.
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(name)
	if err := out.MkdirAll(parent, 0755); err != nil {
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
		if target != strings.TrimSuffix(prefix, "/") && !strings.HasPrefix(target, prefix) {
			return nil // External targets do not belong to this application tree.
		}
		link, err := filepath.Rel(parent, target)
		if err != nil {
			return err
		}
		return out.Symlink(link, name)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	src, err := root.Open(name)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := out.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	err = copyAppFile(src, dst, layers, name)
	if err == nil {
		err = dst.Chmod(info.Mode().Perm())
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
