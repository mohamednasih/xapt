# How the existing xapt works

## The problem it solves

APT normally writes to system directories such as `/usr`, `/etc`, and `/var`.
A normal user cannot write there. Simply extracting a `.deb` into a home
directory is not enough: package dependencies, installation scripts, absolute
paths, interpreters, and shared libraries still expect a complete Linux
filesystem.

The existing `xapt` solves this by giving APT a private filesystem in which APT
can behave normally. It then makes selected installed commands available from
the user's ordinary host shell.

## The four important pieces

### 1. The base filesystem

During setup, `xapt` chooses a Debian or Ubuntu container image matching the
host when possible. It copies that image's filesystem into the xapt state
directory. This is the read-only starting point for the private package system.

The user can alternatively provide a trusted filesystem snapshot.

### 2. The writable home layer

APT must be able to change its filesystem. `xapt` therefore maintains an
`upper` directory containing all changes made after the base was created.

For each operation, Docker combines the base and upper directories with an
overlay mount:

```text
base (unchanged image filesystem)
              +
upper (packages and configuration changed by this user)
              =
merged filesystem seen by APT
```

This makes installations persistent without changing the real host root.

### 3. The installer container

For an operation such as `xapt install tree`, the Go program:

1. Locks the state directory so two writers cannot run concurrently.
2. Creates the overlay-backed Docker volume.
3. Starts a rootless Docker container with the merged filesystem at `/target`.
4. Mounts temporary `/dev`, `/proc`, `/run`, `/tmp`, and resolver state.
5. Uses `chroot /target` and executes the real `apt` there.
6. Stops the container and removes the temporary overlay volume.

The container is temporary, but changes in `upper` remain for the next command.

### 4. The host command publisher

Installing a program in the private filesystem does not automatically make it
runnable on the host. The existing publisher builds a versioned "generation"
after a package operation.

For each public command it may copy or link:

- the program;
- its ELF loader;
- its direct and transitive shared libraries;
- a script interpreter and, when needed, the utility selected by
  `/usr/bin/env`;
- package-owned runtime files under locations such as `/usr` and `/opt`.

It verifies the staged libraries and atomically changes a `current` symlink to
the new complete generation. Old processes can continue using an older
generation until it is safe to prune.

This publisher is the most complicated and distinctive part of the project.

## What happens from command to command

```text
xapt install tree
        |
        v
validate state and acquire lock
        |
        v
create merged package filesystem
        |
        v
run real APT inside a temporary rootless container
        |
        v
save changes in the user's upper layer
        |
        v
build and verify a new host-command generation
        |
        v
switch published/current atomically
        |
        v
tree can be invoked from the host shell
```

## Why the current source feels difficult

Several hard problems are implemented together:

- setup and host repository import;
- Docker and overlay lifecycle management;
- APT argument and file forwarding;
- interruption and cleanup;
- package ownership discovery;
- ELF and script dependency discovery;
- generation switching and pruning;
- shell activation and uninstall behavior.

The rewrite will separate these concerns and introduce them one milestone at a
time.

## Important limitations

- It requires Linux and a local rootless Docker engine.
- Package installation scripts run with powerful access inside the package
  environment, so packages still need to be trusted.
- Not every system package can work as a user application. Kernel modules,
  privileged services, hardware integration, and assumptions about the real
  host root can make packages unsuitable.
- Copying an executable and its libraries is not sufficient for every program;
  some programs need configuration, plugins, data, services, or fixed paths.
