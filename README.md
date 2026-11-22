# xapt

Installing Debian packages system-wide with APT requires root access. With xapt, you can use familiar APT commands to install tools for your own account and run them from your shell.

## Requirements

- Linux
- Python 3.9 or newer at `/usr/bin/python3`
- A local Docker engine you can use without `sudo`

## Quick start

Run setup from the cloned repository.

```sh
./xapt --setup
```

Open a new Bash or Zsh shell, or run the command printed by setup to use xapt in your current shell. Try installing `jq` and evaluating an expression.

```sh
xapt install jq
jq -n '6 * 7'   # prints 42
xapt remove jq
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
