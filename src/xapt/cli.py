"""Dispatch xapt commands and install a standalone copy of the CLI."""
import errno
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipapp
import zipfile

from . import Error
from .installer import IMAGE, remove_installer
from .launchers import ensure_link, refresh, sync_links
from .paths import META, command_path, state_lock
from .runtime import launch
from .shell import RECORD, remove_shell, setup_shell
from .transaction import discard_tree, transaction


HELP = """Usage: xapt [APT arguments ...]
       xapt shell            Open the Debian installer; type exit to save changes
       xapt --setup          Install xapt and configure PATH and shell aliases
       xapt --uninstall      Delete xapt, all its packages and its shell settings
       xapt --rebuild PKG... Reinstall named packages after losing a checkpoint
       xapt --libs COMMAND   Show how a native command's libraries resolve
       xapt --xapt-help      Show this help

Requires Linux, Python 3.9+ and access to a local Docker engine for APT.
Run ./xapt --setup once, then open a new Bash or Zsh shell. Other shells can
append the printed launcher directory to PATH. In configured interactive shells,
apt runs xapt and a leading sudo is ignored for every command.
Only tools from manually installed packages get public launchers.
xapt keeps APT's changes and the published tools together under ~/.local/share/xapt
(or $XDG_DATA_HOME/xapt). Docker runs a temporary installer for APT.

    xapt install jq
    jq -n '6 * 7'
    xapt --libs jq
    xapt remove jq

Commands run in the host filesystem. Programs that require services or data
at fixed system paths may need application-specific configuration."""


def state_dir():
    return (Path(os.environ.get("XDG_DATA_HOME") or Path.home() / ".local/share") / "xapt").resolve()


def install_cli(state, executable):
    bindir = state / "bin"
    bindir.mkdir(exist_ok=True)
    target = state / "xapt"
    if executable != target:
        with tempfile.NamedTemporaryFile(dir=state, delete=False) as tmp:
            temp = Path(tmp.name)
            try:
                if zipfile.is_zipfile(executable):
                    with executable.open("rb") as source:
                        shutil.copyfileobj(source, tmp)
                else:
                    zipapp.create_archive(
                        executable.parent / "src", target=tmp,
                        interpreter="/usr/bin/python3 -I", main="xapt.cli:run",
                        filter=lambda path: path.suffix == ".py",
                    )
                tmp.flush()
                temp.chmod(0o755)
                temp.replace(target)
            finally:
                temp.unlink(missing_ok=True)
    ensure_link(bindir / "xapt")
    return bindir


def remove_empty_dir(path):
    try:
        path.rmdir()
    except OSError as exc:
        if exc.errno != errno.ENOTEMPTY:
            raise


def uninstall(state):
    target = state / "xapt"
    if not ((target.is_file() and zipfile.is_zipfile(target))
            or (state / "installer-id").is_file() or (state / RECORD).is_file()):
        print("xapt is already uninstalled.")
        return
    with state_lock(state):
        if target.exists() and not zipfile.is_zipfile(target):
            raise Error(f"expected an installed xapt archive at {target}")
        # Keep the identity and CLI available for a retry if Docker is offline.
        remove_installer(state)
        remove_shell(state / "bin")
        for name in ("rootfs", ".next-runtime", "installer", ".installer-work"):
            path = state / name
            if path.is_symlink():
                path.unlink()
            else:
                discard_tree(path, IMAGE)
        for name in ("bin", "script-bin"):
            path = state / name
            if path.is_symlink():
                path.unlink()
            elif path.is_dir():
                sync_links(path, set())
                remove_empty_dir(path)
        for name in (RECORD, "installer-id.new", "installer-id", "xapt", "lock"):
            (state / name).unlink(missing_ok=True)
        remove_empty_dir(state)
    print("Uninstalled xapt. Open a new terminal to reload your shell settings.")


def main():
    name = Path(sys.argv[0]).name
    args = sys.argv[1:]
    executable = Path(sys.argv[0]).resolve()
    if name != "xapt":
        root = executable.parent / "rootfs"
        launch(root, command_path(root, name), sys.argv)
        return 0
    if args == ["--xapt-help"]:
        print(HELP)
        return 0
    state = state_dir()
    if args[:1] == ["--uninstall"]:
        if len(args) != 1:
            raise Error("usage: xapt --uninstall")
        uninstall(state)
        return 0
    root = state / "rootfs"
    if args[:1] == ["--libs"]:
        if len(args) != 2:
            raise Error("usage: xapt --libs COMMAND")
        launch(root, command_path(root, args[1]), [args[1]], list_libs=True)
        return 0
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    with state_lock(state):
        legacy_setup = args == ["--setup"] and (state / "xapt").exists()
        bindir = install_cli(state, executable)
        if args == ["--setup"]:
            if root.is_dir():
                if not (root / META).exists():
                    transaction(state, None)
                refresh(root, bindir)
            setup_shell(bindir, legacy=legacy_setup)
            return 0
        return transaction(state, args)


def run():
    try:
        status = main()
    except subprocess.CalledProcessError as exc:
        status = exc.returncode
    except (Error, OSError) as exc:
        sys.exit(f"xapt: {exc}")
    except KeyboardInterrupt:
        sys.exit(130)
    sys.exit(128 - status if status < 0 else status)
