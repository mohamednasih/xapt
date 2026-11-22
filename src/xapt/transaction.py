"""Coordinate installer checkpoints and publication of the matching host runtime."""
import ctypes
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

from . import checkpoint
from .installer import (
    IMAGE, IO, apt, apt_inputs, installer_container, installer_shell,
    mount, pinned_image, volume_name,
)
from .launchers import check_link, refresh
from .paths import META
from .projection import installed_names, project_runtime


def swap_tree(stage, root):
    if not root.exists():
        stage.rename(root)
        return
    # Linux renameat2 switches both directory entries in one operation. Readers
    # and interrupted installations always have a complete active generation.
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.renameat2(-100, os.fsencode(stage), -100, os.fsencode(root), 2):
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err), str(root))


def discard_tree(path, image):
    if path.is_dir():
        try:
            shutil.rmtree(path)
        except PermissionError:
            # Older rootfs trees can contain directories owned by container UIDs.
            subprocess.run(["docker", "run", "--rm", *mount(path, "/cleanup"), image, "find",
                            "/cleanup", "-mindepth", "1", "-delete"], check=True)
            path.rmdir()


def publish_runtime(container, base_packages, current, stage, root, image):
    commands = project_runtime(container, base_packages, current, stage)
    bindir = root.parent / "bin"
    for name in commands:
        check_link(bindir / name)

    generation = checkpoint.save(container)
    metadata = {"image": image, "generation": generation, "commands": commands}
    (stage / META).write_text(json.dumps(metadata))
    swap_tree(stage, root)
    refresh(root, bindir)
    checkpoint.prune(container, generation)


def transaction(state, args):
    root = state / "rootfs"
    metadata = root / META
    legacy = root.is_dir() and not metadata.exists()
    previous = json.loads(metadata.read_text()) if metadata.exists() else {}
    image = previous.get("image", IMAGE)
    store = volume_name(state)
    mounts, forwarded = apt_inputs(args or [])
    if legacy:
        mounts.extend(mount(root, "/run/xapt-legacy", readonly=True))

    stage = state / ".next-runtime"
    with tempfile.TemporaryDirectory(prefix="xapt-") as temporary:
        work = Path(temporary)
        with installer_container(image, store, mounts, work) as container:
            discard_tree(stage, image)
            saved = None
            if previous:
                saved = checkpoint.saved_checkpoint(container, store, previous["generation"])
                if args and args[0] in ("list", "show", "search", "depends", "rdepends", "policy"):
                    checkpoint.restore(container, saved)
                    refresh(root, state / "bin")
                    return apt(container, forwarded)

            pinned = pinned_image(container)
            base_packages = installed_names(container)
            base = work / "base.tar"
            current = work / "current.tar"
            checkpoint.snapshot(container, "/", base)
            if saved:
                checkpoint.restore(container, saved)
            elif legacy:
                checkpoint.snapshot(container, "/run/xapt-legacy", current)
                checkpoint.make_delta(base, current, work)
                checkpoint.restore(container, IO)

            result = 0
            if args == ["shell"]:
                result = installer_shell(container)
            elif args is not None:
                result = apt(container, forwarded)

            checkpoint.snapshot(container, "/", current)
            checkpoint.make_delta(base, current, work)
            base.unlink()
            stage.mkdir()
            try:
                publish_runtime(container, base_packages, current, stage, root, pinned)
            finally:
                discard_tree(stage, image)
            return result
