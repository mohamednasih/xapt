# xapt

Installing Debian packages system-wide with APT requires root access. With xapt, you can use familiar APT commands to install tools for your own account and run them from your shell.

## Requirements

- Linux
- Python 3.9 or newer at `/usr/bin/python3`
- A local Docker engine you can use without `sudo`

## Quick start

> [!WARNING]
> Setup aliases `apt` to `xapt` and makes `sudo` an empty alias in your interactive shell. A leading `sudo` is skipped for **every command**, so `sudo COMMAND` runs as your current user. When you need elevated privileges, use `command sudo COMMAND`.

Run setup from the cloned repository.

```sh
./xapt --setup
```

Open a new Bash or Zsh shell, or paste the lines printed by setup into your current shell. Both `apt install jq` and `sudo apt install jq` run `xapt install jq`, so you can paste either form.

```sh
sudo apt install jq
jq -n '6 * 7'   # prints 42
apt remove jq
```

## Install a tool with `xapt shell`

Open an xapt shell and install `tree` at the `xapt:~#` prompt. Type `exit` to save your changes, then run `tree` from your usual shell.

```console
$ xapt shell
xapt:~# apt install -y tree
xapt:~# exit
$ tree -L 1 .
```

Run `xapt --xapt-help` for more options.

## Where xapt keeps packages

xapt keeps your tools in `~/.local/share/xapt/rootfs` and the matching APT checkpoint in `~/.local/share/xapt/installer`. If you set `XDG_DATA_HOME`, both live under `$XDG_DATA_HOME/xapt`. Back up the whole xapt directory together. Each package operation uses a temporary Docker container on a local engine with access to that directory. A fresh engine can pull the pinned Debian image, or load xapt's saved copy of a local-only image.

Older versions kept the checkpoint in a Docker volume. After updating with `./xapt --setup`, run `xapt list --installed` on the original Docker engine to import it into your home directory. The import reads the old volume and leaves it available as a backup.

If the old checkpoint is lost, your published tools can still run. Use `xapt --rebuild PACKAGE [PACKAGE ...]` to create a fresh installer from the Debian packages you name. For example, `xapt --rebuild jq tree` replaces the published selection with those packages after installation succeeds. To recover exact package versions or custom changes made in `xapt shell`, restore the original checkpoint from a backup.

## Uninstall xapt

Run `xapt --uninstall` to permanently remove xapt, its packages and its installer checkpoint. Use the same `XDG_DATA_HOME` you used to install packages. For an older installation that still uses a Docker volume, run `./xapt --uninstall` from the updated checkout on the original Docker engine.

Uninstall also removes the PATH entry and aliases added by setup. If an older version configured Zsh in a custom `ZDOTDIR`, use that setting so xapt can find the original `.zshrc`. Open a new terminal afterward so the changes take effect.
