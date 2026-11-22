"""Dispatch xapt commands and install a standalone copy of the CLI."""
import fcntl
import os
from pathlib import Path
import pwd
import shlex
import shutil
import subprocess
import sys
import tempfile
import zipapp
import zipfile

from . import Error
from .launchers import ensure_link, refresh
from .paths import META, command_path
from .runtime import launch
from .transaction import transaction


HELP = """Usage: xapt [APT arguments ...]
       xapt shell            Open the Debian installer; type exit to save changes
       xapt --setup          Install xapt and configure PATH and shell aliases
       xapt --libs COMMAND   Show how a native command's libraries resolve
       xapt --xapt-help      Show this help

Requires Linux, Python 3.9+ and access to a local Docker engine for APT.
Run ./xapt --setup once, then open a new Bash or Zsh shell. Other shells can
append the printed launcher directory to PATH. In configured interactive shells,
apt runs xapt and a leading sudo is ignored for every command.
Only tools from manually installed packages get public launchers.
Docker keeps APT's changes in a private volume. The published tools and runtime
libraries in your home directory run independently of the installer container.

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


def setup_shell(bindir):
    lines = [
        'export PATH="$PATH":' + shlex.quote(str(bindir)),
        "alias apt=xapt",
        "alias sudo=''",
    ]
    print("Warning: in shells configured by xapt, apt runs xapt and a leading sudo is ignored "
          "for every command. Use command sudo to invoke sudo explicitly.", file=sys.stderr)
    configs = [Path.home() / ".bashrc"]
    shells = (pwd.getpwuid(os.getuid()).pw_shell, os.environ.get("SHELL", ""))
    if shutil.which("zsh") or any(Path(shell).name == "zsh" for shell in shells):
        configs.append(Path(os.environ.get("ZDOTDIR") or Path.home()) / ".zshrc")
    for config in configs:
        with config.open("a+", encoding="utf-8", errors="surrogateescape") as stream:
            stream.seek(0)
            existing = stream.read().splitlines()
            missing = [line for line in lines if line not in existing]
            if missing:
                stream.write("\n" + "\n".join(missing) + "\n")
    print("Open a new shell, or run these lines in the current one:")
    print(*lines, sep="\n")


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
    root = state / "rootfs"
    if args[:1] == ["--libs"]:
        if len(args) != 2:
            raise Error("usage: xapt --libs COMMAND")
        launch(root, command_path(root, args[1]), [args[1]], list_libs=True)
        return 0
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    with (state / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        bindir = install_cli(state, executable)
        if args == ["--setup"]:
            if root.is_dir():
                if not (root / META).exists():
                    transaction(state, None)
                refresh(root, bindir)
            setup_shell(bindir)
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
