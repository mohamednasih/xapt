# xapt

xapt aims to install Debian packages in your home directory and run their commands from your normal shell. The proposed Go rewrite lets APT inside a temporary container recognize packages that were already installed on your machine.

This checkout is at the architecture-review stage. Start with the [project architecture](ARCHITECTURE.md) or open the [illustrated first-install walkthrough](docs/first-install.html) in a browser.

The annotated tag `v0.1.0` preserves the Python implementation, its tests, and its setup instructions. To read those instructions from this checkout, run `git show v0.1.0:README.md`.
