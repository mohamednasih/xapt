"""Install and remove xapt's interactive shell settings."""
import json
import os
from pathlib import Path
import pwd
import re
import shlex
import shutil
import sys
import tempfile


RECORD = "shell-setup.json"
ALIASES = ["alias apt=xapt", "alias sudo=''"]


def config_paths(include_existing=False):
    home = Path.home()
    yield home / ".bashrc"
    shells = (pwd.getpwuid(os.getuid()).pw_shell, os.environ.get("SHELL", ""))
    if include_existing or shutil.which("zsh") or any(Path(shell).name == "zsh" for shell in shells):
        yield Path(os.environ.get("ZDOTDIR") or home) / ".zshrc"
        if include_existing:
            yield home / ".zshrc"


def path_line(bindir):
    return 'export PATH="$PATH":' + shlex.quote(str(bindir))


def read_config(path):
    return path.read_bytes().decode("utf-8", errors="surrogateescape")


def replace_text(path, contents):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        temp = Path(stream.name)
        try:
            stream.write(contents.encode("utf-8", errors="surrogateescape"))
            stream.flush()
            if path.exists():
                shutil.copymode(path, temp)
            temp.replace(path)
        finally:
            temp.unlink(missing_ok=True)


def shell_records(bindir, legacy):
    record = bindir.parent / RECORD
    if record.exists():
        return json.loads(record.read_text())
    records = {}
    if legacy:
        # Older setup appended the PATH and any missing aliases in this order.
        # An upgrade from PATH-only setup could add the aliases after a blank line.
        pattern = (r"^\n?" + re.escape(path_line(bindir))
                   + "".join(r"(?:\r?\n(?:\r?\n)?" + re.escape(line) + ")?" for line in ALIASES)
                   + r"(?:\r?\n|\Z)")
        for path in {p.resolve() for p in config_paths(include_existing=True)}:
            if path.is_file():
                contents = read_config(path)
                match = re.search(pattern, contents, re.MULTILINE)
                if match:
                    blocks = [match.group()]
                    # Setup used to install PATH alone. Users could add other
                    # settings before a later setup appended the two aliases.
                    if not any(line in match.group().splitlines() for line in ALIASES):
                        aliases = "\n" + "\n".join(ALIASES) + "\n"
                        if re.search("^" + re.escape(aliases), contents[match.end():], re.MULTILINE):
                            blocks.append(aliases)
                    records[str(path)] = {"created": False, "blocks": blocks}
    return records


def setup_shell(bindir, legacy=False):
    lines = [path_line(bindir), *ALIASES]
    print("Warning: in shells configured by xapt, apt runs xapt and a leading sudo is ignored "
          "for every command. Use command sudo to invoke sudo explicitly.", file=sys.stderr)
    records = shell_records(bindir, legacy)
    for config in config_paths():
        path = config.resolve()
        created = not path.exists()
        contents = "" if created else read_config(path)
        existing = contents.splitlines()
        missing = [line for line in lines if line not in existing]
        if missing:
            prefix = "\n" if contents and not contents.endswith("\n") else ""
            block = prefix + "\n".join(missing) + "\n"
            entry = records.setdefault(str(path), {"created": created, "blocks": []})
            if block not in entry["blocks"]:
                entry["blocks"].append(block)
            replace_text(bindir.parent / RECORD, json.dumps(records))
            with path.open("a", encoding="utf-8", errors="surrogateescape") as stream:
                stream.write(block)
    # Record an empty setup too, so existing user settings stay user-owned.
    if not (bindir.parent / RECORD).exists():
        replace_text(bindir.parent / RECORD, json.dumps(records))
    print("Open a new shell, or run these lines in the current one:")
    print(*lines, sep="\n")


def remove_block(contents, block):
    # Match whole lines even if the user moved the settings within the file.
    body = block.lstrip("\n")
    match = re.search("^" + re.escape(body) + ("" if body.endswith("\n") else "$"),
                      contents, re.MULTILINE)
    if match:
        before, after = contents[:match.start()], contents[match.end():]
        if block.startswith("\n") and (not after or before == "\n" or before.endswith("\n\n")):
            before = before.removesuffix("\n")
        return before + after
    # A user may have edited one of the settings. Keep the edited line.
    for line in body.splitlines():
        if line:
            contents = re.sub("^" + re.escape(line) + r"(?:\r?\n|\Z)", "", contents,
                              count=1, flags=re.MULTILINE)
    return contents


def remove_shell(bindir):
    records = shell_records(bindir, legacy=True)
    for filename, entry in list(records.items()):
        path = Path(filename)
        if path.is_file() and not path.is_symlink():
            original = read_config(path)
            contents = original
            for block in reversed(entry["blocks"]):
                contents = remove_block(contents, block)
            if not contents and entry["created"]:
                path.unlink()
            elif contents != original:
                replace_text(path, contents)
        del records[filename]
        replace_text(bindir.parent / RECORD, json.dumps(records))
