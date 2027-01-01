package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestRepositoryInlineComments(t *testing.T) {
	host, upper := t.TempDir(), t.TempDir()
	const file = "etc/apt/sources.list"
	const good = "deb https://example.invalid/debian stable main # previously file:/mnt/old [signed-by=/old.gpg]\n"
	const bad = "deb file:/mnt/missing stable main # unavailable\n"
	if err := put(host, file, []byte(good+bad), 0644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := importConfig(upper, root, root, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(upper, file))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != good {
		t.Fatalf("got %q, want %q", data, good)
	}
}

func TestPartialRepositoryImport(t *testing.T) {
	host := t.TempDir()
	upper := t.TempDir()
	const file = "etc/apt/sources.list.d/vendor.sources"
	const key = "etc/apt/keyrings/vendor.gpg"
	const saved = "Types: deb\nURIs: https://old.example\nSuites: stable\nComponents: main"
	const shared = "Types: deb\nURIs: https://shared.example\nSuites: stable\nComponents: main"
	const good = "Types: deb\nURIs: https://new.example\nSuites: stable\nComponents: main\nSigned-By: /" + key
	const bad = "Types: deb\nURIs: https://skipped.example\nSuites: stable\nComponents: main\nSigned-By: /etc/apt/keyrings/missing.gpg"
	for _, f := range []struct{ root, name, text string }{
		{upper, file, saved + "\n\n" + shared + "\n"},
		{host, file, good + "\n\n" + bad + "\n\n" + shared + "\n"},
		{host, key, "readable key"},
	} {
		if err := put(f.root, f.name, []byte(f.text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := importConfig(upper, root, root, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(upper, file))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), shared) != 1 || !strings.Contains(string(data), good) ||
		!strings.Contains(string(data), saved) || strings.Contains(string(data), bad) {
		t.Fatalf("wrong active sources: %s", data)
	}
	data, err = os.ReadFile(filepath.Join(upper, key))
	if err != nil || string(data) != "readable key" {
		t.Fatalf("key import: %s, %v", data, err)
	}
}

func TestOptionalSourceIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "key"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := readConfigFile(root, "key"); err == nil {
		t.Fatal("accepted a FIFO as a signing key")
	}
}

func TestEmbeddedKeyAndContinuation(t *testing.T) {
	entries := signedBy("Signed-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n /base64\n -----END PGP PUBLIC KEY BLOCK-----\nTypes: deb")
	if slices.Contains(entries, "/base64") {
		t.Fatal("armored data treated as a host path")
	}
	entries = signedBy("Types: deb\nSigned-By: /one\n /two\nSuites: stable")
	if !slices.Equal(entries, []string{"/one", "/two"}) {
		t.Fatalf("missing key paths: %v", entries)
	}
}

func TestPackageCommandsIncludesPostinstLinksToOwnedFiles(t *testing.T) {
	// dpkg-query -L lists the native binary, but update-alternatives creates
	// the public command only after the package has been unpacked.
	files := []string{"/opt/Signal/signal-desktop", "/opt/Signal/resources/app.asar", "/usr/bin/helper"}
	activeLinks := map[string][]string{
		"/opt/Signal/signal-desktop": {"/usr/bin/signal-desktop"},
		"/opt/another/client":        {"/usr/bin/another-client"},
	}
	want := []string{"/usr/bin/signal-desktop", "/usr/bin/helper"}
	if got := packageCommands(files, activeLinks); !slices.Equal(got, want) {
		t.Fatalf("public commands = %q, want %q", got, want)
	}
}

func TestLoaderListingAndHeldBaseline(t *testing.T) {
	list := "linux-vdso.so.1 (0x123)\nlibc.so.6 => /private lib/libc.so.6 (0x234)\n/lib64/ld-linux.so => /runtime/loader (0x345)"
	libs, err := libraries(list)
	if err != nil || !slices.Equal(libs, []library{{"libc.so.6", "/private lib/libc.so.6"}, {"ld-linux.so", "/runtime/loader"}}) {
		t.Fatalf("%v %v", libs, err)
	}
	if _, err := libraries("libgone.so => not found"); err == nil {
		t.Fatal("accepted missing runtime dependency")
	}
	pkgs := installed([]byte("Package: jq\nVersion: 1\nArchitecture: amd64\nStatus: hold ok installed\n"))
	if pkgs["jq:amd64"] != "1" {
		t.Fatalf("lost held baseline package: %v", pkgs)
	}
}

func TestConcurrentWriterGetsBusyError(t *testing.T) {
	dir := t.TempDir()
	first, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := lockDir(dir); err == nil {
		second.Close()
		t.Fatal("two exclusive writers acquired the same lock")
	} else if !strings.Contains(err.Error(), "busy") {
		t.Fatal(err)
	}
}

func TestDefaultImage(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ id, codename, want string }{
		{"ubuntu", "jammy", "ubuntu:jammy"},
		{"debian", "trixie", "debian:trixie-slim"},
		{"other", "", "debian:bookworm-slim"},
	} {
		if err := put(root, "etc/os-release", []byte("ID="+tc.id+"\nVERSION_CODENAME="+tc.codename+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := defaultImage("", root); got != tc.want {
			t.Errorf("for %s got %s; want %s", tc.id, got, tc.want)
		}
	}
	if got := defaultImage("", filepath.Join(root, "missing")); got != "debian:bookworm-slim" {
		t.Fatal(got)
	}
}

func TestAPTCommandEffects(t *testing.T) {
	for _, tc := range []struct {
		args             []string
		workdir, indexes bool
	}{
		{nil, false, false},
		{[]string{"search", "install"}, false, false},
		{[]string{"search", "upgrade"}, false, false},
		{[]string{"search", "download"}, false, false},
		{[]string{"search", "source"}, false, false},
		{[]string{"-q", "show", "download"}, false, false},
		{[]string{"install", "--", "source"}, false, true},
		{[]string{"-o", "Acquire::Retries=2", "download", "tree"}, true, true},
		{[]string{"--option=Acquire::Retries=2", "source", "tree"}, true, true},
		{[]string{"--config-file", "download", "search", "tree"}, false, false},
		{[]string{"-t", "stable", "-y", "install", "tree"}, false, true},
		{[]string{"--simulate", "full-upgrade"}, false, true},
		{[]string{"reinstall", "tree"}, false, true},
		{[]string{"upgrade", "--help"}, false, false},
		{[]string{"--version", "download"}, false, false},
	} {
		mounts, forwarded, err := aptInputs(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(forwarded, tc.args) {
			t.Errorf("%q: forwarded %q", tc.args, forwarded)
		}
		workdir := len(mounts) == 2 && strings.Contains(mounts[1], "target=/xapt-work")
		if workdir != tc.workdir || needsIndexes(tc.args) != tc.indexes {
			t.Errorf("%q: mounts %q, indexes %t; want workdir %t, indexes %t",
				tc.args, mounts, needsIndexes(tc.args), tc.workdir, tc.indexes)
		}
	}
}

func TestAPTInputsPreserveArguments(t *testing.T) {
	dir := t.TempDir()
	deb := filepath.Join(dir, "tool with spaces.deb")
	if err := os.WriteFile(deb, nil, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-o", "Example::Value=two words", "--simulate", "install", deb, "jq:amd64=1.2", "--", "", "a;touch file"}
	original := slices.Clone(args)
	mounts, forwarded, err := aptInputs(args)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(args)
	want[4] = "/run/xapt-input/4/tool with spaces.deb"
	if !slices.Equal(forwarded, want) || !slices.Equal(args, original) || len(mounts) != 2 || !strings.Contains(mounts[1], "readonly") {
		t.Fatalf("mounts %q, forwarded %q, original %q", mounts, forwarded, args)
	}
}

func TestAPTInputsResolveSymlinkBeforeParent(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("packages/current", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("packages/current", "latest"); err != nil {
		t.Fatal(err)
	}
	// Cleaning latest/.. before following the link would select the wrong archive.
	for _, path := range []string{"tool.deb", "packages/tool.deb"} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := bind(filepath.Join(dir, "packages/tool.deb"), "/xapt-input/1/tool.deb", true)
	for _, arg := range []string{"latest/../tool.deb", dir + "/latest/../tool.deb"} {
		mounts, _, err := aptInputs([]string{"install", arg})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(mounts, []string{"--mount", want}) {
			t.Errorf("%s: got %q, want mount %q", arg, mounts, want)
		}
	}
}

// Run this regression with XAPT_TEST_IMAGE set to a local Debian or Ubuntu image.
func TestSetupWithoutSnapshot(t *testing.T) {
	image := os.Getenv("XAPT_TEST_IMAGE")
	if image == "" {
		t.Skip("set XAPT_TEST_IMAGE to exercise rootless Docker")
	}
	t.Setenv("XAPT_STATE_DIR", "")
	host := t.TempDir()
	const status = "Package: jq\nStatus: install ok installed\nArchitecture: all\nVersion: 7\nDescription: host fixture\n"
	if err := put(host, "var/lib/dpkg/status", []byte(status), 0644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "xapt")
	t.Cleanup(func() { discardSetup(state, image) })
	if err := setup(state, "", host, image); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.Image, "sha256:") {
		t.Fatalf("unexpected image state: %+v", c)
	}
	info, err := os.Lstat(filepath.Join(state, "base"))
	if err != nil || !info.IsDir() {
		t.Fatalf("expected a private base directory, got %v (%v)", info, err)
	}
	if err := os.RemoveAll(host); err != nil {
		t.Fatal(err)
	}
	if err := setup(state, "", host, image); err != nil {
		t.Fatal(err)
	}

	// Run the normal CLI through the real mount and chroot. The guest stand-in
	// exposes argv boundaries and a distinctive exit code independent of APT versions.
	bin := filepath.Join(t.TempDir(), "xapt")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %s: %v", out, err)
	}
	script := "#!/bin/sh\nfor arg do printf '%s\\0' \"$arg\"; done\nexit 42\n"
	if err := put(filepath.Join(state, "upper"), "usr/bin/apt", []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	// Stand in for a prepared package index to keep this fixture offline.
	if err := put(filepath.Join(state, "upper"), "var/lib/apt/lists/fixture_Packages", nil, 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		nil, {"--help"}, {"-h"}, {"--version"}, {"probe"}, {"__publish"}, {"shell", "--help"},
		{"--simulate", "-o", "Example::Value=two words", "install", "jq", "", "$(echo x)"},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+filepath.Dir(state))
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 42 {
			t.Fatalf("%q: %s, %v", args, out, err)
		}
		var want string
		for _, arg := range args {
			want += arg + "\x00"
		}
		if string(out) != want {
			t.Fatalf("%q: got %q, want %q", args, out, want)
		}
	}
}
