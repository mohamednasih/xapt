"""Build the host runtime from the packages selected in the installer."""
import os
from pathlib import Path
import re
import shutil
import tarfile

from .checkpoint import members
from .installer import docker_output
from .paths import COMMAND_DIRS, command_path, inside
from .runtime import elf_interpreter, runtime_libraries


GUEST_ROOT = Path("/")
GUEST_COMMAND_DIRS = {GUEST_ROOT / name for name in COMMAND_DIRS}


def installed_names(container):
    listing = docker_output("exec", container, "dpkg-query", "-W", "-f",
                            "${db:Status-Status} ${Package}:${Architecture}\n")
    return {line.removeprefix("installed ") for line in listing.splitlines() if line.startswith("installed ")}


def runtime_packages(container, base_packages, manual):
    if not manual:
        return set()
    installed = installed_names(container)
    # Scripts can have an implicit dependency on Debian's native C runtime.
    dependencies = docker_output("exec", container, "apt-cache", "depends", "--installed", "--recurse",
                                 "--no-recommends", "--no-suggests", "--no-conflicts", "--no-breaks",
                                 "--no-replaces", "--no-enhances", *manual, "libc6")
    # APT can list alternative or provided names that have no files of their own.
    # Match the graph against dpkg's installed packages before asking for file lists.
    wanted = set(dependencies.splitlines()) | set(manual)
    return (installed - base_packages) | {
        package for package in installed if package in wanted or package.partition(":")[0] in wanted
    }


def package_files(container, packages):
    if not packages:
        return set()
    listing = docker_output("exec", container, "dpkg-query", "-L", *sorted(packages))
    return {Path(line) for line in listing.splitlines() if line.startswith("/")}


def cached_library_paths(container):
    listing = docker_output("exec", container, "/sbin/ldconfig", "-p")
    for line in listing.splitlines():
        path = line.partition(" => ")[2]
        if path.startswith("/"):
            yield Path(path)


def public_commands(entries, symlinks, owned):
    owned_targets = {inside(GUEST_ROOT, path, archive_links=symlinks) for path in owned}
    for path in entries:
        if path.parent not in GUEST_COMMAND_DIRS:
            continue
        target = inside(GUEST_ROOT, path, archive_links=symlinks)
        entry = entries.get(target)
        if (target in owned_targets and entry and entry.mode & 0o111
                and (entry.isreg() or entry.islnk())):
            yield path


def interpreter_paths(executable):
    with executable.open("rb") as stream:
        header = stream.read(256)
    if header.startswith(b"\x7fELF"):
        interpreter = elf_interpreter(executable)
        if interpreter:
            yield Path(interpreter)
    elif header.startswith(b"#!"):
        fields = os.fsdecode(header[2:].split(b"\n", 1)[0]).strip().split()
        if fields and fields[0].startswith("/"):
            yield Path(fields[0])
            if fields[0] == "/usr/bin/env":
                for word in fields[1:]:
                    if re.fullmatch(r"[\w.+-]+", word) and not word.startswith("-"):
                        yield from (directory / word for directory in GUEST_COMMAND_DIRS)
                        break


def extract_runtime(archive, entries, symlinks, paths, stage, library_paths):
    copied = set()
    links = set()
    while paths:
        source = inside(GUEST_ROOT, paths.pop(), links, symlinks)
        entry = entries.get(source)
        if source in copied or entry is None:
            continue
        copied.add(source)
        dest = stage / source.relative_to(GUEST_ROOT)
        if entry.isdir():
            dest.mkdir(parents=True, exist_ok=True)
        elif entry.isreg() or entry.islnk():
            dest.parent.mkdir(parents=True, exist_ok=True)
            with archive.extractfile(entry) as incoming, dest.open("wb") as outgoing:
                shutil.copyfileobj(incoming, outgoing)
            dest.chmod(entry.mode & 0o777)
            if entry.mode & 0o111:
                paths.update(interpreter_paths(dest))

    # ldconfig and update-alternatives can create library names absent from
    # dpkg's file lists. Keep their link chains when the provider was copied.
    for path in library_paths:
        chain = set()
        if inside(GUEST_ROOT, path, chain, symlinks) in copied:
            links.update(chain)

    for link in links:
        target = stage / link.relative_to(GUEST_ROOT)
        target.parent.mkdir(parents=True, exist_ok=True)
        destination = symlinks[link]
        if destination.is_absolute():
            destination = os.path.relpath(stage / destination.relative_to(GUEST_ROOT), target.parent)
        target.symlink_to(destination)


def project_runtime(container, base_packages, current, stage):
    """Extract the selected runtime and verify its commands before publication."""
    manual = docker_output("exec", container, "apt-mark", "showmanual").splitlines()
    if not manual:
        return []
    paths = package_files(container, runtime_packages(container, base_packages, manual))
    owned = package_files(container, manual)

    with tarfile.open(current) as archive:
        entries = {GUEST_ROOT / name: entry for name, entry in members(archive).items()}
        symlinks = {p: Path(entry.linkname) for p, entry in entries.items() if entry.issym()}
        command_paths = set(public_commands(entries, symlinks, owned))
        paths.update(command_paths)
        paths.update(p for p in entries if p == Path("/etc/ld.so.conf") or p.parent == Path("/etc/ld.so.conf.d"))
        library_paths = cached_library_paths(container) if Path("/etc/ld.so.cache") in entries else ()
        extract_runtime(archive, entries, symlinks, paths, stage, library_paths)

    commands = sorted({path.name for path in command_paths})
    for name in commands:
        path = command_path(stage, name)
        with path.open("rb") as stream:
            if stream.read(4) != b"\x7fELF":
                continue
        interpreter = elf_interpreter(path)
        if interpreter:
            runtime_libraries(stage, inside(stage, interpreter), path)
    return commands
