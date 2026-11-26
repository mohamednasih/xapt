# Decision 0002: package filesystem source

Status: accepted

## Decision

Use a coherent Debian or Ubuntu image matching the host distribution, release,
and architecture. The image has its own package files and its own dpkg database.

Import only compatible package-repository configuration from the host:

- APT source definitions;
- repository signing keys referenced by those sources;
- APT preferences and selected configuration;
- private repository authentication with private permissions;
- certificates or proxy configuration when required.

Do not import the host's dpkg status, package metadata, or claim that host
packages are installed.

## Why

APT package records must describe the files in the same package filesystem.
Combining the host's dpkg database with an image that does not contain all the
host's installed package files would allow APT to incorrectly consider missing
dependencies satisfied.

An independent image duplicates some files already present on the host, but it
keeps dependency resolution and package installation coherent.

## Compatibility rule

Host repository configuration may be imported only when its distribution,
release, and architecture match the package environment. An incompatible or
unverifiable entry is skipped with a diagnostic rather than silently used.

Host repository import is optional. Failure to read `/etc/apt` or a referenced
key does not make the independent image invalid. In that case, new-xapt keeps
the image's official repositories and reports exactly which optional inputs it
could not import. It never invokes `sudo`, changes permissions, or attempts to
bypass host access controls.

If `/etc/os-release` is also unreadable, automatic image selection is not
possible. Setup requires an explicit trusted image, for example:

```text
new-xapt setup --image debian:bookworm-slim
```

An inaccessible private repository can be configured only when the user or an
administrator supplies readable source, key, certificate, and credential files.

## Consequences

- Packages already installed on the host can be installed again privately.
- Host commands should remain earlier in `PATH` than exported new-xapt commands.
- A user without access to host APT configuration can still use the official
  repositories configured by the selected image.
- Reusing the host package inventory is deferred. It would require a coherent,
  immutable snapshot containing both package records and corresponding files.
- A later decision will choose whether the matching image is stored as a
  persistent container or extracted into a directly managed filesystem.
