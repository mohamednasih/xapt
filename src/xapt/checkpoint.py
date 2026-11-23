"""Save and restore installer changes relative to the base image."""
import os
import re
import shutil
import subprocess
import tarfile

from . import Error
from .installer import IO, STORE, docker_output, guest, legacy_volume, mount, save_local_base


TRANSIENT = ("dev", "proc", "sys", "run", "tmp", ".dockerenv", "etc/hosts",
             "etc/hostname", "etc/resolv.conf")


def snapshot(container, source, archive):
    # Skip kernel filesystems and Docker's per-container network files.
    excludes = ["--exclude=./" + path for path in TRANSIENT]
    with archive.open("wb") as output:
        guest(container, "tar", "--xattrs", "--one-file-system", *excludes, "-C", source,
              "-cpf", "-", ".", stdout=output)


def members(archive):
    return {m.name.removeprefix("./"): m for m in archive if m.name not in (".", "./")}


def same_member(old_tar, old, new_tar, new):
    def xattrs(member):
        return {k: v for k, v in member.pax_headers.items() if ".xattr." in k}

    if old is None or (old.type, old.mode, old.uid, old.gid, old.linkname) != (
            new.type, new.mode, new.uid, new.gid, new.linkname):
        return False
    if xattrs(old) != xattrs(new):
        return False
    if not new.isreg():
        return True
    if old.size != new.size or old.mtime != new.mtime:
        return False
    with old_tar.extractfile(old) as a, new_tar.extractfile(new) as b:
        while True:
            block = a.read(1024 * 1024)
            if block != b.read(1024 * 1024):
                return False
            if not block:
                return True


def make_delta(base_path, current_path, work):
    """A single replacement checkpoint relative to the pinned Debian image."""
    with tarfile.open(base_path) as base, tarfile.open(current_path) as current:
        original = members(base)
        installed = members(current)
        removed = original.keys() - installed.keys()
        replaced = {name for name in original.keys() & installed.keys()
                    if original[name].type != installed[name].type}
        with (work / "removed").open("wb") as output:
            for name in sorted(removed | replaced, key=lambda s: s.count("/"), reverse=True):
                output.write(os.fsencode(name) + b"\0")
        with tarfile.open(work / "delta.tar", "w") as delta:
            for name, entry in installed.items():
                if same_member(base, original.get(name), current, entry):
                    continue
                if entry.isreg():
                    with current.extractfile(entry) as source:
                        delta.addfile(entry, source)
                else:
                    delta.addfile(entry)


FILES = ("delta.tar", "removed")
MISSING = ("the saved installer checkpoint is unavailable. Restore it from backup or run "
           "xapt --rebuild PACKAGE... with the packages to reinstall")


def home_checkpoint(state, generation):
    if not re.fullmatch("[0-9a-f]{32}", generation):
        raise Error("invalid installer checkpoint")
    directory = state / "installer" / generation
    if all((directory / name).is_file() for name in FILES):
        return directory
    return None


def saved_mount(state, generation):
    directory = home_checkpoint(state, generation)
    if directory is not None:
        return mount(directory, STORE, readonly=True), STORE
    if (state / "installer" / generation).exists():
        raise Error(MISSING)

    store = legacy_volume(state)
    if store is None:
        raise Error(MISSING)
    # Mounting a missing named volume would create an empty one on this engine.
    volumes = docker_output("volume", "ls", "-q", "--filter", "name=" + store)
    if store not in volumes.splitlines():
        raise Error(f"legacy volume {store} was not found on this Docker engine; " + MISSING)
    return ["--mount", f"type=volume,source={store},target={STORE},readonly"], STORE + "/" + generation


def save(work, state, generation):
    # Finish both files before a single rename makes this checkpoint available.
    directory = state / "installer"
    directory.mkdir(mode=0o700, exist_ok=True)
    pending = work / "checkpoint"
    pending.mkdir(mode=0o700)
    for name in FILES:
        (work / name).rename(pending / name)
    pending.rename(directory / generation)


def restore_saved(container, saved, work, state, metadata):
    if saved == STORE:
        restore(container, saved)
        return

    # Restore the imported bytes before committing the home copy and retiring the legacy ID.
    for name in FILES:
        source = saved + "/" + name
        found = subprocess.run(["docker", "exec", container, "test", "-f", source])
        if found.returncode == 1:
            raise Error("legacy Docker volume is missing its checkpoint; " + MISSING)
        found.check_returncode()
        with (work / name).open("wb") as output:
            guest(container, "cat", source, stdout=output)
    restore(container, IO)
    save_local_base(state, metadata["image"], work)
    save(work, state, metadata["generation"])
    (state / "installer-id").unlink(missing_ok=True)


def restore(container, directory):
    guest(container, "sh", "-ec",
          'cd /; xargs -0 -r rm -rf -- < "$1/removed"; '
          'tar --xattrs --numeric-owner -xpf "$1/delta.tar"', "xapt", directory)


def prune(state, generation):
    """Remove obsolete checkpoints only after publication of the new runtime."""
    for entry in (state / "installer").iterdir():
        if entry.name != generation and re.fullmatch("[0-9a-f]{32}", entry.name) and entry.is_dir():
            shutil.rmtree(entry)
