"""Coordinate installer checkpoints and publication of the matching host runtime."""
import ctypes
from contextlib import contextmanager
import json
import os
import shutil
import subprocess
import uuid

from . import Error, checkpoint
from .installer import (
    IMAGE, IO, STORE, apt, apt_inputs, installer_container, installer_shell,
    mount, pinned_image, save_local_base,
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


@contextmanager
def installer_workspace(state):
    # The state lock is held. Reclaim scratch archives from interrupted runs.
    work = state / ".installer-work"
    if work.exists():
        shutil.rmtree(work)
    work.mkdir(mode=0o700)
    try:
        yield work
    finally:
        shutil.rmtree(work)


def publish_runtime(container, base_packages, work, stage, root, image):
    commands = project_runtime(container, base_packages, work / "current.tar", stage)
    bindir = root.parent / "bin"
    for name in commands:
        check_link(bindir / name)

    generation = uuid.uuid4().hex
    metadata = {"image": image, "generation": generation, "commands": commands}
    (stage / META).write_text(json.dumps(metadata))
    save_local_base(root.parent, image, work)
    checkpoint.save(work, root.parent, generation)
    try:
        swap_tree(stage, root)
    except OSError:
        shutil.rmtree(root.parent / "installer" / generation)
        raise
    (root.parent / "installer-id").unlink(missing_ok=True)
    refresh(root, bindir)
    checkpoint.prune(root.parent, generation)


def transaction(state, args):
    root = state / "rootfs"
    metadata = root / META
    legacy = root.is_dir() and not metadata.exists()
    previous = json.loads(metadata.read_text()) if metadata.exists() else {}
    rebuild = bool(args and args[0] == "--rebuild")
    if rebuild:
        if len(args) < 2 or any(not name or name.startswith("-") for name in args[1:]):
            raise Error("usage: xapt --rebuild PACKAGE [PACKAGE ...]")
        if not previous:
            raise Error("there is no recorded installer to rebuild; use xapt install PACKAGE")
        if checkpoint.home_checkpoint(state, previous["generation"]):
            raise Error("the home-directory checkpoint is available; use xapt install PACKAGE")
        args = ["install", "-y", "--", *args[1:]]
    image = IMAGE if rebuild else previous.get("image", IMAGE)
    mounts, forwarded = apt_inputs(args or [])
    saved = None
    if previous and not rebuild:
        checkpoint_mount, saved = checkpoint.saved_mount(state, previous["generation"])
        mounts.extend(checkpoint_mount)
        if saved == STORE:
            # A killed publisher may have left an unreferenced archive using home quota.
            checkpoint.prune(state, previous["generation"])
    if legacy:
        mounts.extend(mount(root, "/run/xapt-legacy", readonly=True))

    stage = state / ".next-runtime"
    with installer_workspace(state) as work:
        with installer_container(image, state, mounts, work) as container:
            discard_tree(stage, image)
            if saved and args and args[0] in ("list", "show", "search", "depends", "rdepends", "policy"):
                checkpoint.restore_saved(container, saved, work, state, previous)
                refresh(root, state / "bin")
                return apt(container, forwarded)

            pinned = pinned_image(container)
            base_packages = installed_names(container)
            base = work / "base.tar"
            current = work / "current.tar"
            checkpoint.snapshot(container, "/", base)
            if saved:
                checkpoint.restore_saved(container, saved, work, state, previous)
            elif legacy:
                checkpoint.snapshot(container, "/run/xapt-legacy", current)
                checkpoint.make_delta(base, current, work)
                checkpoint.restore(container, IO)

            result = 0
            if args == ["shell"]:
                result = installer_shell(container)
            elif args is not None:
                result = apt(container, forwarded)
                if rebuild and result:
                    return result

            checkpoint.snapshot(container, "/", current)
            checkpoint.make_delta(base, current, work)
            base.unlink()
            stage.mkdir()
            try:
                publish_runtime(container, base_packages, work, stage, root, pinned)
            finally:
                discard_tree(stage, image)
            return result
