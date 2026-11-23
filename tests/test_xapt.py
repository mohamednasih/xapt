import contextlib
import io
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "xapt"
sys.path.insert(0, str(SCRIPT.parent / "src"))
from xapt import Error, checkpoint, cli, installer, launchers, projection, runtime, transaction
from xapt.paths import META


class XaptTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="xapt test ")
        self.addCleanup(self.temp.cleanup)
        self.data = Path(self.temp.name)
        self.state = self.data / "xapt"
        self.root = self.state / "rootfs"
        self.env = {**os.environ, "XDG_DATA_HOME": str(self.data)}

    def cli(self, *args, **kwargs):
        return subprocess.run([SCRIPT, *args], env=self.env, text=True, capture_output=True, **kwargs)

    def copy_into_tree(self, source, destination):
        target = self.root / str(destination).lstrip("/")
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source, target)
        return target

    def local_runtime(self, executable):
        # Only inspect trusted host test programs. Recreate the ELF interpreter
        # symlink as an absolute link, as found in Debian package trees.
        interp = Path(runtime.elf_interpreter(executable))
        actual = interp.resolve()
        self.copy_into_tree(actual, actual)
        if actual != interp:
            link = self.root / str(interp).lstrip("/")
            link.parent.mkdir(parents=True, exist_ok=True)
            link.symlink_to(actual)
        listing = subprocess.check_output(["ldd", executable], text=True)
        for source in re.findall(r"=> (/\S+) \(0x", listing):
            self.copy_into_tree(source, source)

    def publish(self):
        bindir = cli.install_cli(self.state, SCRIPT)
        launchers.refresh(self.root, bindir)
        return bindir

    def package(self, name, files, automatic=False, arch="amd64"):
        dpkg = self.root / "var/lib/dpkg"
        (dpkg / "info").mkdir(parents=True, exist_ok=True)
        with (dpkg / "status").open("a") as status:
            status.write(f"Package: {name}\nStatus: install ok installed\nArchitecture: {arch}\n\n")
        (dpkg / "info" / (name + ".list")).write_text("\n".join(files) + "\n")
        if automatic:
            apt = self.root / "var/lib/apt"
            apt.mkdir(parents=True, exist_ok=True)
            with (apt / "extended_states").open("a") as records:
                records.write(f"Package: {name}\nArchitecture: amd64\nAuto-Installed: 1\n\n")

    def run_native(self, bindir, command):
        # Starting a fresh shell with only the published commands on PATH makes
        # accidentally executing a host binary or Docker impossible.
        return subprocess.run(["/bin/sh", "-c", command], env={**self.env, "PATH": str(bindir)},
                              capture_output=True, text=True)

    @unittest.skipUnless(Path("/usr/bin/jq").exists(), "requires a host jq test fixture")
    def test_real_jq_and_missing_library(self):
        binary = Path("/usr/bin/jq")
        self.local_runtime(binary)
        jq = self.copy_into_tree(binary, "/usr/bin/jq")
        self.package("jq", ["/usr/bin/jq", "/usr/bin/jq-script"])
        bindir = self.publish()
        result = self.run_native(bindir, "jq -n '6 * 7'")
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "42"), result.stderr)
        listing = self.cli("--libs", "jq", check=True).stdout
        for lib in ("libjq.so", "libc.so"):
            self.assertRegex(listing, re.escape(lib) + r"\S* => " + re.escape(str(self.root)))

        script = jq.with_name("jq-script")
        script.write_text("#!/usr/bin/jq -nf\n6 * 7\n")
        script.chmod(0o755)
        jq.with_name("jq-alias").symlink_to("/usr/bin/jq-script")
        launchers.refresh(self.root, bindir)
        result = self.run_native(bindir, "jq-alias")
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "42"), result.stderr)

        next(self.root.rglob("libjq.so.*")).unlink()
        failed = self.run_native(bindir, "jq -n '6 * 7'")
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn("libjq", failed.stderr)
        jq.unlink()
        launchers.refresh(self.root, bindir)
        self.assertFalse(os.path.lexists(bindir / "jq"))

    @unittest.skipUnless(shutil.which("cc"), "requires a C compiler")
    def test_private_transitive_library(self):
        self.local_runtime(Path("/bin/true"))
        lib = self.root / "usr/lib"
        lib.mkdir(exist_ok=True, parents=True)
        src = self.data / "fixture.c"
        src.write_text("int value(void) { return 42; }\n")
        subprocess.run(["cc", "-shared", "-fPIC", src, "-o", lib / "libxapt_test_inner.so"], check=True)
        src.write_text("int value(void); int outer(void) { return value(); }\n")
        subprocess.run(["cc", "-shared", "-fPIC", src, "-L", lib, "-lxapt_test_inner",
                        "-o", lib / "libxapt_test_outer.so"], check=True)
        src.write_text("#include <stdio.h>\nint outer(void); int main(void) { printf(\"%d\\n\", outer()); }\n")
        exe = self.root / "usr/bin/xapt-fixture"
        exe.parent.mkdir(parents=True)
        subprocess.run(["cc", src, "-L", lib, "-lxapt_test_outer", f"-Wl,-rpath-link,{lib}",
                        "-o", exe], check=True)
        self.package("fixture", ["/usr/bin/xapt-fixture"])
        bindir = self.publish()
        result = self.run_native(bindir, "xapt-fixture")
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "42"), result.stderr)
        listing = self.cli("--libs", exe.name, check=True).stdout
        for name in ("libxapt_test_inner.so", "libxapt_test_outer.so"):
            self.assertIn(f"{name} => {lib / name}", listing)
        private = lib / "private"
        private.mkdir()
        for shared_object in lib.glob("libxapt_test_*.so"):
            shared_object.rename(private / shared_object.name)
        configs = self.root / "etc/ld.so.conf.d"
        configs.mkdir(parents=True)
        (configs.parent / "ld.so.conf").write_text("include /etc/ld.so.conf.d/*.conf\n")
        (configs / "fixture.conf").write_text("/usr/lib/private\n")
        result = self.run_native(bindir, "xapt-fixture")
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "42"), result.stderr)

    def test_runtime_packages_selects_installed_alternatives(self):
        inventory = ("installed browser:amd64\ninstalled libc6:amd64\ninstalled provider:amd64\n"
                     "installed helper:all\nconfig-files old:amd64\ninstalled base-tool:amd64")
        graph = "browser\n  Depends: virtual-api\nlibc6\nprovider:amd64\nmissing-alternative\nold"
        base = {"libc6:amd64", "provider:amd64", "base-tool:amd64"}
        with mock.patch.object(projection, "docker_output", side_effect=[inventory, graph]):
            packages = projection.runtime_packages("installer", base, ["browser"])
        self.assertEqual(packages, {"browser:amd64", "libc6:amd64", "provider:amd64", "helper:all"})

    def test_projection_keeps_generated_library_links_to_selected_files(self):
        guest = self.data / "guest"
        lib = guest / "usr/lib"
        (lib / "provider").mkdir(parents=True)
        (guest / "etc/alternatives").mkdir(parents=True)
        (guest / "etc/ld.so.cache").touch()
        (guest / "lib").symlink_to("usr/lib")
        for name in ("selected", "unrelated"):
            (lib / "provider" / name).write_text(name)
            (guest / "etc/alternatives" / name).symlink_to(f"/usr/lib/provider/{name}")
            (lib / f"{name}.so.1").symlink_to(f"/etc/alternatives/{name}")
        snapshot = self.data / "snapshot.tar"
        with tarfile.open(snapshot, "w") as archive:
            archive.add(guest, arcname=".")

        cache = ("selected.so.1 (libc6) => /lib/selected.so.1\n"
                 "unrelated.so.1 (libc6) => /lib/unrelated.so.1")
        with mock.patch.object(projection, "docker_output", side_effect=["app", cache]), \
             mock.patch.object(projection, "runtime_packages", return_value={"app", "provider"}), \
             mock.patch.object(projection, "package_files",
                               side_effect=[{Path("/usr/lib/provider/selected")}, set()]):
            commands = projection.project_runtime("installer", set(), snapshot, self.root)
        self.assertEqual(commands, [])
        self.assertEqual((self.root / "lib/selected.so.1").resolve(),
                         self.root / "usr/lib/provider/selected")
        self.assertEqual((self.root / "lib/selected.so.1").read_text(), "selected")
        self.assertFalse(os.path.lexists(self.root / "lib/unrelated.so.1"))
        self.assertFalse(os.path.lexists(self.root / "etc/alternatives/unrelated"))

    def test_apt_passes_arguments_and_status(self):
        arguments = ["--simulate", "-o", "Example::Value=two words", "install", "jq"]
        with mock.patch.object(installer, "guest"), mock.patch.object(subprocess, "run",
                return_value=subprocess.CompletedProcess([], 100)) as run:
            self.assertEqual(installer.apt("installer", arguments), 100)
        cmd = run.call_args.args[0]
        self.assertEqual(cmd[-len(arguments):], arguments)
        self.assertIn("/usr/bin/apt", cmd)
        self.assertIn("installer", cmd)

    def test_installer_shell_opens_if_package_indexes_are_unavailable(self):
        failure = subprocess.CalledProcessError(100, "apt-get update")
        with mock.patch.object(installer, "ensure_indexes", side_effect=failure), \
             mock.patch.object(installer, "terminal_exec", return_value=7) as run, \
             contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(installer.installer_shell("installer"), 7)
        self.assertEqual(run.call_args.args[:3], ("installer", "/bin/sh", "-ec"))

    def test_shell_setup_is_idempotent(self):
        self.state.mkdir()
        existing = "# existing settings\n"
        rc = self.data / ".bashrc"
        rc.write_text(existing)
        bindir = cli.install_cli(self.state, SCRIPT)
        with mock.patch.object(Path, "home", return_value=self.data), \
             mock.patch.dict(os.environ, {"SHELL": "/bin/zsh", "ZDOTDIR": str(self.data)}), \
             contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as warnings:
            cli.setup_shell(bindir)
            cli.setup_shell(bindir)
        self.assertTrue(rc.read_text().startswith(existing))
        self.assertIn("a leading sudo is ignored for every command", warnings.getvalue())
        for config in (rc, self.data / ".zshrc"):
            contents = config.read_text()
            self.assertEqual(contents.count(str(bindir)), 1)
            self.assertEqual(contents.splitlines().count("alias apt=xapt"), 1)
            self.assertEqual(contents.splitlines().count("alias sudo=''"), 1)

    def test_pasted_commands_in_interactive_shells(self):
        env = {**self.env, "HOME": str(self.data), "ZDOTDIR": str(self.data),
               "SHELL": "/bin/bash", "PATH": os.defpath}
        subprocess.run([SCRIPT, "--setup"], env=env, check=True, capture_output=True)
        commands = "apt --xapt-help && sudo apt --xapt-help && sudo cd / && pwd"
        for shell, flags in (("bash", ["--noprofile"]), ("zsh", ["-d"])):
            with self.subTest(shell=shell):
                executable = shutil.which(shell, path=env["PATH"])
                if executable is None:
                    self.skipTest(f"{shell} is unavailable")
                result = subprocess.run([executable, *flags, "-ic", commands], env=env,
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.count("Usage: xapt"), 2)
                self.assertEqual(result.stdout.splitlines()[-1], "/")

    def test_setup_installs_a_standalone_cli(self):
        checkout = self.data / "checkout"
        shutil.copytree(SCRIPT.parent / "src", checkout / "src")
        shutil.copy2(SCRIPT, checkout / "xapt")
        env = {**self.env, "HOME": str(self.data), "ZDOTDIR": str(self.data)}
        subprocess.run([checkout / "xapt", "--setup"], env=env, check=True, capture_output=True)
        checkout.rename(self.data / "moved-checkout")

        installed = self.state / "bin/xapt"
        result = subprocess.run([installed, "--xapt-help"], cwd=self.data, env=env,
                                check=True, capture_output=True, text=True)
        self.assertIn("xapt install jq", result.stdout)
        subprocess.run([installed, "--setup"], cwd=self.data, env=env, check=True, capture_output=True)
        self.assertEqual((self.data / ".bashrc").read_text().count(str(installed.parent)), 1)

    def test_uninstall_from_installed_cli(self):
        zdot = self.data / "zsh"
        zdot.mkdir()
        self.env.update(HOME=str(self.data), ZDOTDIR=str(zdot), SHELL="/bin/zsh", PATH="")
        profile = self.data / "profile"
        original = b"# local settings\r\nalias sudo=''\n# no final newline"
        profile.write_bytes(original)
        bashrc = self.data / ".bashrc"
        bashrc.symlink_to(profile)
        self.cli("--setup", check=True)
        self.cli("--setup", check=True)
        for name in ("rootfs", ".next-runtime", "installer", ".installer-work"):
            tree = self.state / name
            tree.mkdir()
            (tree / "outside").symlink_to(profile)
        private = self.state / "script-bin"
        private.mkdir()
        (private / "sh").symlink_to(launchers.LINK)
        (self.state / "bin/jq").symlink_to(launchers.LINK)

        self.env["ZDOTDIR"] = str(self.data)
        subprocess.run([self.state / "bin/xapt", "--uninstall"], env=self.env, check=True,
                       capture_output=True)
        self.assertFalse(self.state.exists())
        self.assertTrue(bashrc.is_symlink())
        self.assertEqual(profile.read_bytes(), original)
        self.assertFalse((zdot / ".zshrc").exists())
        self.cli("--uninstall", check=True)
        self.assertFalse(self.state.exists())

    def test_uninstall_older_setup_preserves_unmanaged_files(self):
        self.env.update(HOME=str(self.data), ZDOTDIR=str(self.data), PATH="")
        self.state.mkdir()
        bindir = cli.install_cli(self.state, SCRIPT)
        (bindir / "mine").touch()
        (bindir / "mine-link").symlink_to("mine")
        (self.state / "notes").touch()
        export = 'export PATH="$PATH":' + shlex.quote(str(bindir))
        original = "alias sudo=''\n# my settings\n"
        bashrc = self.data / ".bashrc"
        bashrc.write_text(original + "\n" + export + "\nalias apt=xapt\n# later edit\n")
        zshrc = self.data / ".zshrc"
        zshrc.write_text("\n" + export + "\n# between setups\n\nalias apt=xapt\nalias sudo=''\n")

        self.cli("--uninstall", check=True)
        self.assertEqual(bashrc.read_text(), original + "# later edit\n")
        self.assertEqual(zshrc.read_text(), "# between setups\n")
        self.assertEqual({p.name for p in self.state.iterdir()}, {"bin", "notes"})
        self.assertEqual({p.name for p in bindir.iterdir()}, {"mine", "mine-link"})

    def test_uninstall_retries_private_docker_cleanup(self):
        self.env.update(HOME=str(self.data), ZDOTDIR=str(self.data))
        self.cli("--setup", check=True)
        bashrc = self.data / ".bashrc"
        (self.state / "installer-id").write_text("a" * 32)
        store = installer.legacy_volume(self.state)
        failure = subprocess.CalledProcessError(1, "docker volume rm")
        with mock.patch.object(installer, "docker_output", return_value="stale") as listing, \
             mock.patch.object(subprocess, "run", side_effect=[None, failure, None, None]) as run:
            with self.assertRaises(subprocess.CalledProcessError):
                cli.uninstall(self.state)
            self.assertEqual(installer.legacy_volume(self.state), store)
            self.assertTrue((self.state / "bin/xapt").exists())
            self.assertIn("alias apt=xapt", bashrc.read_text())
            with contextlib.redirect_stdout(io.StringIO()):
                cli.uninstall(self.state)
        listing.assert_called_with("ps", "-aq", "--filter", "label=org.xapt.store=" + store)
        self.assertEqual([call.args[0] for call in run.call_args_list],
                         [["docker", "rm", "-f", "stale"], ["docker", "volume", "rm", "--force", store]] * 2)
        self.assertFalse(self.state.exists())
        self.assertFalse(bashrc.exists())

    def test_lost_volume_rebuild_and_next_query_use_home_checkpoint(self):
        self.state.mkdir()
        bindir = cli.install_cli(self.state, SCRIPT)
        self.root.mkdir()
        generation = "b" * 32
        meta = self.root / META
        original = json.dumps({"image": installer.IMAGE, "generation": generation, "commands": ["old"]})
        meta.write_text(original)
        identity = self.state / "installer-id"
        identity.write_text("a" * 32)
        launchers.refresh(self.root, bindir)
        with mock.patch.object(checkpoint, "docker_output", return_value=""):
            with self.assertRaisesRegex(Error, "--rebuild"):
                transaction.transaction(self.state, ["list"])

        def snapshot(container, source, path):
            with tarfile.open(path, "w") as archive:
                if path.name == "current.tar":
                    entry = tarfile.TarInfo("./installed")
                    entry.size = 3
                    archive.addfile(entry, io.BytesIO(b"new"))

        with contextlib.ExitStack() as stack:
            def patch(module, name, **kwargs):
                return stack.enter_context(mock.patch.object(module, name, **kwargs))
            docker = patch(installer, "docker_output", side_effect=lambda cmd, *args: "c" if cmd == "run" else "")
            patch(subprocess, "run", return_value=subprocess.CompletedProcess([], 0))
            patch(checkpoint, "snapshot", side_effect=snapshot)
            patch(transaction, "installed_names", return_value=set())
            patch(transaction, "pinned_image", return_value=installer.IMAGE)
            patch(transaction, "project_runtime", return_value=["new"])
            apt = patch(transaction, "apt", side_effect=[100, 0, 0])
            restore = patch(checkpoint, "restore")
            self.assertEqual(transaction.transaction(self.state, ["--rebuild", "new"]), 100)
            self.assertEqual(meta.read_text(), original)
            self.assertTrue(identity.is_file())
            self.assertTrue((bindir / "old").is_symlink())
            self.assertEqual(transaction.transaction(self.state, ["--rebuild", "new"]), 0)
            apt.assert_called_with("c", ["install", "-y", "--", "new"])
            self.assertFalse(identity.exists())
            saved = json.loads(meta.read_text())
            directory = self.state / "installer" / saved["generation"]
            with tarfile.open(directory / "delta.tar") as archive:
                self.assertEqual(archive.extractfile("./installed").read(), b"new")
            self.assertEqual((directory / "removed").read_bytes(), b"")
            self.assertFalse((bindir / "old").is_symlink())
            self.assertTrue((bindir / "new").is_symlink())
            moved = self.data / "moved xapt"
            self.state.rename(moved)
            self.assertEqual(transaction.transaction(moved, ["list", "--installed"]), 0)
            restore.assert_called_once_with("c", installer.STORE)
            runs = [call.args for call in docker.call_args_list if call.args[0] == "run"]
            self.assertEqual(len(runs), 3)
            self.assertFalse(any("type=volume" in arg for run in runs for arg in run))
            moved_checkpoint = moved / "installer" / saved["generation"]
            self.assertIn(installer.mount(moved_checkpoint, installer.STORE, readonly=True)[1], runs[-1])
            self.assertFalse((moved / ".installer-work").exists())

    def test_legacy_import_preserves_files_across_docker_contexts(self):
        self.state.mkdir()
        identity = self.state / "installer-id"
        identity.write_text("a" * 32)
        generation = "b" * 32
        store = installer.legacy_volume(self.state)
        metadata = {"image": installer.IMAGE, "generation": generation}
        with mock.patch.object(checkpoint, "docker_output", return_value=store):
            mounts, saved = checkpoint.saved_mount(self.state, generation)
        self.assertIn(f"type=volume,source={store},target={installer.STORE},readonly", mounts)
        payload = {"delta.tar": b"tar-data", "removed": b"obsolete\0"}

        def copy(container, cmd, path, stdout):
            stdout.write(payload[Path(path).name])

        with mock.patch.object(checkpoint, "guest", side_effect=copy), \
             mock.patch.object(checkpoint, "restore") as restore, \
             transaction.installer_workspace(self.state) as work:
            ok = subprocess.CompletedProcess([], 0)
            missing = subprocess.CompletedProcess([], 1)
            with mock.patch.object(subprocess, "run", side_effect=[ok, missing]):
                with self.assertRaisesRegex(Error, "--rebuild"):
                    checkpoint.restore_saved("c", saved, work, self.state, metadata)
            self.assertTrue(identity.exists())
            self.assertFalse((self.state / "installer" / generation).exists())
            with mock.patch.object(subprocess, "run", return_value=ok):
                checkpoint.restore_saved("c", saved, work, self.state, metadata)
            restore.assert_called_once_with("c", installer.IO)
        self.assertFalse(identity.exists())
        with mock.patch.object(checkpoint, "docker_output", side_effect=AssertionError):
            mounts, saved = checkpoint.saved_mount(self.state, generation)
        self.assertEqual(saved, installer.STORE)
        directory = self.state / "installer" / generation
        self.assertEqual(mounts, installer.mount(directory, saved, readonly=True))
        self.assertEqual({p.name: p.read_bytes() for p in directory.iterdir()}, payload)

    def test_local_only_base_can_be_loaded_on_an_empty_engine(self):
        self.state.mkdir()
        image = "sha256:" + "c" * 64
        with transaction.installer_workspace(self.state) as work:
            def save(cmd, check, stdout):
                self.assertEqual(cmd, ["docker", "image", "save", image])
                stdout.write(b"saved image")
            with mock.patch.object(subprocess, "run", side_effect=save):
                installer.save_local_base(self.state, image, work)
            archive = installer.base_archive(self.state, image)
            self.assertEqual(archive.read_bytes(), b"saved image")
            with mock.patch.object(installer, "docker_output", side_effect=["", "c"]), \
                 mock.patch.object(subprocess, "run", side_effect=[subprocess.CompletedProcess([], 1),
                                                                  None, None]) as run:
                with installer.installer_container(image, self.state, [], work):
                    pass
            self.assertIn(mock.call(["docker", "image", "load", "-i", archive],
                                    check=True, stdout=subprocess.DEVNULL), run.call_args_list)

    def test_delta_keeps_modified_content_and_base_deletions(self):
        for name, contents in [("base", {"same": b"x", "change": b"a", "obsolete": b"c"}),
                               ("current", {"same": b"x", "change": b"b", "added": b"d"})]:
            with tarfile.open(self.data / name, "w") as archive:
                for filename, value in contents.items():
                    entry = tarfile.TarInfo("./" + filename)
                    entry.size = len(value)
                    archive.addfile(entry, io.BytesIO(value))
        checkpoint.make_delta(self.data / "base", self.data / "current", self.data)
        with tarfile.open(self.data / "delta.tar") as changed:
            self.assertEqual(set(checkpoint.members(changed)), {"change", "added"})
            self.assertEqual(changed.extractfile("./change").read(), b"b")
        self.assertEqual((self.data / "removed").read_bytes(), b"obsolete\0")

    def test_migrate_old_launchers_and_preserve_unmanaged_files(self):
        commands = self.root / "usr/bin"
        commands.mkdir(parents=True)
        for name in ("ls", "helper", "my-app"):
            (commands / name).touch(mode=0o755)
        self.package("coreutils", ["/usr/bin/ls"], automatic=True)
        self.package("helper", ["/usr/bin/helper"], automatic=True, arch="all")
        self.package("suite", ["/usr/bin/my-app"])
        bindir = cli.install_cli(self.state, SCRIPT)
        for name in ("ls", "helper", "my-app"):
            (bindir / name).symlink_to(launchers.LINK)
        (bindir / "mine").write_text("keep me")
        (bindir / "my-link").symlink_to("mine")
        launchers.refresh(self.root, bindir)
        self.assertEqual({p.name for p in bindir.iterdir()}, {"xapt", "my-app", "mine", "my-link"})
        self.assertEqual((bindir / "my-link").read_text(), "keep me")

    def test_env_script_can_use_automatic_interpreter(self):
        self.local_runtime(Path("/usr/bin/env"))
        self.copy_into_tree("/usr/bin/env", "/usr/bin/env")
        self.copy_into_tree("/bin/dash", "/usr/bin/private-interpreter")
        app = self.root / "usr/bin/app"
        app.write_text("#!/usr/bin/env -S private-interpreter -e\nprintf 'ok\\n'\n")
        app.chmod(0o755)
        self.package("base", ["/usr/bin/env", "/usr/bin/private-interpreter"], automatic=True)
        self.package("app", ["/usr/bin/app"])
        bindir = self.publish()
        result = self.run_native(bindir, "app")
        self.assertEqual((result.returncode, result.stdout), (0, "ok\n"), result.stderr)
        self.assertEqual({p.name for p in bindir.iterdir()}, {"xapt", "app"})


@unittest.skipUnless(os.environ.get("XAPT_LIVE") == "1", "set XAPT_LIVE=1 with a local Docker engine")
class DockerTest(unittest.TestCase):
    def test_install_run_remove(self):
        with tempfile.TemporaryDirectory() as tmp:
            env = {**os.environ, "XDG_DATA_HOME": tmp, "HOME": tmp, "ZDOTDIR": tmp,
                   "DOCKER_CONFIG": os.environ.get("DOCKER_CONFIG", str(Path.home() / ".docker"))}
            state = Path(tmp) / "xapt"
            subprocess.run([SCRIPT, "--setup"], env={**env, "HOME": tmp, "ZDOTDIR": tmp}, check=True)
            bindir = state / "bin"
            shell = ["bash", "--noprofile", "--rcfile", str(Path(tmp) / ".bashrc"), "-ic"]
            # Fail locally if an alias is missing, before reaching the system package manager.
            for name in ("apt", "sudo"):
                (Path(tmp) / name).symlink_to("/bin/false")
            shell_env = {**env, "HISTFILE": os.devnull,
                         "PATH": os.pathsep.join((str(bindir), tmp, env["PATH"]))}
            subprocess.run([*shell, "sudo apt install -y jq"], env=shell_env, check=True)
            self.assertEqual({p.name for p in bindir.iterdir()}, {"xapt", "jq"})
            self.assertFalse((state / "rootfs/usr/bin/apt").exists())
            self.assertFalse((state / "rootfs/var/lib/dpkg/status").exists())
            self.assertFalse((state / "rootfs/var/lib/apt/lists").exists())
            self.assertEqual({p.name for p in (state / "rootfs/usr/bin").iterdir()}, {"jq"})
            result = subprocess.check_output(["/bin/sh", "-c", "jq -n '6 * 7'"],
                                             env={**env, "PATH": str(bindir)}, text=True)
            self.assertEqual(result.strip(), "42")
            listing = subprocess.check_output([SCRIPT, "--libs", "jq"], env=env, text=True)
            for lib in ("libjq", "libc.so"):
                self.assertRegex(listing, re.escape(lib) + r"\S* => " + re.escape(tmp) + "/xapt/rootfs/")
            saved = (state / "rootfs" / META).read_bytes()
            archive = state / "installer" / json.loads(saved)["generation"] / "delta.tar"
            self.assertTrue(tarfile.is_tarfile(archive))
            self.assertFalse((state / "installer-id").exists())
            query = subprocess.check_output([SCRIPT, "list", "--installed"], env=env, text=True)
            self.assertIn("jq/", query)
            self.assertEqual((state / "rootfs" / META).read_bytes(), saved)
            # Open the saved installer, paste a recipe with a sudo pipeline,
            # then prove that a later container sees the package and keyring file.
            paste = """set -eu
test "$(id -u)" = 0
sudo apt install -y tree
printf 'shell fixture\n' | sudo tee /usr/share/keyrings/xapt-test-marker >/dev/null
exit 7
"""
            opened = subprocess.run([SCRIPT, "shell"], env=env, input=paste, text=True)
            self.assertEqual(opened.returncode, 7)
            verify = """set -eu
test "$(cat /usr/share/keyrings/xapt-test-marker)" = 'shell fixture'
sudo -- dpkg-query -W tree
bash --rcfile /run/xapt-shell/bashrc -ic 'test "$(type -t sudo)" = alias && sudo cd /tmp && test "$PWD" = /tmp'
"""
            subprocess.run([SCRIPT, "shell"], env=env, input=verify, text=True, check=True)
            self.assertIn("tree", subprocess.check_output([bindir / "tree", "--version"], text=True))
            self.assertFalse((state / "rootfs/run/xapt-shell").exists())
            self.assertFalse((state / "rootfs/usr/share/keyrings/xapt-test-marker").exists())
            failed = subprocess.run([SCRIPT, "install", "unavailable-xapt-test-pkg"], env=env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            self.assertEqual(failed.returncode, 100)
            self.assertEqual({p.name for p in bindir.iterdir()}, {"xapt", "jq", "tree"})
            subprocess.run([*shell, "apt remove -y jq tree"], env=shell_env, check=True)
            self.assertEqual({p.name for p in bindir.iterdir()}, {"xapt"})
            self.assertEqual({p.name for p in (state / "rootfs").iterdir()}, {META})
            subprocess.run([SCRIPT, "install", "-y", "jq"], env=env, check=True)
            subprocess.run([bindir / "xapt", "--uninstall"], env=env, check=True)
            self.assertFalse(state.exists())
            self.assertFalse((Path(tmp) / ".bashrc").exists())
