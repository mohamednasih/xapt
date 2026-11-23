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

func TestShellActivation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", "/bin/zsh")
	state := filepath.Join(home, "data 'one' [x]", "xapt")
	published := filepath.Join(state, "published/current/bin")
	if err := put(published, "test-package", []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cliDir := filepath.Join(home, "my tools")
	if err := put(cliDir, "xapt", []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(cliDir, "xapt")
	t.Setenv("PATH", cliDir+":/usr/bin")
	if err := configureCommand(exe, state, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".bashrc", ".zshrc"} {
		if _, err := os.Stat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("session-only setup created %s: %v", name, err)
		}
	}
	for range 2 {
		if err := configureCommand(exe, state, true); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_DATA_HOME", "/other-data")
	t.Setenv("XAPT_STATE_DIR", "/previous-state")
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			bin, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s unavailable", shell)
			}
			rc := filepath.Join(home, "."+shell+"rc")
			data, err := os.ReadFile(rc)
			if err != nil || strings.Count(string(data), "then . ") != 1 {
				t.Fatalf("expected one startup hook in %s: %q, %v", rc, data, err)
			}
			script := `set -eu
PATH="/usr/bin:$XAPT_STATE_DIR/published/current/bin"
. "$1"
[ "$XDG_DATA_HOME" = /other-data ]
[ "$XAPT_STATE_DIR" = "$2" ]
[ "$PATH" = "$3:/usr/bin:$2/published/current/bin" ]
. "$2/activate"
[ "$PATH" = "$3:/usr/bin:$2/published/current/bin" ]
[ "$(command -v xapt)" = "$3/xapt" ]
[ "$(command -v test-package)" = "$2/published/current/bin/test-package" ]
`
			runTestCLI(t, bin, "", "-c", script, shell, rc, state, cliDir)
		})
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
	state := filepath.Join(home, "temporary-data", "xapt")
	t.Cleanup(func() { discardSetup(state, image) })
	t.Setenv("HOME", home)
	t.Setenv("XAPT_STATE_DIR", "")
	t.Setenv("XDG_DATA_HOME", filepath.Dir(state))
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
	runTestCLI(t, build, "", "--install", "--no-shell-config", "--image", image, "--host-root", t.TempDir())
	if contents, err := os.ReadFile(rc); err != nil || string(contents) != previous+legacy {
		t.Fatalf("session-only setup changed bashrc: %q, %v", contents, err)
	}
	runTestCLI(t, cli, "", "--setup")
	t.Setenv("XDG_DATA_HOME", "")
	runTestCLI(t, "/bin/sh", "set -e\necho activated > /root/activation-test\n", "-c", `. "$1"; xapt shell`, "sh", filepath.Join(state, "activate"))
	t.Setenv("XAPT_STATE_DIR", state)
	runTestCLI(t, cli, "test \"$(cat /root/activation-test)\" = activated\n", "shell")
	if err := put(filepath.Join(state, "upper"), "usr/bin/apt-get", []byte("#!/bin/sh\ntouch /ran-apt-get\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if output := runTestCLI(t, cli, "set -e\ntest ! -e /ran-apt-get\napt --version\necho from-shell >/root/marker\nexit\n", "shell"); !strings.Contains(output, "apt ") {
		t.Fatalf("shell output: %s", output)
	}
	runTestCLI(t, cli, "test \"$(cat /root/marker)\" = from-shell\n", "shell")

	t.Run("metapackage commands", func(t *testing.T) {
		// APT must choose the dependency itself, as it does for bundled services
		// and their clients. Use a local repository so the fixture is offline.
		runTestCLI(t, cli, `set -eu
repo=/srv/xapt-test-repo
mkdir -p "$repo"
for name in xapt-test-suite xapt-test-tools xapt-test-tools-data; do
    pkg=$(mktemp -d)
    mkdir -p "$pkg/DEBIAN"
    printf 'Package: %s\nVersion: 1\nArchitecture: all\nMaintainer: Test <test@example.org>\nDescription: metapackage fixture\n' "$name" > "$pkg/DEBIAN/control"
    if [ "$name" = xapt-test-suite ]; then
        echo 'Depends: xapt-test-tools' >> "$pkg/DEBIAN/control"
    elif [ "$name" = xapt-test-tools-data ]; then
        mkdir -p "$pkg/usr/share/xapt-test-tools"
        printf '%s\n' 'printf "from dependency: %s\n" "$1"' > "$pkg/usr/share/xapt-test-tools/module.sh"
    else
        echo 'Depends: xapt-test-tools-data' >> "$pkg/DEBIAN/control"
        mkdir -p "$pkg/usr/bin" "$pkg/usr/lib/xapt-test-tools"
        cp /usr/bin/printf "$pkg/usr/bin/xapt-test-server"
        cp /usr/bin/printf "$pkg/usr/lib/xapt-test-tools/client"
        printf '%s\n' '#!/bin/sh' '. "$(dirname "$0")/../share/xapt-test-tools/module.sh"' > "$pkg/usr/bin/xapt-test-script"
        chmod 755 "$pkg/usr/bin/xapt-test-script"
        printf '%s\n' '#!/bin/sh' 'update-alternatives --install /usr/bin/xapt-test-client xapt-test-client /usr/lib/xapt-test-tools/client 100' > "$pkg/DEBIAN/postinst"
        printf '%s\n' '#!/bin/sh' 'update-alternatives --remove xapt-test-client /usr/lib/xapt-test-tools/client' > "$pkg/DEBIAN/prerm"
        chmod 755 "$pkg/DEBIAN/postinst" "$pkg/DEBIAN/prerm"
    fi
    deb="$repo/$name.deb"
    dpkg-deb --build "$pkg" "$deb"
    cat "$pkg/DEBIAN/control" >> "$repo/Packages"
    printf 'Filename: ./%s.deb\nSize: %s\nSHA256: %s\n\n' "$name" "$(stat -c %s "$deb")" "$(sha256sum "$deb" | cut -d' ' -f1)" >> "$repo/Packages"
done
echo 'deb [trusted=yes] file:/srv/xapt-test-repo ./' > /etc/apt/xapt-test.list
`, "shell")
		localRepo := []string{"-o", "Dir::Etc::sourcelist=/etc/apt/xapt-test.list", "-o", "Dir::Etc::sourceparts=-"}
		runTestCLI(t, cli, "", append([]string{"update"}, localRepo...)...)
		runTestCLI(t, cli, "", append([]string{"install", "-y", "xapt-test-suite"}, localRepo...)...)
		bin := filepath.Join(state, "published/current/bin")
		if got := runTestCLI(t, filepath.Join(bin, "xapt-test-script"), "", "two words"); got != "from dependency: two words\n" {
			t.Fatalf("script using a data-only dependency returned %q", got)
		}
		for _, name := range []string{"xapt-test-server", "xapt-test-client"} {
			if got := runTestCLI(t, filepath.Join(bin, name), "", "%s", "two words"); got != "two words" {
				t.Fatalf("dependency command %s returned %q", name, got)
			}
		}
		tools := filepath.Join(state, "published/current/tools")
		serverLib, err := os.Stat(filepath.Join(tools, "xapt-test-server/lib/libc.so.6"))
		if err != nil {
			t.Fatal(err)
		}
		clientLib, err := os.Stat(filepath.Join(tools, "xapt-test-client/lib/libc.so.6"))
		if err != nil || !os.SameFile(serverLib, clientLib) {
			t.Fatalf("dependency commands did not share their copy of libc: %v", err)
		}
		runTestCLI(t, cli, "set -e\napt-mark showauto | grep -Fx xapt-test-tools\n", "shell")
		runTestCLI(t, cli, "", "remove", "-y", "xapt-test-suite")
		if got := runTestCLI(t, filepath.Join(bin, "xapt-test-server"), "", "still installed"); got != "still installed" {
			t.Fatal(got)
		}
		runTestCLI(t, cli, "", "autoremove", "-y")
		for _, name := range []string{"xapt-test-server", "xapt-test-client", "xapt-test-script"} {
			if _, err := os.Lstat(filepath.Join(bin, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("removed dependency left %s: %v", name, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(state, "published/current/apps/usr/share/xapt-test-tools/module.sh")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removed dependency left its module: %v", err)
		}
	})

	t.Run("native app registered by postinst", func(t *testing.T) {
		runTestCLI(t, cli, `set -eu
pkg=$(mktemp -d)
app="$pkg/opt/Test Signal"
mkdir -p "$pkg/DEBIAN" "$app/resources"
printf 'Package: xapt-test-native\nVersion: 1\nArchitecture: all\nMaintainer: Test <test@example.org>\nDescription: native app fixture\n' > "$pkg/DEBIAN/control"
cp /usr/bin/readlink "$app/client"
echo resource > "$app/resources/app.asar"
printf '%s\n' '#!/bin/sh' 'update-alternatives --install /usr/bin/xapt-test-native xapt-test-native "/opt/Test Signal/client" 100' > "$pkg/DEBIAN/postinst"
printf '%s\n' '#!/bin/sh' 'update-alternatives --remove xapt-test-native "/opt/Test Signal/client"' > "$pkg/DEBIAN/prerm"
chmod 755 "$pkg/DEBIAN/postinst" "$pkg/DEBIAN/prerm"
dpkg-deb --build "$pkg" /root/native.deb
dpkg -i /root/native.deb
if dpkg-query -L xapt-test-native | grep -Fx /usr/bin/xapt-test-native; then
    echo 'fixture must create its public command only in postinst' >&2
    exit 1
fi
`, "shell")
		bin := filepath.Join(state, "published/current/bin/xapt-test-native")
		app := strings.TrimSpace(runTestCLI(t, bin, "", "/proc/self/exe"))
		if !strings.HasSuffix(app, "/apps/opt/Test Signal/client") {
			t.Fatalf("unexpected process executable %q", app)
		}
		if data, err := os.ReadFile(filepath.Join(filepath.Dir(app), "resources/app.asar")); err != nil || string(data) != "resource\n" {
			t.Fatalf("missing application resource: %q, %v", data, err)
		}
		if out := runTestCLI(t, cli, "", "--libs", "xapt-test-native"); !strings.Contains(out, "libc.so") {
			t.Fatalf("unexpected library listing: %s", out)
		}
		runTestCLI(t, cli, `set -eu
mkdir -p /opt/unowned-provider
cp /usr/bin/readlink /opt/unowned-provider/client
update-alternatives --install /usr/bin/xapt-test-native xapt-test-native /opt/unowned-provider/client 50
update-alternatives --set xapt-test-native /opt/unowned-provider/client
`, "shell")
		if _, err := os.Lstat(bin); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unowned alternative was published: %v", err)
		}
		runTestCLI(t, cli, "set -e\nupdate-alternatives --remove xapt-test-native /opt/unowned-provider/client\n", "shell")
		if got := strings.TrimSpace(runTestCLI(t, bin, "", "/proc/self/exe")); !strings.HasSuffix(got, "/apps/opt/Test Signal/client") {
			t.Fatalf("restored alternative launched %q", got)
		}
		runTestCLI(t, cli, "set -e\ndpkg -r xapt-test-native\n", "shell")
		if _, err := os.Lstat(bin); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removed package still published: %v", err)
		}
	})

	t.Run("public script with private runtime", func(t *testing.T) {
		runTestCLI(t, cli, `set -eu
pkg=$(mktemp -d)
app="$pkg/opt/test-cli"
mkdir -p "$pkg/DEBIAN" "$pkg/usr/bin" "$app/bin" "$app/lib"
printf 'Package: xapt-test-cli\nVersion: 1\nArchitecture: all\nMaintainer: Test <test@example.org>\nDescription: public script with private runtime\n' > "$pkg/DEBIAN/control"
printf '%s\n' '#!/usr/bin/env bash' 'bin=$(dirname "${BASH_SOURCE[0]}")' 'exec "$bin/../../opt/test-cli/bin/runtime" "$@"' > "$pkg/usr/bin/xapt-test-cli"
printf '%s\n' '#!/bin/sh' 'cat "$(dirname "$0")/../lib/message"' 'printf "%s\n" "$1"' > "$app/bin/runtime-1"
chmod 755 "$pkg/usr/bin/xapt-test-cli" "$app/bin/runtime-1"
ln -s runtime-1 "$app/bin/runtime"
echo bundled > "$app/lib/message"
touch -d @1000000000 "$app/lib/message"
dpkg-deb --build "$pkg" /root/test-cli.deb
dpkg -i /root/test-cli.deb
touch /opt/test-cli/unowned
`, "shell")
		current := filepath.Join(state, "published/current")
		bin := filepath.Join(current, "bin/xapt-test-cli")
		if got := runTestCLI(t, bin, "", "two words"); got != "bundled\ntwo words\n" {
			t.Fatalf("host command: %q", got)
		}
		payload := filepath.Join(current, "apps/opt/test-cli")
		if fi, err := os.Stat(filepath.Join(payload, "lib/message")); err != nil || fi.ModTime().Unix() != 1000000000 {
			t.Fatalf("module timestamp was not preserved: %v, %v", fi, err)
		}
		if _, err := os.Lstat(filepath.Join(payload, "unowned")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected unowned payload: %v", err)
		}
		runTestCLI(t, cli, "set -e\ndpkg -r xapt-test-cli\n", "shell")
		if _, err := os.Lstat(bin); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removed CLI still published: %v", err)
		}
	})

	t.Run("SDK launchers in usr lib", func(t *testing.T) {
		runTestCLI(t, cli, `set -eu
pkg=$(mktemp -d)
sdk="$pkg/usr/lib/test sdk"
mkdir -p "$pkg/DEBIAN" "$pkg/usr/bin" "$pkg/etc" "$pkg/usr/share/test-sdk" "$sdk/bin" "$sdk/lib" "$sdk/platform"
printf 'Package: xapt-test-sdk\nVersion: 1\nArchitecture: all\nMaintainer: Test <test@example.org>\nDescription: SDK layout fixture\n' > "$pkg/DEBIAN/control"
for name in xapt-test-sdk xapt-test-sdk-helper; do
    printf '%s\n' '#!/bin/sh' 'sdk=$(dirname "$(dirname "$0")")' 'exec "$sdk/platform/runtime" "$sdk/lib/module" "$@"' > "$sdk/bin/$name"
    chmod 755 "$sdk/bin/$name"
    ln -s "../lib/test sdk/bin/$name" "$pkg/usr/bin/$name"
done
cp /bin/sh "$sdk/platform/runtime"
printf '%s\n' 'cat "$(dirname "$0")/message"' 'printf "%s\n" "$1"' > "$sdk/lib/module"
echo SDK > "$pkg/usr/share/test-sdk/message"
ln -s /usr/share/test-sdk/message "$sdk/lib/message"
echo configuration > "$pkg/etc/xapt-test-sdk.conf"
dpkg-deb --build "$pkg" /root/test-sdk.deb
dpkg -i /root/test-sdk.deb
touch "/usr/lib/test sdk/lib/unowned"
`, "shell")
		current := filepath.Join(state, "published/current")
		for _, name := range []string{"xapt-test-sdk", "xapt-test-sdk-helper"} {
			if got := runTestCLI(t, filepath.Join(current, "bin", name), "", "two words"); got != "SDK\ntwo words\n" {
				t.Fatalf("%s: %q", name, got)
			}
		}
		for _, rel := range []string{"etc/xapt-test-sdk.conf", "usr/lib/test sdk/lib/unowned"} {
			if _, err := os.Lstat(filepath.Join(current, "apps", rel)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected published file %q: %v", rel, err)
			}
		}
		runTestCLI(t, cli, "set -e\ndpkg -r xapt-test-sdk\n", "shell")
	})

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
	for _, name := range []string{".local", "bin", "temporary-data"} {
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
