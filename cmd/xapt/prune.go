package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func isGenerationName(name string) bool {
	digest, ok := strings.CutPrefix(name, "gen-")
	return ok && len(digest) == 2*sha256.Size && strings.Trim(digest, "0123456789abcdef") == ""
}

// Keep a reference across exec, including when a script invokes a host helper.
// Nested interpreter launchers also belong to the surrounding generation.
func launcherGeneration(exe string) string {
	for dir := filepath.Dir(exe); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
		if isGenerationName(filepath.Base(dir)) && filepath.Base(filepath.Dir(dir)) == "published" {
			return dir
		}
	}
	return ""
}

func pinGeneration(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "generation"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	// Repeated execs of published commands must not accumulate descriptors.
	// If the parent already passed this marker, keep our new fd close-on-exec.
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		n, err := strconv.Atoi(fd.Name())
		if err != nil || uintptr(n) == f.Fd() {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err != nil || target != f.Name() {
			continue
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(n), syscall.F_GETFD, 0)
		if errno == 0 && flags&syscall.FD_CLOEXEC == 0 {
			return f, nil
		}
	}
	// Go opens files with FD_CLOEXEC. This read-only marker is deliberately
	// inherited by the published command and its descendants.
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, 0)
	if errno != 0 {
		f.Close()
		return nil, errno
	}
	return f, nil
}

func generationMarker(dir, name string) error {
	f, err := os.OpenFile(filepath.Join(dir, "generation"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() != 2*sha256.Size {
		return errors.New("invalid generation marker")
	}
	data, err := io.ReadAll(io.LimitReader(f, 2*sha256.Size+1))
	if err == nil && "gen-"+string(data) != name {
		return errors.New("generation marker does not match directory name")
	}
	return err
}

func checkPruneCandidate(dir, name string, retired bool) error {
	err := generationMarker(dir, name)
	if retired && errors.Is(err, os.ErrNotExist) {
		// A crash after unlinking the marker can leave an empty retired dir.
		if children, listErr := os.ReadDir(dir); listErr == nil && len(children) == 0 {
			return nil
		}
	}
	return err
}

// A Linux write lease succeeds only when the inode has no other open users.
// Hold all leases together so that an active program cannot move between two
// files while they are being checked. Some filesystems allow leases on mapped
// files, so referencedGenerations also checks visible mappings.
type generationLeases []*os.File

func (held generationLeases) close() {
	for _, f := range held {
		f.Close()
	}
}

func (held *generationLeases) acquire(dir string) error {
	type inode struct{ dev, ino uint64 }
	seen := make(map[inode]bool)
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected file type at %s", path)
		}
		st := info.Sys().(*syscall.Stat_t)
		id := inode{uint64(st.Dev), st.Ino}
		if seen[id] {
			return nil // Public launchers can be hard links to the same runner.
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETLEASE, syscall.F_WRLCK)
		if errno != 0 {
			f.Close()
			return errno
		}
		*held = append(*held, f)
		seen[id] = true
		return nil
	})
}

func (held generationLeases) check() error {
	for _, f := range held {
		kind, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETLEASE, 0)
		if errno != 0 {
			return errno
		}
		if kind != syscall.F_WRLCK {
			return syscall.EAGAIN // A racing open requested a lease break.
		}
	}
	return nil
}

// Keep the marker until last so an interrupted removal can be recognized and
// finished on the next invocation. The publisher never reuses a retired name.
func finishPrune(path string) error {
	children, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Name() != "generation" {
			if err := os.RemoveAll(filepath.Join(path, child.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(filepath.Join(path, "generation")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(path)
}

func retireGeneration(dir, retired string, dryRun bool) error {
	var held generationLeases
	defer func() { held.close() }()
	if err := held.acquire(dir); err != nil {
		return err
	}
	if err := held.check(); err != nil {
		return err
	}
	if dryRun || dir == retired {
		return nil
	}
	if _, err := os.Lstat(retired); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return errors.New("retired directory already exists")
		}
		return err
	}
	return os.Rename(dir, retired)
}

// Honor working directories, open descriptors and memory mappings visible
// through the user's procfs. Keep the independent lease checks for racing opens.
func referencedGenerations(published string) (map[string]bool, error) {
	root, err := filepath.EvalSymlinks(published)
	if err != nil {
		return nil, err
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	found := make(map[string]bool)
	recordPath := func(target string) {
		if rel, ok := strings.CutPrefix(target, root+"/"); ok {
			name, _, _ := strings.Cut(rel, "/")
			found[name] = true
		}
	}
	// RemoveAll crosses mount boundaries, including bind mounts on the same
	// device. Leave any generation containing a mount point intact.
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(strings.TrimSpace(string(mounts)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return nil, errors.New("invalid proc mount information")
		}
		recordPath(unescape.Replace(fields[4]))
	}
	record := func(link string) {
		if target, err := os.Readlink(link); err == nil {
			recordPath(target)
		}
	}
	for _, proc := range procs {
		if !proc.IsDir() || strings.Trim(proc.Name(), "0123456789") != "" {
			continue
		}
		info, err := proc.Info()
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			continue
		}
		base := filepath.Join("/proc", proc.Name())
		record(filepath.Join(base, "cwd"))
		// A loaded library can outlive its file descriptor. The first slash
		// starts the absolute pathname, which may itself contain spaces.
		if maps, err := os.ReadFile(filepath.Join(base, "maps")); err == nil {
			for line := range bytes.SplitSeq(maps, []byte{'\n'}) {
				if i := bytes.IndexByte(line, '/'); i >= 0 {
					recordPath(string(line[i:]))
				}
			}
		}
		fdDir := filepath.Join(base, "fd")
		fds, _ := os.ReadDir(fdDir)
		for _, fd := range fds {
			record(filepath.Join(fdDir, fd.Name()))
		}
	}
	return found, nil
}

func prune(state string, dryRun bool) error {
	lock, err := lockDir(state)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("No xapt generations to prune.")
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := loadConfig(state); err != nil {
		return err
	}
	published := filepath.Join(state, "published")
	fi, err := os.Lstat(published)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("published is not a directory")
	}
	entries, err := os.ReadDir(published)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Println("No xapt generations to prune.")
		return nil
	}
	current, err := os.Readlink(filepath.Join(published, "current"))
	if err != nil {
		return fmt.Errorf("identify current generation: %w", err)
	}
	if !isGenerationName(current) {
		return errors.New("invalid current generation link")
	}
	active := filepath.Join(published, current)
	if fi, err := os.Lstat(active); err != nil || !fi.IsDir() {
		return errors.New("current generation directory is missing or invalid")
	}
	if err := generationMarker(active, current); err != nil {
		return fmt.Errorf("check current generation: %w", err)
	}
	references, err := referencedGenerations(published)
	if err != nil {
		return fmt.Errorf("check process references: %w", err)
	}

	// A racing open sends SIGIO to a lease holder. F_GETLEASE below reports
	// the affected generation, even if several notifications were coalesced.
	notifications := make(chan os.Signal, 1)
	signal.Notify(notifications, syscall.SIGIO)
	defer signal.Stop(notifications)
	fmt.Println("Keeping current", current)
	const prefix = ".pruning-"
	var removed int
	for _, entry := range entries {
		name, retired := strings.CutPrefix(entry.Name(), prefix)
		if !entry.IsDir() || !isGenerationName(name) || (!retired && name == current) {
			continue
		}
		if references[entry.Name()] {
			fmt.Println("Keeping in-use", entry.Name())
			continue
		}
		path := filepath.Join(published, entry.Name())
		if err := checkPruneCandidate(path, name, retired); err != nil {
			fmt.Fprintf(os.Stderr, "Keeping %s (%v)\n", entry.Name(), err)
			continue
		}
		trash := filepath.Join(published, prefix+name)
		if err := retireGeneration(path, trash, dryRun); err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ETXTBSY) {
				fmt.Println("Keeping in-use", entry.Name())
			} else {
				fmt.Fprintf(os.Stderr, "Keeping %s (%v)\n", entry.Name(), err)
			}
			continue
		}
		if dryRun {
			fmt.Println("Would remove", entry.Name())
		} else {
			if err := finishPrune(trash); err != nil {
				return err
			}
			fmt.Println("Removed", entry.Name())
		}
		removed++
	}
	if dryRun {
		fmt.Printf("Old generations eligible for removal: %d\n", removed)
	} else {
		fmt.Printf("Old generations removed: %d\n", removed)
	}
	return nil
}
