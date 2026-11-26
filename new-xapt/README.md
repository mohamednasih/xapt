# new-xapt

`new-xapt` is a step-by-step rewrite of `xapt`. Its first goal is to make the
design understandable. We will not add a feature until its purpose, tradeoffs,
and acceptance test are documented.

This directory currently contains documentation only. That is intentional: the
first implementation depends on an architecture decision that is still open.

## Working agreement

For every step we will:

1. State the user-visible outcome in plain language.
2. List the important architecture choices.
3. Record the chosen option and why it was chosen.
4. Implement the smallest useful part.
5. Test it before moving to the next part.

The user makes architecture decisions. Recommendations are included, but an
option is not treated as chosen until the user accepts it.

## Agreed starting direction

- Keep the main program in Go.
- Use shell only at the operating-system boundary, such as commands executed
  inside the package container.
- Store substantial shell programs in `.sh` files and embed them in the Go
  binary instead of placing long raw strings in Go source.
- Prefer a small, understandable milestone over reproducing every old feature
  at once.

## Documents

- [How the existing xapt works](docs/00-existing-xapt.md)
- [Rewrite roadmap](docs/01-roadmap.md)
- [Compatibility contract](docs/02-compatibility-contract.md)
- [Decision 0001: where installed commands run](docs/decisions/0001-command-runtime.md)
- [Decision 0002: package filesystem source](docs/decisions/0002-package-filesystem.md)

## Current status

Documentation scaffold complete. Decisions 0001 and 0002 are accepted. No code
has been written yet.
