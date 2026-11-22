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
