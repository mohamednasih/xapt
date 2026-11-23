package main

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func installed(status []byte) map[string]string {
	packages := make(map[string]string)
	for _, record := range strings.Split(string(status), "\n\n") {
		fields := make(map[string]string)
		for _, line := range strings.Split(record, "\n") {
			k, v, ok := strings.Cut(line, ": ")
			if ok {
				fields[k] = v
			}
		}
		state := strings.Fields(fields["Status"])
		if len(state) == 3 && state[1] == "ok" && state[2] == "installed" && fields["Package"] != "" {
			packages[fields["Package"]+":"+fields["Architecture"]] = fields["Version"]
		}
	}
	return packages
}

func inRoot(args ...string) (string, error) {
	cmd := exec.Command("setpriv", append([]string{"--bounding-set=-sys_admin", "chroot", "/target"}, args...)...)
	out, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok {
		return "", fmt.Errorf("%s: %s: %w", args[0], strings.TrimSpace(string(e.Stderr)), err)
	}
	return strings.TrimSpace(string(out)), err
}

func canonical(root *os.Root, guestPath string) (string, error) {
	path, err := inRoot("readlink", "-m", "--", guestPath)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("expected absolute guest path: %q", path)
	}
	rel := strings.TrimPrefix(path, "/")
	if _, err := root.Stat(rel); err != nil {
		return "", err
	}
	return rel, nil
}

func copyFile(input *os.File, dest string, mode os.FileMode) error {
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, input)
	return errors.Join(err, out.Close())
}

type publisher struct {
	root      *os.Root
	apps      *os.Root
	layers    []*os.Root
	libraries map[string]string // guest path to a staged copy in this generation
}

func (p *publisher) stageLibrary(path, dest string) error {
	if staged, ok := p.libraries[path]; ok {
		return os.Link(staged, dest)
	}
	src, err := canonical(p.root, path)
	if err != nil {
		return err
	}
	f, err := p.root.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := copyFile(f, dest, 0755); err != nil {
		return err
	}
	p.libraries[path] = dest
	return nil
}

type library struct{ name, path string }

func libraries(list string) ([]library, error) {
	var libs []library
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, rest, matched := strings.Cut(line, " => ")
		if !matched {
			if strings.HasPrefix(line, "linux-vdso") || strings.HasPrefix(line, "linux-gate") {
				continue
			}
			rest = line
			name = ""
		}
		path, _, ok := strings.Cut(rest, " (0x")
		if !ok || !filepath.IsAbs(path) {
			return nil, fmt.Errorf("unresolved library: %s", line)
		}
		if name == "" {
			name = filepath.Base(path)
		} else if filepath.IsAbs(name) {
			// glibc may report the interpreter as "/lib64/ld-... => /path/to/loader".
			name = filepath.Base(name)
		}
		if filepath.Base(name) != name || name == "." || name == ".." {
			return nil, fmt.Errorf("invalid library name %q", name)
		}
		libs = append(libs, library{name, path})
	}
	return libs, nil
}

// A script and its interpreter are staged together. For /usr/bin/env, give
// env the packaged utility on PATH and let env parse its own -S arguments.
type shebang struct{ Interpreter, Argument string }

func (p *publisher) stageScript(f *os.File, dir string, depth int) (bool, error) {
	var header [256]byte
	n, err := f.ReadAt(header[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	line, _, _ := strings.Cut(string(header[:n]), "\n")
	body, script := strings.CutPrefix(line, "#!")
	if !script || depth >= 4 {
		return false, nil
	}
	body = strings.Trim(body, " \t")
	interpreter, argument := body, ""
	if end := strings.IndexAny(body, " \t"); end >= 0 {
		interpreter = body[:end]
		argument = strings.TrimLeft(body[end:], " \t")
	}
	if !filepath.IsAbs(interpreter) {
		return false, nil
	}
	rel, err := canonical(p.root, interpreter)
	if err != nil {
		return false, nil
	}
	if ok, err := p.stageTool(interpreter, rel, filepath.Join(dir, "interpreter"), depth+1, nil); err != nil || !ok {
		return false, err
	}
	if interpreter == "/usr/bin/env" {
		utility := argument
		if split, ok := strings.CutPrefix(argument, "-S "); ok {
			fields := strings.Fields(split)
			if len(fields) > 0 {
				utility = fields[0]
			}
		}
		if utility != "" && filepath.IsLocal(utility) && filepath.Base(utility) == utility {
			target, err := inRoot("sh", "-c", `command -v -- "$1"`, "xapt", utility)
			if err == nil && filepath.IsAbs(target) {
				rel, err := canonical(p.root, target)
				if err != nil {
					return false, err
				}
				envDir := filepath.Join(dir, "env")
				ok, err := p.stageTool(target, rel, filepath.Join(envDir, "tools", utility), depth+1, nil)
				if err != nil || !ok {
					return false, err
				}
				if err := os.MkdirAll(filepath.Join(envDir, "bin"), 0755); err != nil {
					return false, err
				}
				if err := linkRunner(filepath.Join(envDir, "bin", utility)); err != nil {
					return false, err
				}
			}
		}
	}
	data, err := json.Marshal(shebang{interpreter, argument})
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "shebang.json"), data, 0644); err != nil {
		return false, err
	}
	return true, copyFile(f, filepath.Join(dir, "program"), 0755)
}

func (p *publisher) stageTool(path, rel, dir string, depth int, paths []string) (bool, error) {
	f, err := p.root.Open(rel)
	if err != nil {
		return false, err
	}
	defer f.Close()
	obj, err := elf.NewFile(f)
	if err != nil {
		ok, err := p.stageScript(f, dir, depth)
		if ok && err == nil && paths != nil && appPayloadPath(rel) {
			err = p.linkAppProgram(rel, filepath.Join(dir, "program"))
		}
		return ok, err
	}
	// Electron uses /proc/self/exe to locate its resources and to start child
	// processes. Invoking ld.so as the executable gives it the loader's path.
	if appPayloadPath(rel) && slices.Contains(paths, "/"+filepath.Dir(rel)+"/resources/app.asar") {
		return true, p.linkAppProgram(rel, filepath.Join(dir, "native-app"))
	}
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0755); err != nil {
		return false, err
	}
	program := filepath.Join(dir, "program")
	if paths != nil && appPayloadPath(rel) {
		if err := p.stageAppEntry(rel); err != nil {
			return false, err
		}
		// A native executable also appears in the package tree. Both names
		// can share its inode within this generation.
		err = os.Link(filepath.Join(p.apps.Name(), rel), program)
	} else {
		err = copyFile(f, program, 0755)
	}
	if err != nil {
		return false, err
	}
	for _, segment := range obj.Progs {
		if segment.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(segment.Open(), 4097))
		if err != nil {
			return false, err
		}
		loader := strings.TrimSuffix(string(data), "\x00")
		if !filepath.IsAbs(loader) || len(data) > 4096 {
			return false, fmt.Errorf("invalid ELF interpreter for %s", path)
		}
		if err := p.stageLibrary(loader, filepath.Join(dir, "loader")); err != nil {
			return false, err
		}
		list, err := inRoot(loader, "--list", path)
		if err != nil {
			return false, err
		}
		libs, err := libraries(list)
		if err != nil {
			return false, err
		}
		for _, lib := range libs {
			dest := filepath.Join(dir, "lib", lib.name)
			if err := p.stageLibrary(lib.path, dest); err != nil {
				return false, err
			}
		}
		if err := verifyLibraries(dir, io.Discard); err != nil {
			return false, err
		}
		break
	}
	return true, nil
}

func loaderArgs(dir string) []string {
	return []string{filepath.Join(dir, "loader"), "--inhibit-cache", "--library-path", filepath.Join(dir, "lib")}
}

func verifyLibraries(dir string, listing io.Writer) error {
	args := append(loaderArgs(dir), "--list", filepath.Join(dir, "program"))
	cmd := exec.Command(args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("verify %s: %s: %w", dir, out, err)
	}
	libs, err := libraries(string(out))
	if err != nil {
		return err
	}
	for _, lib := range libs {
		if !strings.HasPrefix(filepath.Clean(lib.path), dir+"/") {
			return fmt.Errorf("outside runtime for %s: %s", dir, lib.path)
		}
	}
	_, err = listing.Write(out)
	return err
}

func interpreterCommand(dir string, argv []string) (string, []string, error) {
	for depth := 0; depth <= 4; depth++ {
		data, err := os.ReadFile(filepath.Join(dir, "shebang.json"))
		if errors.Is(err, os.ErrNotExist) {
			return dir, argv, nil
		}
		if err != nil {
			return "", nil, err
		}
		var header shebang
		if err := json.Unmarshal(data, &header); err != nil {
			return "", nil, err
		}
		args := []string{header.Interpreter}
		if header.Argument != "" {
			args = append(args, header.Argument)
		}
		script, err := filepath.EvalSymlinks(filepath.Join(dir, "program"))
		if err != nil {
			return "", nil, err
		}
		args = append(args, script)
		argv = append(args, argv[1:]...)
		if header.Interpreter == "/usr/bin/env" {
			bin := filepath.Join(dir, "env", "bin")
			if err := os.Setenv("PATH", bin+":"+os.Getenv("PATH")); err != nil {
				return "", nil, err
			}
		}
		dir = filepath.Join(dir, "interpreter")
	}
	return "", nil, errors.New("recursive script interpreter")
}

func hasLoader(dir string) (bool, error) {
	if _, err := os.Stat(filepath.Join(dir, "loader")); !errors.Is(err, os.ErrNotExist) {
		return err == nil, err
	}
	program, err := elf.Open(filepath.Join(dir, "program"))
	if err != nil {
		return false, err
	}
	defer program.Close()
	for _, segment := range program.Progs {
		if segment.Type == elf.PT_INTERP {
			return false, fmt.Errorf("missing ELF loader for %s", dir)
		}
	}
	return false, nil
}

func launch(dir string, argv []string) error {
	if app, err := filepath.EvalSymlinks(filepath.Join(dir, "native-app")); err == nil {
		return syscall.Exec(app, argv, os.Environ())
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, argv, err := interpreterCommand(dir, argv)
	if err != nil {
		return err
	}
	program := filepath.Join(dir, "program")
	dynamic, err := hasLoader(dir)
	if err != nil {
		return err
	}
	if !dynamic {
		return syscall.Exec(program, argv, os.Environ())
	}
	if err := verifyLibraries(dir, io.Discard); err != nil {
		return err
	}
	args := append(loaderArgs(dir), "--argv0", argv[0], program)
	return syscall.Exec(args[0], append(args, argv[1:]...), os.Environ())
}

func linkRunner(dest string) error {
	const runner = "/out/runner"
	if _, err := os.Stat(runner); errors.Is(err, os.ErrNotExist) {
		f, err := os.Open("/xapt-runner")
		if err != nil {
			return err
		}
		defer f.Close()
		if err := copyFile(f, runner, 0755); err != nil {
			return err
		}
	}
	return os.Link(runner, dest)
}

var commandDirs = []string{"/usr/bin", "/usr/sbin", "/usr/games", "/bin", "/sbin"}

// A postinst can create a public symlink (often through /etc/alternatives)
// that dpkg-query -L omits. Resolve links in the guest, then match their
// targets against the selected packages' ownership lists.
func publicCommandLinks(root *os.Root) (map[string][]string, error) {
	byTarget := make(map[string][]string)
	var links []string
	for _, dir := range commandDirs {
		entries, err := fs.ReadDir(root.FS(), strings.TrimPrefix(dir, "/"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				links = append(links, filepath.Join(dir, entry.Name()))
			}
		}
	}
	for batch := range slices.Chunk(links, 256) {
		output, err := inRoot(append([]string{"readlink", "-mz", "--"}, batch...)...)
		if err != nil {
			return nil, err
		}
		targets := strings.Split(strings.TrimSuffix(output, "\x00"), "\x00")
		if len(targets) != len(batch) {
			return nil, errors.New("could not resolve public command links")
		}
		for i, target := range targets {
			byTarget[target] = append(byTarget[target], batch[i])
		}
	}
	return byTarget, nil
}

// The package owns the target of a post-install alternative, while dpkg's
// file list may omit the command name that the user types.
func packageCommands(paths []string, linksByTarget map[string][]string) []string {
	var commands []string
	for _, path := range paths {
		if slices.Contains(commandDirs, filepath.Dir(path)) {
			commands = append(commands, path)
		}
		commands = append(commands, linksByTarget[path]...)
	}
	return commands
}

func publish() error {
	base, err := os.ReadFile("/baseline/var/lib/dpkg/status")
	if err != nil {
		return err
	}
	current, err := os.ReadFile("/target/var/lib/dpkg/status")
	if err != nil {
		return err
	}
	baseline := installed(base)
	// A metapackage can own no commands itself. Its dependencies are part
	// of the installed filesystem and stay published until dpkg removes them.
	var packages []string
	for name, version := range installed(current) {
		if baseline[name] != version {
			packages = append(packages, name)
		}
	}
	slices.Sort(packages)
	root, err := os.OpenRoot("/target")
	if err != nil {
		return err
	}
	defer root.Close()
	if err := os.MkdirAll("/out/bin", 0755); err != nil {
		return err
	}
	links, err := publicCommandLinks(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll("/out/apps", 0755); err != nil {
		return err
	}
	apps, err := os.OpenRoot("/out/apps")
	if err != nil {
		return err
	}
	defer apps.Close()
	p := publisher{root: root, apps: apps, libraries: make(map[string]string)}
	for _, path := range []string{"/xapt-upper", "/baseline"} {
		layer, err := os.OpenRoot(path)
		if err == nil {
			defer layer.Close()
			p.layers = append(p.layers, layer)
		}
	}
	for _, pkg := range packages {
		listing, err := inRoot("dpkg-query", "-L", pkg)
		if err != nil {
			return err
		}
		paths := strings.Split(listing, "\n")
		if err := p.stagePackageFiles(paths); err != nil {
			return fmt.Errorf("publish files from %s: %w", pkg, err)
		}
		for _, path := range packageCommands(paths, links) {
			name := filepath.Base(path)
			if name == "xapt" {
				continue
			}
			rel, err := canonical(root, path)
			if errors.Is(err, os.ErrNotExist) {
				continue // A dpkg path exclusion or an inactive link can leave a listed path absent.
			}
			if err != nil {
				return err
			}
			info, err := root.Stat(rel)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
				continue
			}
			active := filepath.Join("/out/bin", name)
			if _, err := os.Stat(active); err == nil {
				continue
			}
			dir := filepath.Join("/out/tools", name)
			ok, err := p.stageTool(path, rel, dir, 0, paths)
			if err != nil {
				return fmt.Errorf("publish %s from %s: %w", path, pkg, err)
			}
			if ok {
				if err := linkRunner(active); err != nil {
					return err
				}
			} else {
				fmt.Fprintln(os.Stderr, "xapt: launcher unavailable for", path)
				// A partial interpreter chain may have provided the first
				// copy of a library. Its directory is about to disappear.
				for lib, staged := range p.libraries {
					if strings.HasPrefix(staged, dir+"/") {
						delete(p.libraries, lib)
					}
				}
				if err := os.RemoveAll(dir); err != nil {
					return err
				}
			}
		}
	}
	hash := sha256.New()
	err = filepath.WalkDir("/out", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%q %o\n", path, info.Mode())
		if d.IsDir() {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(hash, "%q\n", target)
			return nil
		}
		fmt.Fprintln(hash, info.Size())
		// Each bin entry is a hard link to the copy hashed at /out/runner.
		if filepath.Dir(path) == "/out/bin" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(hash, f)
		return err
	})
	if err != nil {
		return err
	}
	return os.WriteFile("/out/generation", []byte(fmt.Sprintf("%x", hash.Sum(nil))), 0644)
}
