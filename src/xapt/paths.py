"""Resolve paths inside the Debian package tree."""
import os
from pathlib import Path

from . import Error


COMMAND_DIRS = ("usr/bin", "usr/sbin", "usr/games", "bin", "sbin")
META = ".xapt-runtime.json"


def inside(root, path, links_seen=None, archive_links=None):
    """Resolve Unix links (including absolute links) as the package filesystem would."""
    parts = list(reversed(Path(path).parts))
    current = root
    links = 0
    while parts:
        part = parts.pop()
        if part == "/":
            current = root
        elif part == "..":
            if current != root:
                current = current.parent
        else:
            current /= part
            if archive_links is None:
                target = current.readlink() if current.is_symlink() else None
            else:
                target = archive_links.get(current)
            if target is not None:
                links += 1
                if links > 40:
                    raise Error(f"too many symbolic links resolving {path}")
                if links_seen is not None:
                    links_seen.add(current)
                current = current.parent
                parts.extend(reversed(target.parts))
    return current


def command_path(root, name):
    if not name or name in (".", "..") or "/" in name:
        raise Error(f"expected a command name, got {name!r}")
    for directory in COMMAND_DIRS:
        path = inside(root, Path(directory) / name)
        if path.is_file() and os.access(path, os.X_OK):
            return path
    raise Error(f"command is not installed: {name}")
