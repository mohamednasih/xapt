package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type config struct {
	Format      int
	ID          string
	Image       string
	BaseDev     uint64
	BaseIno     uint64
	CreatedDirs []ownedPath `json:",omitempty"`
}

func loadConfig(state string) (config, error) {
	var c config
	data, err := os.ReadFile(filepath.Join(state, "state.json"))
	if err != nil {
		return c, fmt.Errorf("read Go setup state: %w (use --setup in a fresh XDG_DATA_HOME)", err)
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	id, err := hex.DecodeString(c.ID)
	if err != nil || len(id) != 16 || c.Format != 1 || c.Image == "" {
		return c, errors.New("invalid xapt state.json")
	}
	return c, nil
}

func readConfig(state string) (config, error) {
	c, err := loadConfig(state)
	if err != nil {
		return c, err
	}
	fi, err := os.Stat(filepath.Join(state, "base"))
	if err != nil {
		return c, err
	}
	stat := fi.Sys().(*syscall.Stat_t)
	if uint64(stat.Dev) != c.BaseDev || stat.Ino != c.BaseIno {
		return c, errors.New("the recorded snapshot directory has been replaced")
	}
	return c, nil
}

func setup(state, snapshot, hostRoot, image string) error {
	parent := filepath.Dir(state)
	var created []ownedPath
	defer func() {
		if err := removeEmptyDirs(created); err != nil {
			fmt.Fprintln(os.Stderr, "xapt: clean up setup directories:", err)
		}
	}()
	if err := makeDirs(parent, 0700, &created); err != nil {
		return err
	}
	lock, err := lockDir(parent)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := os.Lstat(state); err == nil {
		if _, err := readConfig(state); err != nil {
			return err
		}
		if snapshot != "" {
			a, err := os.Stat(snapshot)
			if err != nil {
				return err
			}
			b, err := os.Stat(filepath.Join(state, "base"))
			if err != nil {
				return err
			}
			if !os.SameFile(a, b) {
				return errors.New("setup already has a different snapshot")
			}
		}
		fmt.Fprintln(os.Stderr, "Using existing xapt setup at", state)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	hostRoot, err = filepath.Abs(hostRoot)
	if err != nil {
		return err
	}
	if image == "" {
		image = defaultImage(snapshot, hostRoot)
	}
	if strings.HasPrefix(image, "-") {
		return errors.New("expected a Docker image name or ID")
	}
	if err := checkEngine(); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".xapt-setup-")
	if err != nil {
		return err
	}
	defer discardSetup(stage, image)
	base := filepath.Join(stage, "base")
	if snapshot == "" {
		fmt.Fprintln(os.Stderr, "xapt: preparing a private package filesystem from", image)
		image, err = seedImage(base, image)
		if err != nil {
			return err
		}
	} else {
		base, err = snapshotPath(snapshot, parent)
		if err != nil {
			return err
		}
		if err := os.Symlink(base, filepath.Join(stage, "base")); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	status, err := root.ReadFile("var/lib/dpkg/status")
	if err != nil {
		return fmt.Errorf("read base package records: %w", err)
	}
	if len(installed(status)) == 0 {
		return errors.New("base has no installed packages in dpkg status")
	}
	if fi, err := root.Stat("usr/bin/apt"); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0111 == 0 {
		return errors.New("base lacks an executable usr/bin/apt")
	}
	if err := initUpper(stage, root, hostRoot); err != nil {
		return err
	}
	for _, dir := range []string{"work", "rootfs", "published"} {
		if err := os.Mkdir(filepath.Join(stage, dir), 0755); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr, "xapt: testing the package overlay")
	fi, err := os.Stat(base)
	if err != nil {
		return err
	}
	stat := fi.Sys().(*syscall.Stat_t)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	c := config{Format: 1, ID: hex.EncodeToString(id[:]), Image: image, BaseDev: uint64(stat.Dev), BaseIno: stat.Ino, CreatedDirs: created}
	// Probe before publishing anything. A failed first setup can be retried.
	if err := probe(stage, c); err != nil {
		return fmt.Errorf("rootless overlay probe: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "state.json"), data, 0600); err != nil {
		return err
	}
	if err := os.Rename(stage, state); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Created xapt state at", state)
	fmt.Fprintf(os.Stderr, "Host command directory: %s\n", filepath.Join(state, "published/current/bin"))
	return nil
}

func initUpper(stage string, root *os.Root, hostRoot string) error {
	for _, dir := range []string{
		"upper/usr/share/keyrings",
		"upper/var/lib/apt/lists", "upper/var/cache/apt/archives",
		"upper/etc/apt/sources.list.d", "upper/etc/apt/keyrings", "upper/etc/apt/preferences.d",
		"upper/etc/apt/apt.conf.d", "upper/etc/apt/trusted.gpg.d", "upper/etc/apt/auth.conf.d",
	} {
		if err := os.MkdirAll(filepath.Join(stage, dir), 0755); err != nil {
			return err
		}
	}
	return seedSources(stage, root, hostRoot)
}

// Image extraction can create directories owned by mapped container UIDs.
// Reclaim only our private, unpublished staging directory on a failed setup.
func discardSetup(stage, image string) {
	if err := removeTree(stage, image); err != nil {
		fmt.Fprintf(os.Stderr, "xapt: could not clean up %s: %v\n", stage, err)
	}
}

func removeTree(path, image string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	if err := docker("run", "--rm", "--pull=never", "--network=none", "--read-only",
		"--mount", bind(path, "/cleanup", false), "--entrypoint", "/usr/bin/find", image,
		"/cleanup", "-xdev", "-depth", "-mindepth", "1", "-delete"); err != nil {
		return err
	}
	return os.Remove(path)
}

func snapshotPath(snapshot, parent string) (string, error) {
	base, err := filepath.Abs(snapshot)
	if err != nil {
		return "", err
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	parentReal, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	if base == "/" || parentReal == base || strings.HasPrefix(parentReal, base+"/") {
		return "", errors.New("supply an immutable snapshot separate from the live root and xapt state")
	}
	return base, nil
}
