//go:build linux

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"unsafe"
)

const usage = `Usage: xapt [APT arguments ...]
       xapt --install [--no-shell-config] [--snapshot DIR] [--host-root DIR] [--image IMAGE]
                               Install xapt for your user (--setup is an alias)
       xapt shell              Open the container shell. Exit to publish host commands.
       xapt --libs COMMAND     Show libraries used by a published command
       xapt --prune [--dry-run] Remove unused older host command generations
       xapt --rebuild PKG...   Reinstall named packages after loss of the home layer
       xapt --uninstall        Remove xapt, its packages and its managed shell settings
       xapt --xapt-help        Show this help

APT runs in the saved package filesystem inside rootless Docker.
Use xapt --help for APT's own help.`

type interrupted syscall.Signal

func (s interrupted) Error() string { return syscall.Signal(s).String() }

func stateDirectory() (string, error) {
	if state := os.Getenv("XAPT_STATE_DIR"); state != "" {
		if !filepath.IsAbs(state) {
			return "", errors.New("XAPT_STATE_DIR must be absolute")
		}
		return filepath.Clean(state), nil
	}
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(dir, ".local", "share")
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("XDG_DATA_HOME must be absolute")
	}
	return filepath.Join(home, "xapt"), nil
}

func main() {
	err := run(os.Args[1:])
	if err == nil {
		return
	}
	if sig, ok := err.(interrupted); ok {
		os.Exit(128 + int(sig))
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
		os.Exit(exit.ExitCode())
	}
	fmt.Fprintln(os.Stderr, "xapt:", err)
	os.Exit(1)
}

func run(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Public commands are hard links to the runner inside their own generation.
	if filepath.Base(filepath.Dir(exe)) == "bin" && filepath.Base(exe) != "xapt" {
		tool := filepath.Join(filepath.Dir(filepath.Dir(exe)), "tools", filepath.Base(exe))
		if gen := launcherGeneration(exe); gen != "" {
			marker, err := pinGeneration(gen)
			if err != nil {
				return fmt.Errorf("open published generation: %w", err)
			}
			defer marker.Close()
			return launch(tool, os.Args)
		}
		if _, err := os.Stat(filepath.Join(tool, "program")); err == nil {
			return launch(tool, os.Args)
		}
	}
	if slices.Equal(args, []string{"--xapt-help"}) {
		fmt.Println(usage)
		return nil
	}
	if slices.Equal(args, []string{"__publish"}) && exe == "/xapt-runner" {
		return publish()
	}
	state, err := stateDirectory()
	if err != nil {
		return err
	}
	if len(args) > 0 {
		switch args[0] {
		case "--prune":
			if len(args) == 1 {
				return prune(state, false)
			}
			if slices.Equal(args[1:], []string{"--dry-run"}) {
				return prune(state, true)
			}
			return errors.New("usage: xapt --prune [--dry-run]")
		case "--install", "--setup":
			flags := flag.NewFlagSet("xapt "+args[0], flag.ContinueOnError)
			noShellConfig := flags.Bool("no-shell-config", false, "create the activation file without editing shell startup files")
			snapshot := flags.String("snapshot", "", "trusted package filesystem snapshot")
			host := flags.String("host-root", "/", "root from which to try importing host repositories")
			image := flags.String("image", "", "base and helper image (auto-detected on first setup)")
			if err := flags.Parse(args[1:]); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					return nil
				}
				return err
			}
			if flags.NArg() != 0 {
				return errors.New(usage)
			}
			if err := setup(state, *snapshot, *host, *image); err != nil {
				return err
			}
			return configureCommand(exe, state, !*noShellConfig)
		case "--libs":
			if len(args) != 2 {
				return errors.New("usage: xapt --libs COMMAND")
			}
			return showLibraries(state, args[1])
		case "--uninstall":
			if len(args) != 1 {
				return errors.New("usage: xapt --uninstall")
			}
			return uninstall(state)
		case "--rebuild":
			return rebuild(state, exe, args[1:])
		}
	}
	if _, err := os.Stat(filepath.Join(state, "state.json")); errors.Is(err, os.ErrNotExist) {
		if err := setup(state, "", "/", ""); err != nil {
			return err
		}
		if err := configureCommand(exe, state, false); err != nil {
			return err
		}
	}
	return transaction(state, exe, args)
}

func lockDir(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("xapt is busy; another operation holds the installation lock")
		}
		return nil, err
	}
	return f, nil
}

func isTerminal(f *os.File) bool {
	var term syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&term)))
	return errno == 0
}
