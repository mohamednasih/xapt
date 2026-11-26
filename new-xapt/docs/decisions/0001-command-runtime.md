# Decision 0001: where installed commands run

Status: accepted

## Question

After APT installs `tree` into the private package environment, what should
happen when the user types `tree` in the host shell?

This choice determines most of the architecture, so it must be made before the
first implementation.

## Option A: enter the container for every command

Create a small host wrapper named `tree`. The wrapper starts or enters the
private package container and runs `/usr/bin/tree` there.

```text
host `tree` wrapper -> container runtime -> container `/usr/bin/tree`
```

Advantages:

- Small and understandable implementation.
- Programs see the complete filesystem in which APT installed them.
- Dependencies, interpreters, plugins, data files, and absolute paths naturally
  remain available.
- This approach is already proven by projects such as Distrobox.

Costs:

- Every invocation depends on the container engine.
- Startup is slower than executing a native host binary.
- Process, path, environment, signal, and terminal behavior cross a container
  boundary.
- Host/container file visibility must be specified carefully.

## Option B: publish native runtime bundles

Rebuild the existing xapt approach. Copy the command, loader, libraries,
interpreter, and package data into a generation that runs directly on the host.

```text
host `tree` launcher -> published loader and libraries -> published program
```

Advantages:

- Commands start without entering a container.
- Installed commands feel more like ordinary host commands.
- A command can continue working while the installer container is absent.

Costs:

- This is substantially more complex.
- ELF libraries are only part of a program's runtime dependencies.
- Python, Electron, plugins, locale data, configuration, services, and fixed
  filesystem paths require special handling.
- Every package operation needs safe generation building, verification,
  switching, pinning, and pruning.

## Option C: mounted overlay visible to host processes

Run a host process inside namespaces that overlay user-owned package files on
top of host `/usr`, `/etc`, and `/var`.

Advantages:

- Can reuse host files while keeping writes in the user's home.
- Avoids copying every executable and library.
- Can use real APT and dpkg with a coherent filesystem view.

Costs:

- Depends heavily on user and mount namespace behavior and host policy.
- Harder to make portable across Linux distributions and managed machines.
- The security model is subtle.
- This design is less mature and harder to debug than container wrappers.

## Original recommendation

Choose **Option A for version 1**.

It lets us learn and validate package persistence, state management, argument
forwarding, signals, working directories, and host file access before tackling
native dependency publication. Once that version is correct, native publishing
can be added as an optional backend rather than being entangled with the package
manager.

Option A does not prevent Option B later. We should design a small `Runner`
interface so the command-export mechanism can be replaced without rewriting APT
state management.

## Decision

Preserve the existing xapt behavior.

The user invokes an installed command by its ordinary name from the host shell.
The published name is a hard link to the xapt Go runner, as in old xapt. The
runner locates the command's published runtime, verifies it, and uses `exec` to
replace itself with the packaged loader/program or script interpreter.

Invoking a published command must not start, enter, or depend on a running
package container. From the user's perspective the command runs directly on
the host. The small native runner is retained because it is how old xapt selects
the copied loader, libraries, program, and interpreter without rewriting the
packaged executable.

When old xapt cannot construct a launcher for a command, it prints
`launcher unavailable`, omits that command, and continues publishing the rest
of the installed package filesystem. We preserve that behavior rather than add
a new install policy.

If APT succeeds but publication itself fails, the xapt invocation fails. APT
may already have committed its package changes; the pending-operation marker
causes the next modifying invocation to reconcile and republish. If APT exits
nonzero after changing package state, xapt still attempts to publish the
resulting consistent state and ultimately returns APT's nonzero status.

## Details people commonly miss

Whichever option is selected, later decisions are still needed for:

- whether the host home directory is visible and writable;
- which working directory an exported command starts in;
- environment variables passed into the package environment;
- UID/GID mapping and ownership of created files;
- terminal, stdin, stdout, exit code, and signal forwarding;
- name collisions with existing host commands;
- commands that require services, privileges, devices, or graphical sessions;
- whether one package environment is global or there are multiple named ones;
- whether the container image tracks Debian stable, the host release, or an
  explicitly selected release.
