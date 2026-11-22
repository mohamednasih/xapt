"""Launch packaged scripts and binaries using their Debian interpreters."""
import os
from pathlib import Path
import re
import struct
import subprocess
import sys

from . import Error
from .launchers import script_bin
from .paths import inside


def elf_interpreter(path):
    # Read PT_INTERP directly, so the host needs no binutils installation.
    with path.open("rb") as stream:
        header = stream.read(64)
        if len(header) < 52 or header[:4] != b"\x7fELF" or header[4] not in (1, 2) or header[5] not in (1, 2):
            raise Error(f"invalid ELF header: {path}")
        endian = "<" if header[5] == 1 else ">"
        if header[4] == 1:
            table, = struct.unpack_from(endian + "I", header, 28)
            stride, count = struct.unpack_from(endian + "HH", header, 42)
            entry = struct.Struct(endian + "8I")
            offset_index, size_index = 1, 4
        else:
            if len(header) < 64:
                raise Error(f"truncated ELF header: {path}")
            table, = struct.unpack_from(endian + "Q", header, 32)
            stride, count = struct.unpack_from(endian + "HH", header, 54)
            entry = struct.Struct(endian + "II6Q")
            offset_index, size_index = 2, 5
        file_size = os.fstat(stream.fileno()).st_size
        if stride < entry.size or table + stride * count > file_size:
            raise Error(f"invalid ELF program headers: {path}")
        for index in range(count):
            stream.seek(table + index * stride)
            segment = entry.unpack(stream.read(entry.size))
            if segment[0] == 3:  # PT_INTERP
                offset, size = segment[offset_index], segment[size_index]
                if size < 2 or size > 4096 or offset + size > file_size:
                    raise Error(f"invalid ELF interpreter segment: {path}")
                stream.seek(offset)
                raw = stream.read(size)
                if not raw.startswith(b"/") or not raw.endswith(b"\0") or b"\0" in raw[:-1]:
                    raise Error(f"invalid ELF interpreter path: {path}")
                return os.fsdecode(raw[:-1])
    return None


def configured_dirs(root, config, seen):
    config = inside(root, config)
    if config in seen or not config.is_file():
        return
    seen.add(config)
    for line in config.read_text(errors="surrogateescape").splitlines():
        setting = line.partition("#")[0].strip()
        if setting.startswith("/"):
            yield inside(root, setting)
        elif setting.split(None, 1)[:1] == ["include"]:
            for pattern in setting.split()[1:]:
                path = Path(pattern)
                parent = inside(root, config.parent.relative_to(root) / path.parent)
                for match in sorted(parent.glob(path.name)):
                    yield from configured_dirs(root, match.relative_to(root), seen)


def library_dirs(root, loader):
    # Some images split /lib from /usr/lib, others alias them. Match the actual
    # loader to select the Debian multiarch tuple even on a multiarch system.
    bases = [inside(root, p) for p in ("lib", "usr/lib", "lib64", "usr/lib64", "lib32", "usr/lib32")]
    dirs = [loader.parent]
    for base in dict.fromkeys(bases):
        for link in base.glob("*-*/" + loader.name):
            if inside(root, link.relative_to(root)) == loader:
                dirs.extend(inside(root, b.relative_to(root) / link.parent.name) for b in bases)
    dirs.extend(configured_dirs(root, "etc/ld.so.conf", set()))
    dirs.extend(bases)
    paths = [str(p) for p in dict.fromkeys(dirs) if p.is_dir()]
    if any(":" in p or ";" in p for p in paths):
        raise Error("the xapt library path contains a dynamic loader path separator")
    return ":".join(paths)


def runtime_libraries(root, loader, path):
    runtime = [str(loader), "--inhibit-cache", "--library-path", library_dirs(root, loader)]
    listing = subprocess.run([*runtime, "--list", path], stdout=subprocess.PIPE, check=True)
    # Disabling the host cache still leaves glibc's compiled-in fallback dirs.
    # Check direct and transitive resolutions before starting the program.
    for line in os.fsdecode(listing.stdout).splitlines():
        match = re.match(r"^\s*(?:.*? => )?(/.*) \(0x[\da-fA-F]+\)$", line)
        if match and not Path(match.group(1)).resolve().is_relative_to(root):
            raise Error(f"{path.name} would load a host library: {match.group(1)}")
    return runtime, listing


def launch(root, path, argv, list_libs=False, depth=0):
    with path.open("rb") as stream:
        header = stream.read(256)
    if header.startswith(b"#!"):
        if depth >= 4:
            raise Error(f"recursive interpreter for {path}")
        fields = os.fsdecode(header.split(b"\n", 1)[0][2:]).strip().split(None, 1)
        if not fields or not fields[0].startswith("/"):
            raise Error(f"invalid interpreter in {path}")
        if fields[0] == "/usr/bin/env":
            # Let env resolve its arguments (including -S) using the packaged
            # interpreters first, including ones installed as dependencies.
            os.environ["PATH"] = str(script_bin(root)) + os.pathsep + os.environ.get("PATH", os.defpath)
        interpreter = inside(root, fields[0])
        return launch(root, interpreter, [*fields, str(path), *argv[1:]], list_libs, depth + 1)
    if not header.startswith(b"\x7fELF"):
        raise Error(f"unsupported executable format: {path}")
    interpreter = elf_interpreter(path)
    if interpreter is None:
        if list_libs:
            print(f"{path} has no ELF interpreter")
            return
        os.execv(path, argv)
    loader = inside(root, interpreter)
    if not loader.is_file():
        raise Error(f"missing ELF loader {interpreter} in {root}")
    runtime, listing = runtime_libraries(root, loader, path)
    if list_libs:
        sys.stdout.buffer.write(listing.stdout)
        return
    os.execv(loader, [*runtime, "--argv0", argv[0], str(path), *argv[1:]])
