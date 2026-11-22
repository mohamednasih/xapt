"""Save and restore installer changes relative to the base image."""
import os
import re
import subprocess
import tarfile
import uuid

from . import Error
from .installer import IO, STORE, guest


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


def saved_checkpoint(container, store, generation):
    if not re.fullmatch("[0-9a-f]{32}", generation):
        raise Error("invalid installer checkpoint")
    saved = STORE + "/" + generation
    if subprocess.run(["docker", "exec", container, "test", "-f", saved + "/delta.tar"]).returncode:
        raise Error(f"missing installer checkpoint in Docker volume {store}; check the Docker context")
    return saved


def restore(container, directory):
    guest(container, "sh", "-ec",
          'cd /; xargs -0 -r rm -rf -- < "$1/removed"; '
          'tar --xattrs --numeric-owner -xpf "$1/delta.tar"', "xapt", directory)


def save(container):
    generation = uuid.uuid4().hex
    guest(container, "sh", "-ec",
          'mkdir "$1/$2"; cp "$3/delta.tar" "$3/removed" "$1/$2/"',
          "xapt", STORE, generation, IO)
    return generation


def prune(container, generation):
    """Remove obsolete checkpoints only after publication of the new runtime."""
    guest(container, "find", STORE, "-mindepth", "1", "-maxdepth", "1",
          "-type", "d", "-regextype", "posix-extended", "-regex", ".*/[0-9a-f]{32}",
          "!", "-name", generation, "-exec", "rm", "-rf", "--", "{}", "+")
