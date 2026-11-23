package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupInstallsStandaloneCommand(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "share", "xapt")
	local := filepath.Join(home, ".local", "bin")
	custom := filepath.Join(home, "tools")
	if err := os.Mkdir(custom, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", custom+string(os.PathListSeparator)+local)
	src := filepath.Join(t.TempDir(), "xapt")
	if err := os.WriteFile(src, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := installCommand(src, state, new([]ownedPath)); err != nil {
		t.Fatal(err)
	}
	got, err := exec.LookPath("xapt")
	if err != nil || got != filepath.Join(local, "xapt") {
		t.Fatalf("PATH lookup = %q, %v", got, err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(got).Run(); err != nil {
		t.Fatalf("standalone copy: %v", err)
	}
	if _, err := installCommand(got, state, new([]ownedPath)); err != nil {
		t.Fatalf("rerun from installed command: %v", err)
	}
}

func TestCustomCommandPathAndExistingFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	custom := filepath.Join(home, "commands")
	if err := os.Mkdir(custom, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", custom)
	dir, err := commandDirectory(home, custom, filepath.Join(home, "state"), new([]ownedPath))
	if err != nil || dir != custom {
		t.Fatalf("selected %q, %v", dir, err)
	}
	dest := filepath.Join(custom, "xapt")
	if err := os.WriteFile(dest, []byte("user command"), 0755); err != nil {
		t.Fatal(err)
	}
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installCommand(src, filepath.Join(home, "state"), new([]ownedPath)); err == nil {
		t.Fatal("accepted unrelated existing command")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "user command" {
		t.Fatalf("changed existing command: %q, %v", data, err)
	}
}

func TestRemoveShellBlock(t *testing.T) {
	for _, tc := range []struct{ data, block, want string }{
		{"# user setting\nexport PATH=x\nalias apt=xapt\n", "\nexport PATH=x\nalias apt=xapt\n", "# user setting"},
		{"# user setting\nexport PATH=x\n# later\n", "\nexport PATH=x\n", "# user setting\n# later\n"},
		{"\nexport PATH=x\n\n", "export PATH=x\n", "\n\n"},
		{"export PATH=x\n# inserted\nalias apt=mine\nalias sudo=''\n", "export PATH=x\nalias apt=xapt\nalias sudo=''\n", "# inserted\nalias apt=mine\n"},
	} {
		if got := removeShellBlock(tc.data, tc.block); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func runTestCLI(t *testing.T, bin, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", bin, args, err, out)
	}
	return string(out)
}

func TestInstallShellUninstall(t *testing.T) {
	image := os.Getenv("XAPT_TEST_IMAGE")
	if image == "" {
		t.Skip("set XAPT_TEST_IMAGE to exercise rootless Docker")
	}
	build := filepath.Join(t.TempDir(), "xapt")
	if out, err := exec.Command("go", "build", "-o", build, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if os.Getenv("DOCKER_CONFIG") == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("DOCKER_CONFIG", filepath.Join(home, ".docker"))
	}
	home := t.TempDir()
	state := filepath.Join(home, ".local", "share", "xapt")
	t.Cleanup(func() { discardSetup(state, image) })
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", "/bin/zsh")
	path := os.Getenv("PATH")
	local := filepath.Join(home, ".local", "bin")
	t.Setenv("PATH", local+":"+path)
	cli := filepath.Join(local, "xapt")
	// The former release left this complete stanza for the same installation.
	rc := filepath.Join(home, ".bashrc")
	const previous = "# my settings\n"
	legacy := "export PATH=\"$PATH\":" + filepath.Join(state, "bin") + "\nalias apt=xapt\nalias sudo=''\n"
	if err := os.WriteFile(rc, []byte(previous+legacy), 0600); err != nil {
		t.Fatal(err)
	}
	runTestCLI(t, build, "", "--install", "--image", image, "--host-root", t.TempDir())
	runTestCLI(t, cli, "", "--setup")
	if err := put(filepath.Join(state, "upper"), "usr/bin/apt-get", []byte("#!/bin/sh\ntouch /ran-apt-get\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if output := runTestCLI(t, cli, "set -e\ntest ! -e /ran-apt-get\napt --version\necho from-shell >/root/marker\nexit\n", "shell"); !strings.Contains(output, "apt ") {
		t.Fatalf("shell output: %s", output)
	}
	runTestCLI(t, cli, "test \"$(cat /root/marker)\" = from-shell\n", "shell")

	t.Run("published vendor wrapper", func(t *testing.T) {
		// Like Edge, the public command links into /opt. The wrapper expects
		// an executable sibling and the helper reads a package resource.
		runTestCLI(t, cli, `set -eu
pkg=$(mktemp -d)
app="$pkg/opt/vendor/test app"
mkdir -p "$pkg/DEBIAN" "$pkg/usr/bin" "$app/locales"
printf 'Package: xapt-test-app\nVersion: 1\nArchitecture: all\nMaintainer: Test <test@example.org>\nDescription: package layout fixture\n' > "$pkg/DEBIAN/control"
printf '%s\n' '#!/bin/sh' 'exec "$(dirname "$0")/helper" "$@"' > "$app/start"
printf '%s\n' '#!/bin/sh' 'if [ "$1" = "--wait" ]; then exec /bin/cat; fi' 'cat "$(dirname "$0")/message"' 'printf "%s\n" "$1"' > "$app/helper"
chmod 755 "$app/start" "$app/helper"
echo first > "$app/locales/en"
ln -s '/opt/vendor/test app/locales/en' "$app/message"
ln -s '/opt/vendor/test app/start' "$pkg/usr/bin/xapt-test-app"
dpkg-deb --build "$pkg" /root/layout.deb
dpkg -i /root/layout.deb
touch '/opt/vendor/test app/unowned'
`, "shell")
		bin := filepath.Join(state, "published/current/bin/xapt-test-app")
		old, err := filepath.EvalSymlinks(bin)
		if err != nil {
			t.Fatal(err)
		}
		if got := runTestCLI(t, bin, "", "two words"); got != "first\ntwo words\n" {
			t.Fatal(got)
		}
		// This wrapper execs a host program. Its only remaining reference
		// to the published generation is the inherited marker descriptor.
		child := exec.Command(old, "--wait")
		in, err := child.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			in.Close()
			if child.ProcessState == nil {
				child.Process.Kill()
				child.Wait()
			}
		})
		if _, err := io.WriteString(in, "ready\n"); err != nil {
			t.Fatal(err)
		}
		ready := make([]byte, 6)
		if _, err := io.ReadFull(out, ready); err != nil || string(ready) != "ready\n" {
			t.Fatalf("helper startup: %q %v", ready, err)
		}
		runTestCLI(t, cli, "echo second > '/opt/vendor/test app/locales/en'\n", "shell")
		if got := runTestCLI(t, bin, "", "new"); got != "second\nnew\n" {
			t.Fatal(got)
		}
		if got := runTestCLI(t, old, "", "old"); got != "first\nold\n" {
			t.Fatal(got)
		}
		name := filepath.Base(filepath.Dir(filepath.Dir(old)))
		if got := runTestCLI(t, cli, "", "--prune"); !strings.Contains(got, "Keeping in-use "+name) {
			t.Fatal(got)
		}
		if got := runTestCLI(t, old, "", "pinned"); got != "first\npinned\n" {
			t.Fatal(got)
		}
		in.Close()
		if err := child.Wait(); err != nil {
			t.Fatal(err)
		}
		if got := runTestCLI(t, cli, "", "--prune", "--dry-run"); !strings.Contains(got, "Would remove "+name) {
			t.Fatal(got)
		}
		runTestCLI(t, cli, "", "--prune")
		if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old command still exists: %v", err)
		}
		if got := runTestCLI(t, bin, "", "current"); got != "second\ncurrent\n" {
			t.Fatal(got)
		}
		if _, err := os.Stat(filepath.Join(state, "published/current/apps/opt/vendor/test app/unowned")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unowned file published: %v", err)
		}
	})

	// Change command directories on reinstall and edit a generated shell stanza.
	other := filepath.Join(home, "bin")
	t.Setenv("PATH", other+":"+path)
	runTestCLI(t, build, "", "--install")
	zshrc := filepath.Join(home, ".zshrc")
	b, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zshrc, []byte(strings.Replace(string(b), "alias apt=xapt", "# keep my edit", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	runTestCLI(t, filepath.Join(other, "xapt"), "", "--uninstall")
	runTestCLI(t, build, "", "--uninstall")
	for _, name := range []string{".local", "bin"} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("uninstall left %s: %v", name, err)
		}
	}
	for name, want := range map[string]string{rc: previous, zshrc: "# keep my edit\n"} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
}
