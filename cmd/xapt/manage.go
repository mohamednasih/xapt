package main

import (
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Record the exact shell blocks and executable installed for this state.
type shellBlock struct {
	Path, Text string
	Created    bool
}

type commandRecord struct {
	ownedPath
	Previous    []ownedPath `json:",omitempty"`
	CreatedDirs []ownedPath `json:",omitempty"`
	Shell       []shellBlock
}

func readCommandRecord(state string) (commandRecord, error) {
	var record commandRecord
	b, err := os.ReadFile(filepath.Join(state, "command.json"))
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &record)
	}
	return record, err
}

func saveRecord(state string, record commandRecord) error {
	b, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(state, ".command-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(state, "command.json"))
}

func shellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}

// The subshell keeps the PATH-building variables out of the user's shell.
// Keep host commands ahead of package launchers, including after switching states.
func writeActivation(state, cliDir string) error {
	script := fmt.Sprintf(`# Source this file in the shell that will run xapt.
PATH=$(
    cli=%s
    packages=%s
    result=$cli
    remaining=${PATH:+$PATH:}
    while [ -n "$remaining" ]; do
        entry=${remaining%%%%:*}
        remaining=${remaining#*:}
        case "$entry" in
            "$cli"|"$packages") continue ;;
        esac
        if [ -n "${XAPT_STATE_DIR-}" ] && [ "$entry" = "$XAPT_STATE_DIR/published/current/bin" ]; then
            continue
        fi
        result="$result:$entry"
    done
    printf '%%s' "$result:$packages"
)
export PATH
export XAPT_STATE_DIR=%s
`, shellQuote(cliDir), shellQuote(filepath.Join(state, "published/current/bin")), shellQuote(state))
	return replaceShellFile(filepath.Join(state, "activate"), script, 0600)
}

func configureCommand(exe, state string, configureShell bool) error {
	lock, err := lockDir(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	record, err := readCommandRecord(state)
	if err != nil {
		return err
	}
	var created []ownedPath
	dest, err := installCommand(exe, state, &created)
	if err != nil {
		return errors.Join(err, removeEmptyDirs(created))
	}
	fi, err := os.Stat(dest)
	if err != nil {
		return err
	}
	if record.Path != "" && record.Path != dest && !slices.Contains(record.Previous, record.ownedPath) {
		record.Previous = append(record.Previous, record.ownedPath)
	}
	record.ownedPath = identity(dest, fi)
	record.CreatedDirs = append(record.CreatedDirs, created...)
	if err := saveRecord(state, record); err != nil {
		return err
	}
	if err := writeActivation(state, filepath.Dir(dest)); err != nil {
		return err
	}
	activation := shellQuote(filepath.Join(state, "activate"))
	fmt.Fprintf(os.Stderr, "To activate xapt in this shell, run\n  . %s\n", activation)
	if !configureShell {
		return nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	configs := []string{filepath.Join(home, ".bashrc")}
	zdot := os.Getenv("ZDOTDIR")
	if zdot == "" {
		zdot = home
	}
	if _, err := exec.LookPath("zsh"); err == nil || filepath.Base(os.Getenv("SHELL")) == "zsh" {
		configs = append(configs, filepath.Join(zdot, ".zshrc"))
	}
	sourceLine := "if [ -r " + activation + " ]; then . " + activation + "; fi"
	fmt.Fprintln(os.Stderr, "In configured Bash and Zsh shells, apt runs xapt and a leading sudo is ignored for every command. Use command sudo to invoke sudo explicitly.")
	for _, path := range configs {
		actual, err := filepath.EvalSymlinks(path)
		if err == nil {
			path = actual
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		data, err := os.ReadFile(path)
		created := errors.Is(err, os.ErrNotExist)
		if err != nil && !created {
			return err
		}
		// Earlier xapt releases appended this exact stanza for the same state.
		// Adopt it as a unit, leaving pre-existing standalone aliases user-owned.
		oldBin := filepath.Join(state, "bin")
		for _, bin := range []string{oldBin, shellQuote(oldBin)} {
			legacy := "export PATH=\"$PATH\":" + bin + "\nalias apt=xapt\nalias sudo=''\n"
			entry := shellBlock{path, legacy, false}
			if strings.Contains("\n"+string(data), "\n"+legacy) && !slices.Contains(record.Shell, entry) {
				record.Shell = append(record.Shell, entry)
				if err := saveRecord(state, record); err != nil {
					return err
				}
			}
		}
		lines := strings.Split(string(data), "\n")
		var add []string
		for _, line := range []string{sourceLine, "alias apt=xapt", "alias sudo=''"} {
			if !slices.Contains(lines, line) {
				add = append(add, line)
			}
		}
		if len(add) == 0 {
			continue
		}
		block := strings.Join(add, "\n") + "\n"
		if len(data) > 0 && data[len(data)-1] != '\n' {
			block = "\n" + block
		}
		entry := shellBlock{path, block, created}
		if !slices.Contains(record.Shell, entry) {
			record.Shell = append(record.Shell, entry)
			if err := saveRecord(state, record); err != nil {
				return err
			}
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		_, err = f.WriteString(block)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

// Preserve edits made around or between the lines xapt originally appended.
func removeShellBlock(data, block string) string {
	body := strings.TrimPrefix(block, "\n")
	if body == "" {
		return data
	}
	if start := strings.Index("\n"+data, "\n"+body); start >= 0 {
		before, after := data[:start], data[start+len(body):]
		if after == "" && block != body {
			before = strings.TrimSuffix(before, "\n")
		}
		return before + after
	}
	lines := strings.SplitAfter(data, "\n")
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		for i, current := range lines {
			if line != "" && strings.TrimSuffix(current, "\n") == line {
				lines = slices.Delete(lines, i, i+1)
				break
			}
		}
	}
	return strings.Join(lines, "")
}

func removeCommand(command ownedPath) error {
	if command.Path == "" {
		return nil
	}
	fi, err := os.Lstat(command.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode().IsRegular() && identity(command.Path, fi) == command {
		info, err := buildinfo.ReadFile(command.Path)
		if err == nil && info.Path == "xapt/cmd/xapt" {
			return os.Remove(command.Path)
		}
	}
	return nil
}

// Keep the user's original startup file intact if writing the edit fails.
func replaceShellFile(path, contents string, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".xapt-shell-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(contents); err == nil {
		err = f.Chmod(perm)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func uninstall(state string) error {
	if _, err := os.Lstat(state); errors.Is(err, os.ErrNotExist) {
		fmt.Println("xapt is already uninstalled.")
		return nil
	}
	parent, err := lockDir(filepath.Dir(state))
	if err != nil {
		return err
	}
	defer parent.Close()
	lock, err := lockDir(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	c, err := readConfig(state)
	if errors.Is(err, os.ErrNotExist) {
		// Allow retry after removing the original base during partial cleanup.
		c, err = loadConfig(state)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Println("xapt is already uninstalled.")
			return nil
		}
	}
	if err != nil {
		return err
	}
	record, err := readCommandRecord(state)
	if err != nil {
		return err
	}
	// Release any overlay left by an interrupted installer before deleting its layers.
	if err := checkEngine(); err != nil {
		return err
	}
	if err := releaseContainers(c.ID); err != nil {
		return err
	}
	volumes, err := exec.Command("docker", "volume", "ls", "-q", "--filter", "label=org.xapt.installation="+c.ID).Output()
	if err != nil {
		return err
	}
	for _, volume := range strings.Fields(string(volumes)) {
		if err := docker("volume", "rm", volume); err != nil {
			return err
		}
	}
	for _, block := range slices.Backward(record.Shell) {
		fi, err := os.Lstat(block.Path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(block.Path)
		if err != nil {
			return err
		}
		updated := removeShellBlock(string(data), block.Text)
		if updated == string(data) {
			continue
		}
		if updated == "" && block.Created {
			err = os.Remove(block.Path)
		} else {
			err = replaceShellFile(block.Path, updated, fi.Mode().Perm())
		}
		if err != nil {
			return err
		}
	}
	names := []string{"published", "upper", "work", "rootfs", "base", "pending", "rebuilding"}
	entries, err := os.ReadDir(state)
	if err != nil {
		return err
	}
	// os.CreateTemp and os.MkdirTemp append decimal digits to these prefixes.
	// A process killed during setup recording or a rebuild can leave one behind.
	for _, entry := range entries {
		for _, prefix := range []string{".command-", ".rebuild-", ".xapt-shell-"} {
			if suffix, ok := strings.CutPrefix(entry.Name(), prefix); ok && suffix != "" && strings.Trim(suffix, "0123456789") == "" {
				names = append(names, entry.Name())
			}
		}
	}
	for _, name := range names {
		path := filepath.Join(state, name)
		if err := removeTree(path, c.Image); err != nil {
			return err
		}
	}
	for _, cmd := range append(record.Previous, record.ownedPath) {
		if err := removeCommand(cmd); err != nil {
			return err
		}
	}
	for _, file := range []string{"activate", "command.json", "state.json"} {
		if err := os.Remove(filepath.Join(state, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(state); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	if err := removeEmptyDirs(append(c.CreatedDirs, record.CreatedDirs...)); err != nil {
		return err
	}
	fmt.Println("Uninstalled xapt. Open a new shell to reload your settings.")
	return nil
}

func rebuild(state, exe string, packages []string) error {
	if len(packages) == 0 {
		return errors.New("usage: xapt --rebuild PACKAGE...")
	}
	for _, pkg := range packages {
		if pkg == "" || strings.HasPrefix(pkg, "-") {
			return errors.New("usage: xapt --rebuild PACKAGE...")
		}
	}
	lock, err := lockDir(state)
	if err != nil {
		return fmt.Errorf("open installation to rebuild: %w", err)
	}
	defer lock.Close()
	if _, err := readConfig(state); err != nil {
		return err
	}
	upper := filepath.Join(state, "upper")
	marker := filepath.Join(state, "rebuilding")
	if _, err := os.Lstat(upper); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return err
		}
		if err := restoreUpper(state); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		return errors.New("the home package layer is available; use xapt install PACKAGE")
	} else if err != nil {
		return err
	}
	if err := lockedTransaction(state, exe, "rebuild", append([]string{"install", "-y", "--"}, packages...)); err != nil {
		return err
	}
	return os.Remove(marker)
}

func restoreUpper(state string) error {
	root, err := os.OpenRoot(filepath.Join(state, "base"))
	if err != nil {
		return err
	}
	defer root.Close()
	stage, err := os.MkdirTemp(state, ".rebuild-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := initUpper(stage, root, "/"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(state, "work"), 0755); err != nil {
		return err
	}
	return os.Rename(filepath.Join(stage, "upper"), filepath.Join(state, "upper"))
}

func showLibraries(state, name string) error {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return errors.New("usage: xapt --libs COMMAND")
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(state, "published/current/tools", name))
	if err != nil {
		return err
	}
	if app, err := filepath.EvalSymlinks(filepath.Join(dir, "native-app")); err == nil {
		cmd := exec.Command("ldd", "--", app)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, _, err = interpreterCommand(dir, []string{name})
	if err != nil {
		return err
	}
	dynamic, err := hasLoader(dir)
	if err != nil {
		return err
	}
	if !dynamic {
		fmt.Println(name, "has no ELF interpreter")
		return nil
	}
	return verifyLibraries(dir, os.Stdout)
}
