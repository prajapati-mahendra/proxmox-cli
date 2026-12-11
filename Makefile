BINARY  := tpx
BIN_DIR := bin
GO      := go

# Optional stripped binaries: make build STRIP=1 (or STRIP=true / yes).
# -s drops the symbol table and -w drops DWARF debug info. Off by default so debugging works.
STRIP ?= 0
ifneq ($(filter 1 true yes,$(STRIP)),)
  GO_LDFLAGS := -ldflags="-s -w"
endif

# Windows_NT is set by Windows itself. On Windows, run make from Git Bash or MSYS2,
# which provides sh, mkdir, and install.
ifeq ($(OS),Windows_NT)
  INSTALL_DIR ?= $(HOME)/bin
else
  INSTALL_DIR ?= /usr/local/bin
endif

# Build output is named tpx-<GOOS>-<GOARCH>[.exe] for the host platform.
HOST_OS   := $(shell $(GO) env GOOS)
HOST_ARCH := $(shell $(GO) env GOARCH)
ifeq ($(HOST_OS),windows)
  EXT := .exe
else
  EXT :=
endif
BUILT := $(BIN_DIR)/$(BINARY)-$(HOST_OS)-$(HOST_ARCH)$(EXT)

# Targets for buildx (cross-compile), written as GOOS/GOARCH.
PLATFORMS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64

# ---------------------------------------------------------------------------
# Lifecycles, modelled on Maven's built-in lifecycles.
#
#   clean:    pre-clean -> clean -> post-clean
#   default:  validate -> initialize -> generate-sources -> compile
#             -> test-compile -> test -> package -> verify -> install -> deploy
#
# Running a phase runs every earlier phase of its lifecycle first, in order:
#   make install        validate ... verify, then install
#   make clean install  clean lifecycle, then default lifecycle up to install
#
# Each phase depends only on the phase before it, so the chain is the ordering.
# .NOTPARALLEL keeps `make -j` from running phases of one chain side by side.
#
# Phases that have no work in this project are omitted (pre-clean, post-clean,
# generate-sources, process-*, pre/post-integration-test, deploy). See README.
# ---------------------------------------------------------------------------

.NOTPARALLEL:
.PHONY: all build buildx install uninstall test vet fmt lint clean \
        validate initialize generate-sources compile test-compile test \
        package verify

all: compile

# Kept as an alias for compile so existing `make build` usage still works.
build: compile

# --- clean lifecycle -------------------------------------------------------

# Remove only what this Makefile builds: bin/tpx and bin/tpx-<os>-<arch>[.exe].
# bin/ itself is removed only if nothing else is left in it.
clean:
	rm -f $(BIN_DIR)/$(BINARY) $(BIN_DIR)/$(BINARY)-*
	rmdir $(BIN_DIR) 2>/dev/null || true

# --- default lifecycle -----------------------------------------------------

# validate: go.mod and go.sum are tidy (fails without changing them).
validate:
	$(GO) mod tidy -diff

# initialize: create the output directory.
initialize: validate
	@mkdir -p $(BIN_DIR)

# generate-sources: no code generation in this project yet.
generate-sources: initialize

# compile: build the host binary into bin/tpx-<os>-<arch>[.exe].
compile: generate-sources
	$(GO) build $(GO_LDFLAGS) -o $(BUILT) .

# test-compile: compile the test binaries without running any test.
test-compile: compile
	$(GO) test -count=1 -run '^$$' ./...

# test: run the unit tests.
test: test-compile
	$(GO) test ./... -count=1

# package: the host binary is already produced by compile, so package only adds the test gate.
# Cross-compiled binaries are not part of the lifecycle; request them explicitly with make buildx.
package: test

# verify: quality gates. Checks and fails instead of rewriting files.
verify: package
	$(GO) vet ./...
	@out=$$(gofmt -l .); \
	if [ -n "$$out" ]; then echo "not gofmt-formatted (run make fmt):"; echo "$$out"; exit 1; fi

# install: copy the host build into INSTALL_DIR as plain tpx (tpx.exe on Windows).
# Default INSTALL_DIR is /usr/local/bin, or $HOME/bin on Windows. sudo is used only when the
# directory is not writable. Override with: make install INSTALL_DIR=<dir>
install: verify
	@dir="$(INSTALL_DIR)"; \
	S=""; \
	if [ ! -w "$$dir" ] && { [ -e "$$dir" ] || [ ! -w "$$(dirname "$$dir")" ]; }; then S=sudo; fi; \
	$$S mkdir -p "$$dir" && \
	$$S install -m 0755 $(BUILT) "$$dir/$(BINARY)$(EXT)" && \
	echo "installed $$dir/$(BINARY)$(EXT)"; \
	case ":$$PATH:" in *":$$dir:"*) ;; *) echo "note: $$dir is not on PATH";; esac

# deploy: not defined. There is no remote repository to publish to.

# --- helper targets (not lifecycle phases) ---------------------------------

# buildx: cross-compile for every platform in PLATFORMS, on demand only.
# Output: bin/tpx-<os>-<arch>[.exe]. Not part of the lifecycle; install is always host-only.
buildx:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		ext=""; if [ "$$os" = windows ]; then ext=.exe; fi; \
		out="$(BIN_DIR)/$(BINARY)-$${os}-$${arch}$$ext"; \
		echo "building $$out"; \
		GOOS=$$os GOARCH=$$arch $(GO) build $(GO_LDFLAGS) -o "$$out" . || exit 1; \
	done

# Remove only the installed tpx (tpx.exe on Windows) from INSTALL_DIR. Uses sudo only when
# that file's directory is not writable. Override the directory with INSTALL_DIR=<dir>.
uninstall:
	@dir="$(INSTALL_DIR)"; \
	target="$$dir/$(BINARY)$(EXT)"; \
	if [ ! -e "$$target" ]; then echo "nothing to remove: $$target does not exist"; exit 0; fi; \
	S=""; \
	if [ ! -w "$$dir" ]; then S=sudo; fi; \
	$$S rm -f "$$target" && echo "removed $$target"

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

lint: vet fmt
