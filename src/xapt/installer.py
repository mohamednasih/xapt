"""Run APT and interactive shells inside the Docker installer."""
from contextlib import contextmanager
import csv
import io
import json
from pathlib import Path
import re
import subprocess
import sys

from . import Error


IMAGE = "debian:bookworm-slim"
# Keep Docker mounts under /run so snapshots exclude them.
STORE = "/run/xapt-store"
IO = "/run/xapt-io"


def mount(source, target, readonly=False):
    data = io.StringIO()
    fields = ["type=bind", f"source={source}", f"target={target}"]
    csv.writer(data).writerow(fields + (["readonly"] if readonly else []))
    return ["--mount", data.getvalue().rstrip("\r\n")]


def legacy_volume(state):
    identity = state / "installer-id"
    if not identity.exists():
        return None
    token = identity.read_text().strip()
    if not re.fullmatch("[0-9a-f]{32}", token):
        raise Error("invalid xapt installer identity")
    return "xapt-" + token


def docker_output(*args):
    return subprocess.check_output(["docker", *args], text=True).strip()


def guest(container, *args, **options):
    return subprocess.run(["docker", "exec", container, *args], check=True, **options)


def remove_installer_containers(label):
    # The caller holds the state lock, so any surviving installer is stale.
    existing = docker_output("ps", "-aq", "--filter", "label=" + label)
    if existing:
        subprocess.run(["docker", "rm", "-f", *existing.splitlines()], check=True,
                       stdout=subprocess.DEVNULL)


def remove_installer(state):
    if (state / ".installer-work/docker-active").is_file():
        remove_installer_containers("org.xapt.home=" + str(state))
    store = legacy_volume(state)
    if store is not None:
        remove_installer_containers("org.xapt.store=" + store)
        subprocess.run(["docker", "volume", "rm", "--force", store], check=True,
                       stdout=subprocess.DEVNULL)


@contextmanager
def installer_container(image, state, mounts, work):
    label = "org.xapt.home=" + str(state)
    remove_installer_containers(label)
    archive = base_archive(state, image)
    if archive and archive.is_file():
        cached = subprocess.run(["docker", "image", "inspect", image],
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if cached.returncode:
            subprocess.run(["docker", "image", "load", "-i", archive], check=True,
                           stdout=subprocess.DEVNULL)
    # Uninstall can reclaim a detached container if this process is killed.
    (work / "docker-active").touch()
    container = docker_output(
        "run", "-d", "--rm", "--label", label, *mounts, *mount(work, IO, readonly=True),
        "--entrypoint", "/bin/sleep", image, "infinity",
    )
    try:
        yield container
    finally:
        subprocess.run(["docker", "rm", "-f", container], stdout=subprocess.DEVNULL, check=False)


def pinned_image(container):
    image = docker_output("inspect", "--format", "{{.Image}}", container)
    digests = json.loads(docker_output("image", "inspect", "--format", "{{json .RepoDigests}}", image))
    return next((digest for digest in digests or [] if "debian@" in digest), image)


def base_archive(state, image):
    # Registry digests can be pulled on any engine. A bare image ID is local.
    if re.fullmatch(r"sha256:[0-9a-f]{64}", image):
        return state / "installer" / ("base-" + image.removeprefix("sha256:") + ".tar")
    return None


def save_local_base(state, image, work):
    archive = base_archive(state, image)
    if archive and not archive.exists():
        archive.parent.mkdir(mode=0o700, exist_ok=True)
        pending = work / "base-image.tar"
        with pending.open("wb") as output:
            subprocess.run(["docker", "image", "save", image], check=True, stdout=output)
        pending.rename(archive)


def apt_inputs(args):
    mounts = []
    forwarded = list(args)
    for index, argument in enumerate(args):
        path = Path(argument)
        if argument.endswith(".deb") and path.is_file():
            dest = f"/run/xapt-input/{index}/{path.name}"
            mounts.extend(mount(path.resolve(), dest, readonly=True))
            forwarded[index] = dest
    if any(action in args for action in ("download", "source")):
        mounts += [*mount(Path.cwd(), "/run/xapt-work"), "--workdir", "/run/xapt-work"]
    return mounts, forwarded


def ensure_indexes(container):
    guest(container, "sh", "-ec",
          'set -- /var/lib/apt/lists/*_Packages*; [ -f "$1" ] || exec apt-get -o APT::Update::Error-Mode=any update')


def terminal_exec(container, *command):
    console = ["-it"] if sys.stdin.isatty() and sys.stdout.isatty() else ["-i"]
    return subprocess.run(["docker", "exec", *console, container, *command]).returncode


def apt(container, args):
    if any(action in args for action in ("install", "reinstall", "upgrade", "full-upgrade", "download", "source")):
        ensure_indexes(container)
    return terminal_exec(container, "/usr/bin/apt", *args)


def installer_shell(container):
    try:
        ensure_indexes(container)
    except subprocess.CalledProcessError:
        print("xapt: opening the shell with the available indexes; you can run apt update inside", file=sys.stderr)
    if sys.stdin.isatty() and sys.stdout.isatty():
        print("Debian installer shell. Type exit to save your changes.", file=sys.stderr, flush=True)
    # /run is private to this container and excluded from the checkpoint.
    return terminal_exec(container, "/bin/sh", "-ec", r"""
dir=/run/xapt-shell
mkdir -p "$dir"
if ! command -v sudo >/dev/null 2>&1; then
    cat > "$dir/sudo" <<'EOF'
#!/bin/sh
if [ "$1" = "--" ]; then shift; fi
case "$1" in
    ""|-*) echo 'xapt shell: already running as container root; use sudo COMMAND or COMMAND' >&2; exit 2 ;;
esac
exec "$@"
EOF
    chmod 755 "$dir/sudo"
    export PATH="$PATH:$dir"
fi
printf '%s\n' 'PS1="xapt:\w# "' "alias sudo=''" > "$dir/bashrc"
export HISTFILE=/dev/null
cd /root
exec /bin/bash --noprofile --rcfile "$dir/bashrc"
""")
