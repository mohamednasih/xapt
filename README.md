# xapt

Run APT in a rootless Docker container and use the installed commands from your host shell. xapt saves packages and configuration in your home directory.

## Dependencies

- Linux and a writable directory for xapt data. The default is `~/.local/share/xapt`. Set `XDG_DATA_HOME` to an absolute path to use a different data directory.
- The Docker CLI connected to a **local rootless Docker Engine**. The filesystem holding the xapt data must support kernel OverlayFS mounts. Setup checks this on first use.
- Go 1.25 or newer to build xapt from source.

## Build and install

Build and install xapt from the project directory.

```sh
CGO_ENABLED=0 go build -o build/xapt ./cmd/xapt
./build/xapt --install
```

Setup prints a `. '…/activate'` command. Run it in your current shell to use xapt immediately. New interactive Bash and Zsh shells load it automatically when configured by setup. The activation file adds the installed CLI directory (usually `~/.local/bin`) and the published package directory to PATH. It sets `XAPT_STATE_DIR` for future xapt calls, including uninstall. In the shells configured by setup, `apt` runs `xapt` and a leading `sudo` is ignored for every command. Use `command sudo` to invoke sudo explicitly.

Use `--no-shell-config` for a session-only installation with a temporary data location.

```sh
XAPT_STATE_DIR="$HOME/test-data/xapt" ./build/xapt --install --no-shell-config
. "$HOME/test-data/xapt/activate"
xapt install jq
```

You can source the same file again in any terminal. An absolute `XAPT_STATE_DIR` selects the exact installation and takes precedence over `XDG_DATA_HOME`. When `XAPT_STATE_DIR` is unset or empty, setup uses `$XDG_DATA_HOME/xapt` or the default `~/.local/share/xapt`. Activation leaves other programs’ `XDG_DATA_HOME` setting alone.

Rerun the build and install commands to update xapt. `--setup` is an alias for `--install`. First setup selects a Debian or Ubuntu image automatically. The following options customize first setup.

| Option | Use |
| --- | --- |
| `--image IMAGE` | Choose a compatible Debian or Ubuntu image. |
| `--host-root DIR` | Choose where setup looks for host configuration. The default is `/`. Setup imports readable repositories and keys. |
| `--snapshot DIR` | Start with an existing immutable, unpacked package filesystem containing installed files and their matching dpkg records. |

## Install and run packages

Pass APT options and package names directly to `xapt`. When the install finishes, run the installed command from your activated host shell.

```sh
xapt update
xapt search jq
xapt --simulate install jq
xapt install -y jq
jq --version
xapt remove jq
```

To install a local package, run `xapt install ./package.deb`. For `xapt download` and `xapt source`, run the command in the directory where you want the files. Use `xapt --help` for APT help, `xapt --xapt-help` for xapt options, and `xapt --libs COMMAND` to inspect a published command’s libraries.

xapt also publishes commands, modules and data from dependencies that APT adds or upgrades. For example, installing `mongodb-org` from its configured repository makes `mongosh` available. A launcher such as `gcloud` can find its bundled modules relative to its installed location, so you can run `gcloud --version` directly.

### Refresh commands after updating xapt

If an older xapt launcher reports a missing file such as `lib/gcloud.py`, update xapt using the build and install commands above. Then refresh the launchers from the host shell where you activated that installation.

```sh
xapt shell </dev/null
```

The shell exits immediately and xapt rebuilds the host launchers from the packages you already installed. When the command finishes, retry the affected tool.

## Work inside the container

Start `xapt shell` from the host. At the `xapt:` prompt, use packages as soon as installation finishes. You can also edit repository sources or keys and run `apt update` in the same session.

```sh
apt update
apt install jq
jq --version
exit
```

**Type `exit` or press Ctrl-D at an empty prompt to publish new, updated, or removed commands to the host.** Wait for the host prompt to return before using the updated commands there.

If a tool needs a file at a fixed system path such as `/etc/tool.conf`, running it from the host reads the host’s copy. Run the tool inside `xapt shell` to use the copy installed by APT.

## Clean up old command versions

Run these commands from the host to preview and then delete unused `published/gen-…` directories.

```sh
xapt --prune --dry-run
xapt --prune
```

xapt keeps the current generation and skips generations it detects in use or cannot check. Close programs using a skipped version and run the command again. Installed packages and repository settings stay available.

## Uninstall

Run `xapt --uninstall` from the host to remove xapt, its packages, saved repositories and keys, launchers, managed shell settings, and its Docker containers and volumes. Open a new terminal to reload your shell settings.

[Project documentation](docs/)
