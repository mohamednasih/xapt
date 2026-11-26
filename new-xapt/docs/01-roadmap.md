# Rewrite roadmap

Each milestone should leave behind a small working program and a document that
explains it.

## Step 0: understand and choose the runtime model

Status: in progress.

- Describe the existing system.
- Decide where an installed command executes.
- Use an independent, matching Debian/Ubuntu image and import only compatible
  host repository configuration (Decision 0002).
- Define the first acceptance test.

## Step 1: build a transparent command runner

- Create a small Go CLI with explicit subcommands and useful errors.
- Run an APT information command in a disposable Debian container as an
  internal proof of argument and terminal forwarding.
- Keep the container shell program in a separate embedded `.sh` file.
- Add unit tests for argument forwarding.

This step does not install or persist packages yet.

## Step 2: persist an APT environment

- Create one private Debian package environment per xapt state directory.
- Run `apt update` and `apt install` in it.
- Prove that a second invocation sees the package installed by the first.
- Document the on-disk state and ownership model.

This internal milestone does not add a new `new-xapt run` user interface. The
end-to-end host command becomes available with Step 3, matching old xapt.

## Step 3: integrate installed commands with the host shell

Decision 0001 requires native host execution without container-entry wrappers.
Preserve old xapt's native Go runner and private runtime bundles. Stage and
verify loaders, libraries, programs, interpreters, and package-owned runtime
files without relying on a running container after publication. Report and omit
commands for which old xapt cannot construct a launcher.

First end-to-end acceptance test:

```text
new-xapt install tree
tree --version
new-xapt install tree
```

The host dpkg database must remain unchanged, the published `tree` must run
while the package container is stopped, and the second install must recognize
the persisted package state.

## Step 4: package lifecycle

- List explicitly installed packages.
- Remove packages.
- Upgrade packages.
- Handle interrupted APT/dpkg operations with a clear recovery path.

## Step 5: repository and local package support

- Support a local `.deb` safely.
- Decide whether and how to import host APT sources and keys.
- Preserve disabled sources and private credential permissions.

## Step 6: operational polish

- Concurrency locking.
- Shell activation and completion.
- Uninstall.
- State inspection and diagnostics.
- Pruning or container cleanup, depending on the runtime model.

## Features intentionally deferred

- Automatically aliasing `apt` or `sudo`.
- Graphical application export.
- System services.
- Host package database reuse.
- Native ELF/library publication, unless selected in Decision 0001.

Deferring a feature does not reject it. It prevents several difficult systems
from being debugged at the same time.
