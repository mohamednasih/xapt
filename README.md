# xapt

Install APT packages without root access and run their commands from your usual shell.

## Dependencies

- Linux and a writable directory for xapt data. The default is `~/.local/share/xapt`. Set `XDG_DATA_HOME` to an absolute path to use a different data directory.
- The Docker CLI connected to a **local rootless Docker Engine**.

## Install xapt

Run these commands from the project directory.

```sh
./build.sh
./build/xapt --install
. ~/.local/share/xapt/activate
```

Try these commands in the same shell.

```sh
xapt update
xapt install -y tree btop
tree -L 2 .   # List files two levels deep
btop          # Monitor system resources
```

## Test from a fresh clone

Run these commands in the shell you want to activate.

```sh
xapt_test_dir=$(mktemp -d /tmp/xapt-test.XXXXXXXX)
git clone https://github.com/mohamednasih/xapt.git "$xapt_test_dir/repo"
cd "$xapt_test_dir/repo"
./build.sh
XAPT_STATE_DIR="$xapt_test_dir/state" ./build/xapt --install --no-shell-config
. "$xapt_test_dir/state/activate"
xapt install -y tree
tree -L 1 .
```

## Install and run packages

Install packages with `xapt`, then run their commands in your activated shell.

```sh
xapt update
xapt install -y tree
tree -L 1 .
xapt remove tree
```

For a local package, run `xapt install ./package.deb`.

## Interactive shell

Run `xapt shell`, then install Microsoft Edge on amd64 with these commands.

```sh
sudo apt update
sudo apt install -y ca-certificates curl gnupg
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://packages.microsoft.com/keys/microsoft.asc | gpg --dearmor | sudo tee /etc/apt/keyrings/microsoft.gpg > /dev/null
sudo chmod a+r /etc/apt/keyrings/microsoft.gpg
echo 'deb [arch=amd64 signed-by=/etc/apt/keyrings/microsoft.gpg] https://packages.microsoft.com/repos/edge stable main' | sudo tee /etc/apt/sources.list.d/microsoft-edge-stable.list > /dev/null
sudo apt update
sudo apt install microsoft-edge-stable
exit
```

When you exit, xapt updates the commands available in your usual shell.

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
