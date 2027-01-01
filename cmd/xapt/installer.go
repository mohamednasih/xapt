package main

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func checkEngine() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	endpoint := os.Getenv("DOCKER_HOST")
	if endpoint == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		out, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
		if err != nil {
			return fmt.Errorf("read Docker context: %w", err)
		}
		endpoint = strings.TrimSpace(string(out))
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		return fmt.Errorf("the snapshot and home layer require a local Docker socket")
	}
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{json .SecurityOptions}}").Output()
	if err != nil {
		return fmt.Errorf("local rootless Docker engine unavailable: %w", err)
	}
	var opts []string
	if json.Unmarshal(out, &opts) != nil || !slices.Contains(opts, "name=rootless") {
		return errors.New("this overlay backend requires a local rootless Docker engine")
	}
	return nil
}

func bind(source, dest string, readonly bool) string {
	fields := []string{"type=bind", "source=" + source, "target=" + dest}
	if readonly {
		fields = append(fields, "readonly")
	}
	var s strings.Builder
	w := csv.NewWriter(&s)
	_ = w.Write(fields)
	w.Flush()
	return strings.TrimSuffix(s.String(), "\n")
}

func docker(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

const prepareRoot = `
set -eu
mount --rbind /dev /target/dev
mount --rbind /proc /target/proc
mount -t tmpfs tmpfs /target/run
mount -t tmpfs tmpfs /target/tmp
chmod 1777 /target/tmp
resolver=$(chroot /target readlink -m /etc/resolv.conf)
mkdir -p "/target$(dirname "$resolver")"
test -e "/target$resolver" || touch "/target$resolver"
mount --bind /etc/resolv.conf "/target$resolver"
inroot() { setpriv --bounding-set=-sys_admin chroot /target "$@"; }
`

const installerScript = prepareRoot + `
if [ "$0" = probe ]; then
  inroot /usr/bin/apt --version >/dev/null
  exit
fi
if [ -d /xapt-input ]; then
  mkdir -p /target/run/xapt-input
  mount --rbind /xapt-input /target/run/xapt-input
fi
if [ -d /xapt-work ]; then
  mkdir -p /target/run/xapt-work
  mount --bind /xapt-work /target/run/xapt-work
fi

if [ "$XAPT_INDEXES" = yes ] && ! inroot sh -c 'set -- /var/lib/apt/lists/*_Packages*; test -f "$1"'; then
  inroot apt-get -o APT::Update::Error-Mode=any update >&2 ||
    echo "xapt: continuing with the available package indexes" >&2
fi

status=0
if [ "$0" = shell ]; then
  if [ -t 0 ] && [ -t 1 ]; then
    echo "Inside the xapt container. Package and repository changes take effect here as you make them." >&2
    echo "Type exit or press Ctrl-D at an empty prompt to publish updated commands for your host shell." >&2
  fi
  mkdir -p /target/run/xapt-shell
  cat > /target/run/xapt-shell/sudo <<'EOF'
#!/bin/sh
if [ "$1" = -- ]; then shift; fi
case "$1" in ""|-*) echo "xapt shell: use sudo COMMAND or COMMAND" >&2; exit 2 ;; esac
exec "$@"
EOF
  chmod 755 /target/run/xapt-shell/sudo
  printf '%s\n' 'PS1="xapt:\w# "' "alias sudo=''" > /target/run/xapt-shell/bashrc
  inroot /bin/sh -ec 'cd /root; export HISTFILE=/dev/null PATH="$PATH:/run/xapt-shell"; exec /bin/bash --noprofile --rcfile /run/xapt-shell/bashrc' || status=$?
elif [ -d /xapt-work ]; then
  inroot /bin/sh -ec 'cd /run/xapt-work; exec /usr/bin/apt "$@"' xapt "$@" || status=$?
else
  inroot /usr/bin/apt "$@" || status=$?
fi

if [ "$0" = rebuild ] && [ "$status" -ne 0 ]; then exit "$status"; fi
if [ -d /out ]; then
  if ! /xapt-runner __publish && [ "$status" -eq 0 ]; then exit 1; fi
fi
exit "$status"
`

// Only the first positional argument selects the operation. Leave validation
// and the original argument list to APT.
func aptSubcommand(args []string) string {
	var command string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--":
			if command == "" && i+1 < len(args) {
				return args[i+1]
			}
			return command
		case "-h", "--help", "--version", "-v":
			return ""
		case "-o", "--option", "-c", "--config-file", "-t", "--target-release", "--default-release",
			"-a", "--host-architecture", "-P", "--build-profiles", "-S", "--snapshot",
			"--solver", "--planner", "--with-source":
			i++ // Skip a separate option value. Attached values stay in the flag.
		default:
			if command == "" && !strings.HasPrefix(arg, "-") {
				command = arg
			}
		}
	}
	return command
}

// File arguments and output directories cross the container boundary the same
// way as in v0.1.0. All other arguments stay opaque to the launcher.
func aptInputs(args []string) (mounts, forwarded []string, err error) {
	forwarded = slices.Clone(args)
	for i, arg := range args {
		if !strings.HasSuffix(arg, ".deb") {
			continue
		}
		info, err := os.Stat(arg)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// Abs and Join would collapse symlink/.. before following the link.
		source := arg
		if !filepath.IsAbs(source) {
			cwd, err := os.Getwd()
			if err != nil {
				return nil, nil, err
			}
			source = cwd + "/" + source
		}
		source, err = filepath.EvalSymlinks(source)
		if err != nil {
			return nil, nil, err
		}
		dest := filepath.Join("/xapt-input", strconv.Itoa(i), filepath.Base(arg))
		mounts = append(mounts, "--mount", bind(source, dest, true))
		forwarded[i] = "/run" + dest
	}
	if op := aptSubcommand(args); op == "download" || op == "source" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, nil, err
		}
		mounts = append(mounts, "--mount", bind(cwd, "/xapt-work", false))
	}
	return mounts, forwarded, nil
}

func needsIndexes(args []string) bool {
	switch aptSubcommand(args) {
	case "install", "reinstall", "upgrade", "full-upgrade", "download", "source":
		return true
	}
	return false
}

func probe(state string, c config) error {
	return withOverlay(state, c, "", "", "probe", nil)
}

func releaseContainers(id string) error {
	// A previous interrupted run may have left its container or mount on the engine.
	// This installation's random ID and writer lock identify the resources it owns.
	existing, err := exec.Command("docker", "ps", "-aq", "--filter", "label=org.xapt.installation="+id).Output()
	if err != nil {
		return err
	}
	if ids := strings.Fields(string(existing)); len(ids) > 0 {
		if err := docker(append([]string{"rm", "-f"}, ids...)...); err != nil {
			return err
		}
	}
	return nil
}

func withOverlay(state string, c config, exe, out, mode string, command []string) (result error) {
	base, err := filepath.EvalSymlinks(filepath.Join(state, "base"))
	if err != nil {
		return err
	}
	if strings.ContainsAny(base+state, ",:\\\n") {
		return errors.New("the overlay backend requires paths without commas, colons, backslashes or newlines")
	}
	name := "xapt-" + c.ID
	if err := releaseContainers(c.ID); err != nil {
		return err
	}
	options := "lowerdir=" + base + ",upperdir=" + filepath.Join(state, "upper") + ",workdir=" + filepath.Join(state, "work") + ",userxattr"
	if err := docker("volume", "create", "--driver", "local", "--label", "org.xapt.installation="+c.ID, "--opt", "type=overlay", "--opt", "device=overlay", "--opt", "o="+options, name); err != nil {
		return err
	}
	defer func() {
		if err := docker("volume", "rm", name); err != nil && result == nil {
			result = fmt.Errorf("release overlay: %w", err)
		}
	}()
	args := []string{"run", "--rm", "--init", "--name", name, "--label", "org.xapt.installation=" + c.ID, "--cap-add", "SYS_ADMIN", "-i"}
	if isTerminal(os.Stdin) && isTerminal(os.Stdout) {
		args = append(args, "-t")
	}
	args = append(args, "--mount", "type=volume,src="+name+",dst=/target,volume-nocopy")
	if exe != "" {
		args = append(args, "--mount", bind(exe, "/xapt-runner", true), "--mount", bind(base, "/baseline", true),
			"--mount", bind(filepath.Join(state, "upper"), "/xapt-upper", true), "--mount", bind(out, "/out", false))
	}
	indexes := "no"
	if mode == "apt" || mode == "rebuild" {
		mounts, forwarded, err := aptInputs(command)
		if err != nil {
			return err
		}
		args = append(args, mounts...)
		if needsIndexes(command) {
			indexes = "yes"
		}
		command = forwarded
	}
	args = append(args, "--env", "XAPT_INDEXES="+indexes, "--entrypoint", "/bin/sh", c.Image, "-ec", installerScript, mode)
	args = append(args, command...)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			cancel(interrupted(sig.(syscall.Signal)))
		case <-ctx.Done():
		}
	}()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		_ = docker("rm", "-f", name)
		return context.Cause(ctx)
	}
	return err
}

func transaction(state, exe string, args []string) error {
	lock, err := lockDir(state)
	if err != nil {
		return fmt.Errorf("open installation (run xapt --setup first): %w", err)
	}
	defer lock.Close()
	mode := "apt"
	if slices.Equal(args, []string{"shell"}) {
		mode = "shell"
		args = nil
	}
	return lockedTransaction(state, exe, mode, args)
}

func lockedTransaction(state, exe, mode string, args []string) error {
	c, err := readConfig(state)
	if err != nil {
		return err
	}
	if err := checkEngine(); err != nil {
		return err
	}
	pending := filepath.Join(state, "pending")
	// Skip runtime publication for plain information requests. Unknown and
	// option-prefixed invocations still reach APT and reconcile the runtime.
	if mode == "apt" && (len(args) == 0 || slices.Contains([]string{
		"list", "show", "search", "depends", "rdepends", "policy", "help",
		"--help", "-h", "--version", "-v", "update", "source", "download",
	}, args[0])) {
		return withOverlay(state, c, "", "", mode, args)
	}
	dir := filepath.Join(state, "published")
	stage, err := os.MkdirTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if _, err := os.Stat(pending); err == nil {
		fmt.Fprintln(os.Stderr, "xapt: refreshing the published commands after an incomplete operation")
	}
	if err := os.WriteFile(pending, []byte(mode+"\n"), 0600); err != nil {
		return err
	}
	runErr := withOverlay(state, c, exe, stage, mode, args)
	if _, guestExit := runErr.(*exec.ExitError); runErr != nil && !guestExit {
		return runErr
	}
	// A failed guest command can have committed package changes. A completed
	// publication has a generation digest even if APT or Bash exited nonzero.
	digest, err := os.ReadFile(filepath.Join(stage, "generation"))
	if err != nil {
		if runErr != nil {
			return runErr
		}
		return err
	}
	if raw, err := hex.DecodeString(string(digest)); err != nil || len(raw) != sha256.Size {
		return errors.New("invalid published runtime digest")
	}
	gen := "gen-" + string(digest)
	if _, err := os.Stat(filepath.Join(dir, gen)); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(stage, filepath.Join(dir, gen)); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	next := filepath.Join(dir, ".next")
	if err := os.Remove(next); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Symlink(gen, next); err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(dir, "current")); err != nil {
		return err
	}
	if err := os.Remove(pending); err != nil {
		return err
	}
	return runErr
}
