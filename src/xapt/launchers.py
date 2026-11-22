"""Maintain public command links and the private interpreter search path."""
import fcntl
import json
import os

from . import Error
from .paths import COMMAND_DIRS, META, inside


LINK = "../xapt"


def check_link(path):
    if os.path.lexists(path) and not (path.is_symlink() and os.readlink(path) == LINK):
        raise Error(f"launcher path is already in use: {path}")


def ensure_link(path):
    check_link(path)
    if not path.is_symlink():
        path.symlink_to(LINK)


def package_records(path):
    """Read the single-line fields used by APT's and dpkg's control files."""
    for paragraph in path.read_text(errors="surrogateescape").split("\n\n"):
        fields = dict(line.split(": ", 1) for line in paragraph.splitlines()
                      if line and not line[0].isspace() and ": " in line)
        if "Package" in fields:
            yield fields


def manual_package_files(root):
    automatic = {}
    extended = root / "var/lib/apt/extended_states"
    if extended.exists():
        for record in package_records(extended):
            if record.get("Auto-Installed") == "1":
                automatic.setdefault(record["Package"], set()).add(record.get("Architecture", ""))

    dpkg = root / "var/lib/dpkg"
    files = set()
    for record in package_records(dpkg / "status"):
        if record["Status"].split()[1:] != ["ok", "installed"]:
            continue
        name, arch = record["Package"], record["Architecture"]
        auto_arches = automatic.get(name, set())
        # APT records architecture-independent packages under the native arch.
        if arch in auto_arches or "" in auto_arches or (arch == "all" and auto_arches):
            continue
        manifest = dpkg / "info" / (name + ":" + arch + ".list")
        if not manifest.is_file():
            manifest = dpkg / "info" / (name + ".list")
        if manifest.is_file():
            files.update(manifest.read_text(errors="surrogateescape").splitlines())
    return files


def command_names(root, owned_files=None):
    desired = {"xapt"}
    for prefix in COMMAND_DIRS:
        directory = inside(root, prefix)
        if not directory.is_dir():
            continue
        for entry in directory.iterdir():
            target = inside(root, entry.relative_to(root))
            # Also expose alternatives whose implementation belongs to a
            # selected package, even when the post-install script made the link.
            if (owned_files is not None and f"/{prefix}/{entry.name}" not in owned_files
                    and "/" + str(target.relative_to(root)) not in owned_files):
                continue
            if target.is_file() and os.access(target, os.X_OK):
                desired.add(entry.name)
    return desired


def sync_links(bindir, desired):
    for name in sorted(desired):
        ensure_link(bindir / name)
    for entry in bindir.iterdir():
        if entry.name not in desired and entry.is_symlink() and os.readlink(entry) == LINK:
            entry.unlink()


def refresh(root, bindir):
    if (root / META).exists():
        sync_links(bindir, {"xapt", *json.loads((root / META).read_text())["commands"]})
    else:
        sync_links(bindir, command_names(root, manual_package_files(root)))


def script_bin(root):
    # Build this private search path only when a packaged env script needs it.
    # The public PATH never includes it. Use the installation lock while reading
    # the package tree and reconciling links for simultaneous script launches.
    with (root.parent / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        directory = root.parent / "script-bin"
        directory.mkdir(exist_ok=True)
        sync_links(directory, command_names(root))
    return directory
