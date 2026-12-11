# Makefile Guide

This project's `Makefile` follows the structure of Maven's build lifecycles. Phases run in order, and running a phase runs every earlier phase in its lifecycle first.

- [Quick start](#quick-start)
- [Lifecycles](#lifecycles)
- [Phases in detail](#phases-in-detail)
- [Helper targets](#helper-targets)
- [Variables](#variables)
- [Output files](#output-files)
- [Examples](#examples)
- [Troubleshooting](#troubleshooting)

## Quick start

```sh
make install                      # full default lifecycle up to install (tests, build, copy to /usr/local/bin)
make build                        # build bin/tpx-<os>-<arch> for this machine
make test                         # run the unit tests
make buildx                       # cross-compile for all platforms
make clean install INSTALL_DIR=$HOME/bin   # clean, then install into ~/bin
```

## Lifecycles

The Makefile defines two lifecycles, mirroring Maven.

### clean lifecycle

```
pre-clean -> clean -> post-clean
```

Only `clean` does work. `pre-clean` and `post-clean` are not defined because this project has nothing for them to do.

### default lifecycle

```
validate -> initialize -> generate-sources -> compile -> test-compile -> test
  -> package -> verify -> install -> deploy
```

`deploy` is not defined because there is no remote repository to publish to. `make deploy` fails with "No rule to make target".

### How phases chain

Each phase depends only on the phase before it. So running one phase runs the whole chain up to it:

| Command | What runs, in order |
|---|---|
| `make validate` | validate |
| `make compile` | validate, initialize, generate-sources, compile |
| `make test` | validate, initialize, generate-sources, compile, test-compile, test |
| `make verify` | ...test, package, verify |
| `make install` | ...verify, install |
| `make clean install` | clean, then the chain up to install |

Multiple goals run left to right, and each phase runs at most once per invocation. For example, `make clean build install` runs `compile` once, even though `install` also depends on it.

The Makefile sets `.NOTPARALLEL`, so `make -j` does not run phases of the chain side by side.

## Phases in detail

| Phase | Lifecycle | What it does |
|---|---|---|
| `clean` | clean | Removes `bin/tpx` and `bin/tpx-*` (the build outputs). Removes `bin/` only if it is then empty. |
| `validate` | default | Runs `go mod tidy -diff`. Fails if `go.mod` or `go.sum` is not tidy. Does not change the files. |
| `initialize` | default | Creates the `bin/` directory. |
| `generate-sources` | default | No-op. There is no code generation in this project yet. |
| `compile` | default | Builds the binary for the current system: `bin/tpx-<os>-<arch>[.exe]`. |
| `test-compile` | default | Compiles the test binaries without running them (`go test -run '^$'`). |
| `test` | default | Runs `go test ./... -count=1`. |
| `package` | default | Adds the test gate. The host binary already comes from `compile`. Does not cross-compile. |
| `verify` | default | Runs `go vet ./...` and a `gofmt -l` check. Fails if any file is not gofmt-formatted. Does not rewrite files. |
| `install` | default | Copies the current-system binary to `INSTALL_DIR` as `tpx` (`tpx.exe` on Windows). Host-only. |
| `deploy` | default | Not defined. |

### Notes

- **`build` is an alias for `compile`.** `make build` and `make compile` do the same thing, and `make all` runs `compile` too.
- **Binaries keep debug information by default.** Builds use the plain `go build` defaults, so debuggers and stack traces work. The binary is about 10.4 MB as a result.
- **Stripped binaries are optional.** Pass `STRIP=1` to strip debug information (`-ldflags="-s -w"`), which cuts the binary to about 7.1 MB:

  ```sh
  make build STRIP=1          # stripped host binary
  make buildx STRIP=1         # stripped cross-compiled binaries
  make install STRIP=1        # install a stripped binary
  ```

  Stripped binaries have no symbols, so debuggers and stack traces are less informative. `STRIP=true` and `STRIP=yes` also work. Any other value, or no value, leaves debug information in.
- **`install` is host-only.** It never copies cross-compiled binaries. It always runs the full chain first, including the tests.
- **`package` does not cross-compile.** Cross-compiled binaries come only from `make buildx`.

## Helper targets

These are not part of either lifecycle. Run them on their own.

| Target | What it does |
|---|---|
| `buildx` | Cross-compiles for every platform in `PLATFORMS` (see below). Output: `bin/tpx-<os>-<arch>[.exe]`. |
| `uninstall` | Removes the installed `tpx` from `INSTALL_DIR`. Reports if nothing is there. |
| `vet` | Runs `go vet ./...` only. |
| `fmt` | Runs `gofmt -w .`. Rewrites files. |
| `lint` | Runs `vet`, then `fmt`. Rewrites files. |

### Cross-compile targets (`buildx`)

`buildx` builds these platforms:

| GOOS | GOARCH |
|---|---|
| darwin | amd64, arm64 |
| linux | amd64, arm64 |
| windows | amd64, arm64 |

Windows binaries get the `.exe` suffix.

## Variables

Set these on the command line, for example `make install INSTALL_DIR=$HOME/bin`.

| Variable | Default | Purpose |
|---|---|---|
| `INSTALL_DIR` | `/usr/local/bin` (Windows: `$HOME/bin`) | Where `install` and `uninstall` put the binary. |
| `GO` | `go` | The Go command to use. |
| `BINARY` | `tpx` | Base name of the output binary. |
| `BIN_DIR` | `bin` | Output directory. |

The Makefile also derives `HOST_OS`, `HOST_ARCH`, and `BUILT` from `go env`. You do not set these.

### Install directory and sudo

`install` and `uninstall` use `sudo` only when the target directory is not writable. Otherwise they run without it. Set `INSTALL_DIR` to a directory you own to avoid `sudo` altogether.

## Output files

| Path | Produced by |
|---|---|
| `bin/tpx-<os>-<arch>[.exe]` | `compile` (also `build`, `test`, `package`, `verify`, `install`) |
| `bin/tpx-<os>-<arch>[.exe]` for all six platforms | `buildx` |
| `<INSTALL_DIR>/tpx` (or `tpx.exe`) | `install` |

`clean` removes `bin/tpx` and `bin/tpx-*`.

## Examples

```sh
# Build and test
make build
make test

# Full default lifecycle, installed into /usr/local/bin (may prompt for sudo)
make install

# Install without sudo, into a directory you own
make install INSTALL_DIR=$HOME/bin

# Clean rebuild, then install
make clean install INSTALL_DIR=$HOME/bin

# Cross-compile for every platform (on demand only)
make buildx

# Check code quality without changing files
make verify

# Format code (rewrites files)
make fmt

# Preview what would run, without running it
make -n install

# Remove the installed binary
make uninstall INSTALL_DIR=$HOME/bin
```

## Troubleshooting

**`make install` says the directory is not on PATH.** Add it to your `PATH`, or install into a directory that is already on it.

**`make install` prompts for a password.** The `INSTALL_DIR` is not writable by you. Use `INSTALL_DIR=$HOME/bin` or another directory you own.

**`make verify` fails with "not gofmt-formatted".** Run `make fmt` to fix the formatting, then run `make verify` again.

**`make validate` fails.** `go.mod` or `go.sum` is not tidy. Run `go mod tidy`, review the change, and commit it.

**`make deploy` says "No rule to make target".** That is expected. `deploy` is not defined for this project.

**`make install` is slow.** Ix2t runs the full chain, including the tests. To skip tests, install only after `compile`: run `make compile` and copy `bin/tpx-<os>-<arch>` by hand. Changing this would be a Makefile change.

**Windows.** Run `make` from Git Bash or MSYS2, which provide `sh`, `mkdir`, and `install`.
