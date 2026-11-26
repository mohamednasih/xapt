# Compatibility contract

The rewrite may simplify or reorganize internals, but it must not deliberately
change old xapt's user-visible behavior unless a later decision explicitly
authorizes that change.

## APT interface

- Ordinary arguments are forwarded to the real APT command.
- APT owns package resolution, installation, removal, upgrade, prompts, output,
  and package transaction decisions.
- Terminal streams and APT's nonzero exit status are preserved.
- Local `.deb` arguments and the working-directory behavior of `download` and
  `source` remain supported.

## Package environment

- Packages are installed into private user-owned state, not the host package
  database or host root.
- The package filesystem begins with a coherent matching Debian/Ubuntu image.
- Compatible host repository configuration may be imported, but inaccessible
  optional host files do not prevent use of the image's official repositories.
- Installed package changes persist between invocations.

## Published commands

- The host shell invokes a published command by its ordinary name.
- Host commands remain earlier in `PATH` than xapt-published commands.
- A published command does not enter or require a running package container.
- As in old xapt, public names are hard links to the native Go runner. The
  runner uses `exec` to launch the staged program with its staged loader,
  libraries, interpreter, and runtime files.
- Publication is generation-based and switches `current` atomically.
- An individual command for which no launcher can be built is reported and
  omitted, matching old xapt.

## Recovery

- Only one modifying operation may hold the installation lock.
- Interrupted or partially completed operations leave an explicit pending
  marker.
- The next modifying operation reconciles package state and publication.
- The previous complete published generation remains selected until a new
  generation is complete.

## Management behavior

Existing setup, shell, library inspection, pruning, rebuild, activation, and
uninstall behavior remains part of the target. These features will be restored
incrementally rather than all being implemented in the first milestone.
