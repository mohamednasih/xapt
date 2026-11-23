# xapt architecture

**Status — proposed Go rewrite, ready for review.** The first acceptance case starts with a Debian-family host whose package manager records `jq` as installed, and a user who can write only in their home directory. On the first `xapt install jq`, APT inside Docker should recognize that version and skip installing a second copy. When a requested tool is missing, APT should install it for the user, and the tool should run from a normal host shell after Docker exits.

## What APT needs to see

APT gets three different answers from three different inputs.

| Question | Source inside the installer |
| --- | --- |
| Where can I obtain a package, and which versions are available? | The user's saved APT sources, settings, signing keys, and repository indexes. |
| Which version is already installed? | The dpkg database under `/var/lib/dpkg/`, including `status`. APT also uses `/var/lib/apt/extended_states` to track automatic dependencies. |
| Can that installed package actually satisfy a dependency? | Its files in the same filesystem, including executables, libraries, interpreters, configuration, and package data. |

The proposed installer starts from an **immutable snapshot of the host's package filesystem**. Its dpkg records and files come from the same point in time. A minimal Docker image can start the installer, but its own package inventory describes only that image. Combining host status with an unrelated image could make APT skip a library that a package script needs a moment later. [Debian package states](https://manpages.debian.org/bookworm/dpkg/dpkg.1.en.html)

**Home-only access is the feasibility limit.** If the account cannot read the host's package state, setup needs an authorized snapshot supplied at a readable location, such as a directory under the user's home. A list of package names can answer an inventory question but cannot provide the corresponding files. If a matching snapshot is unavailable, setup reports that host package reuse is unavailable. The source of such a snapshot on the target machine is still open.

## First setup and storage

Use a local Docker engine accessible to the user. Start with a read-only snapshot compatible with the host's distribution, release, architecture, and package database. Record its identity with the xapt state. Repeated setup reuses that identity and the saved configuration. If setup detects Python-version state at the destination, it reports the conflict before writing. A separate `XDG_DATA_HOME` lets the two versions coexist.

The proposed paths below are relative to `$XDG_DATA_HOME/xapt`, which defaults to `~/.local/share/xapt`.

| Path | Lifetime and purpose |
| --- | --- |
| `base/` | Read-only baseline, or mount point for a supplied immutable snapshot. It includes APT, dpkg and the installed package tree. |
| `upper/` | Persistent filesystem changes. Setup seeds the initial configuration here. Later APT and dpkg writes, including installed files, indexes, and package records, land here. |
| `work/` | Private scratch space for the overlay backend, on the same filesystem as `upper/`. |
| `rootfs/` | Mount point for the merged view of `base/` and `upper/` during package operations. A file visible here can come from either layer. |
| `published/` | Completed host runtime generations. A single `current` link selects the launchers, executables and libraries for the host shell. |

On first setup, preserve the host's initial `/etc/apt/`, including official and third-party repositories, enabled and disabled entries, pinning rules, and referenced signing keys. Include external keyring paths and applicable `/etc/dpkg/` settings at their original paths. Read them from the snapshot or an authorized matching configuration copy. Keep private repository credentials user-readable in private storage. File-based repositories also require their referenced package files. Later installs read the home copy through the merged tree. [APT source definitions](https://manpages.debian.org/bookworm/apt/sources.list.5.en.html)

The first mount backend to evaluate is a user-owned `fuse-overlayfs` mount. Go would start the mount and give the local Docker installer a writable bind mount of the merged tree at `/target`. The installer would enter that root with `chroot` before executing APT or Bash. Inside it, `/var/lib/dpkg/status` and `/usr/bin/jq` refer to the same installation. Container-only facilities such as `/proc`, `/dev`, and resolver configuration need temporary mounts in that environment. Docker's ordinary image storage belongs to the engine. xapt's durable package changes belong in the home directory. [fuse-overlayfs](https://github.com/containers/fuse-overlayfs) · [Docker bind mounts](https://docs.docker.com/engine/storage/bind-mounts/)

## Following an install

1. **Open the saved installation.** Go validates the baseline identity and opens a single writer lock. A competing command gets a busy diagnostic. The installer runs only after the merged root is available.
2. **Let APT decide.** For a plain `xapt install jq`, run `apt-get install --no-upgrade jq` inside the merged root. Pass the argument list directly and attach the terminal so prompts and errors remain visible. The flag preserves an explicitly requested installed version even when a newer candidate exists. Explicit upgrades use APT's normal upgrade semantics. [APT install options](https://manpages.debian.org/bookworm/apt/apt-get.8.en.html)
3. **If the baseline already has jq**, APT reads its installed record and skips unpacking it. There is no new xapt launcher for this case. After the installer exits, the normal shell continues to use the host's `jq`.
4. **If a tool is missing**, APT resolves dependencies against the same database, fetches packages from the saved sources, and invokes dpkg. Both the tool and its installed record persist in `upper/`. A later container mounts the same layers and sees the updated record.
5. **Publish commands for the host shell.** After a successful change, use package ownership and APT's manual-package state to identify commands introduced by user-installed packages. Stage their files, required interpreters, matching ELF loader and direct and transitive libraries together. Verify library resolution in the staged tree, then switch the `published/current` link atomically. The user's PATH can include `published/current/bin`. Launchers run from that generation after the overlay is unmounted. Upgrades and removals reconcile the published command set.

## Go's responsibilities and failure handling

Keep the CLI concerned with arguments, terminal I/O, cancellation and exit status. Put filesystem preparation, locking and cleanup behind the installer lifecycle. Give the publisher the completed package tree and the prior publication. APT owns dependency resolution and package decisions throughout. Bash's `PATH` participates only when launching a command.

The installer should report what it is waiting for and pass APT's exit status through. Before a modifying operation, write a pending-operation marker under the state directory. On interruption, stop the container before unmounting, release the lock, and keep the last complete publication available. APT and dpkg can already have written to the persistent upper layer at this point. On the next run, inspect the package state, report any dpkg repair needed, and retry publication once the package tree is consistent. Clear the marker after the publication switch. Rebuilding a publication must tolerate a retry, including the case where the switch already succeeded.

## Limits to verify before building the full CLI

- **Mount feasibility.** Demonstrate that the target account can create the overlay, that the local Docker engine can access it, and that UID/GID mappings, symlinks and package ownership survive a real install. A writable home directory alone establishes none of these capabilities.
- **Host changes.** The baseline represents the machine at setup time. Subsequent host changes require a refreshed baseline and reconciliation with the user's installed packages. A live, changing host tree is unsuitable as an immutable lower layer. [OverlayFS rules for underlying filesystems](https://docs.kernel.org/filesystems/overlayfs.html#changes-to-underlying-filesystems)
- **Native execution.** A host-supplied command remains usable as long as the host keeps it. For xapt-installed commands, the published tree needs every runtime dependency it promises. Programs requiring system services, privileged operations, or data at fixed system paths may need additional integration.

## Acceptance checks

| Starting condition | Observable result |
| --- | --- |
| Fresh xapt state, host snapshot containing `jq`, newer repository candidate | Container APT preserves the installed version. No second `jq` binary is installed in the upper layer or published. |
| Fresh state, `tree` missing from host and snapshot | APT installs it into the home layer. A new host shell runs the published `tree --version` after the container and mount are gone. A second install recognizes the saved version. |
| Missing host snapshot under home-only access | Setup identifies the missing input before starting a package transaction. |
| Configuration includes a third-party source and a disabled source | APT uses the saved active sources and their keys on the next install. Disabled entries stay disabled. |
| Install, upgrade, then remove a user-installed tool | The launchers and verified libraries match each completed publication. Removal retires the xapt launcher. |
| A concurrent install, Ctrl-C, or a publication failure | Contention is visible, the prior complete tools remain runnable, and a retry reconciles installer state before publishing. |

The first implementation milestone is a disposable end-to-end proof of the two package cases above with the intended filesystem and Docker permissions. The Python prototype and its historical tests are available at Git tag `v0.1.0`.
