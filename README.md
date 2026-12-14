# tpx

`tpx` is a command-line tool for creating, inspecting, and deleting VMs on
Proxmox VE. It works with several named environments (for example `staging`,
`prod`, `non-prod`), each with its own Proxmox host and credentials.

VMs are described declaratively in YAML or JSON files. `tpx` validates every file
before it touches Proxmox, clones the VM from a template, applies cloud-init and
resources, tags it, and starts it.

- Behaviour specification: [`doc/spec.md`](doc/spec.md)

## Requirements

- Go 1.26 or later (to build from source)
- A Proxmox VE host with an API token, or a user with password access
- A cloud-init-capable template VM in the target cluster

## Build

```sh
make build
```

The binary is written to `bin/tpx`. Put it on your `PATH` or run it as
`./bin/tpx`. The examples below use `tpx`.

## Quick start

```sh
# 1. Store and validate credentials for an environment (prompts for the values)
tpx auth

# 2. Get a starter document and fill in the placeholders
tpx get vm template -o yaml > web-01.yaml

# 3. Validate and create the VM
tpx create vm -f web-01.yaml

# 4. Inspect and delete it
tpx get vm 200 --env staging
tpx delete --env staging 200
```

## Commands

| Command | Purpose |
|---|---|
| `tpx auth` | Interactive credential setup, followed by a live validation call |
| `tpx auth --env <env> --host <host> --username <user@realm> --password <pw>` | Batch setup with password auth |
| `tpx auth --env <env> --host <host> --token-id <user!tokenname> --secret-id <secret>` | Batch setup with API token auth |
| `tpx auth --set-default <env>` | Make `<env>` the default environment. The environment must already be configured |
| `tpx get vm template [-o json\|yaml\|table]` | Print the starter VM document |
| `tpx get vm <vmid> [--env <env>] [-o json\|yaml\|table]` | Show one VM |
| `tpx create vm -f <file> [-f <file> ...]` | Create VMs from one or more YAML or JSON files |
| `tpx create vm -d <dir>` | Create VMs from every `.yaml`, `.yml`, and `.json` file in a directory |
| `tpx delete [--env <env>] <vmid> [<vmid> ...]` | Delete VMs after a confirmation prompt |
| `tpx delete -f [--env <env>] <vmid> [...]` | Stop running VMs if needed and delete, without a prompt |

### Command options

- `auth` batch mode: `--host` is optional. If omitted, `TPX_HOST` is
  used, then the host in the existing config file. Use either `--username` and
  `--password`, or `--token-id` and `--secret-id`, not both.
- `create vm`:
  - `--task-timeout` (default `15m`): maximum wait for each Proxmox task.
  - `--ssh-check`: after the VM starts, log in over SSH to verify it.
  - `--ssh-timeout` (default `5m`): maximum wait for the SSH check.
  - There is no `--env` flag. The environment comes from
    `metadata.proxmox.env` in each document.
- `delete`:
  - `-f`: skip the prompt and stop any running VM before deleting it.
  - `--env`: environment name. Falls back to `TPX_ENV`, then the default
    environment.
  - `--task-timeout` (default `15m`): maximum wait for each Proxmox task.
- `get vm`:
  - `--env`: environment name. Falls back to `TPX_ENV`, then the default
    environment.
  - `-o`: `json`, `yaml`, or `table`. Defaults to the `output.format` in the
    config file, or `json`.

`get vm <vmid>` returns `vmid`, `name`, `node`, `status`, `template`, `cpus`,
`memory`, `disk`, `tags`, and `uptime-seconds`.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Failure (API error, validation failure, failed delete, failed SSH check) |
| `2` | Usage error (bad flags or arguments) |
| `130` | Interrupted (Ctrl+C) |

## Interactive `auth`

Running `tpx auth` with no flags prompts for:

1. Environment name
2. Host
3. Auth method: `token` (default) or `password`
4. For `token`: token ID (`user!tokenname`) and token secret (input hidden on a terminal)
   For `password`: username (`user@realm`) and password (input hidden on a terminal)
5. Verify SSL certificate: `true` or `false` (default `false`)

The values are saved, then checked with a live API call. If the check fails, the
previous config is restored, or the new file is removed if none existed before.

## Configuration

### File locations

Config files live under `TPX_HOME`, which defaults to
`~/.config/tpx`:

```
${TPX_HOME}/
├── config.yaml             # default environment (optional)
├── staging/config.yaml     # one file per environment
└── prod/config.yaml
```

Directories are created with mode `0700` and files with mode `0600`. Writes are
atomic.

### Per-environment file

```yaml
proxmox:
  host: proxmox.example.com
  user: root@pam
  password: your-password        # or token_name and token_value
  # token_name: mytoken
  # token_value: your-token-value
  verify_ssl: false              # set true to check the TLS certificate
output:
  format: json                   # json | yaml | table
```

For API token auth, use either `token_name: user!tokenname` (with no `user`
needed), or `user` plus `token_name: tokenname`. Both `token_name` and
`token_value` are required.

> **Security note:** in this release, passwords and token secrets are stored in
> plain text in the config file. Protect the `${TPX_HOME}` directory
> accordingly. Prefer API tokens over passwords.

### Credential precedence

1. If `TPX_CONFIG` is set, that file is used instead of the per-environment file.
2. The per-environment file is read.
3. Any `TPX_*` environment variables override its values for the current
   run only. The file on disk is never changed.
4. If no config file exists, the `TPX_*` variables must provide host, user,
   and credentials. They are then saved to `${TPX_HOME}/<env>/config.yaml`.

Token auth is used in preference to password auth when both are present.

### Environment variables

| Variable | Purpose |
|---|---|
| `TPX_HOME` | Config directory (default `~/.config/tpx`) |
| `TPX_ENV` | Environment name, used when `--env` is not given |
| `TPX_CONFIG` | Path to a config file that replaces the per-environment file |
| `TPX_HOST` | Proxmox host |
| `TPX_USER` | Proxmox user (`user@realm`) |
| `TPX_PASSWORD` | Password for password auth |
| `TPX_TOKEN_ID` | Token ID in `user!tokenname` form |
| `TPX_SECRET_ID` | Token secret |
| `TPX_CLOUD_INIT_PASSWORD` | Cloud-init password for `os: linux`. Read once per run. If unset in a terminal, you are prompted with input hidden |

Avoid `--password` and `--secret-id` on the command line. They can end up in
shell history and process listings. Use the interactive prompt, environment
variables, or a file.

### Choosing the environment

For `get vm` and `delete`, the environment is chosen in this order:

1. `--env` flag
2. `TPX_ENV`
3. `default_env` in `${TPX_HOME}/config.yaml`

Set the default with:

```sh
tpx auth --set-default staging
```

Environment names may contain only letters, digits, `_`, and `-`.

## VM document

`tpx get vm template` prints a starter document. Placeholders such as
`<vm-name>` must be replaced before the file will validate. Sample documents
are in [`examples/`](examples/). `vm.yaml` and `vm.json` are the basic pair; the
`*-userdata-*` and `windows-userdata.yaml` files show `specs.userdata`, and the
`*-two-networks.yaml` files show `specs.networks`.

```yaml
apiVersion: tpx/v1beta1
kind: VirtualMachine
metadata:
  name: web-01
  # id: 200                          # optional; next free VM ID is used if omitted (must be >= 100)
  proxmox:
    env: staging                     # environment name (config file to use)
    node: pve1                       # target Proxmox node
    resourceGroup: default-pool      # Proxmox resource pool
  labels:
    os: linux                        # required: windows or linux
    createdBy: alice                 # optional; falls back to $USER
    templateId: "9000"               # required; template VM ID as a tag
    team: platform                   # required
    additionalLabels: web,extra      # optional; comma-separated tags
specs:
  image: 9000                        # template VM ID to clone
  networks:                          # optional; item N -> net N
    - bridge: vmbr0                  # Proxmox bridge name (required)
      mac: AA:BB:CC:DD:EE:01         # optional; Proxmox generates one if omitted
    - bridge: DTPVLANS
  cloud-init:                        # required for os: linux; must be omitted for os: windows
    username: ubuntu                 # required for os: linux
    ssh:
      publicKey: ~/.ssh/id_ed25519.pub   # file path or inline public key
    network:
      ipconfig0:
        ip: 10.0.0.10/24
        gateway: 10.0.0.1
      nameserver: 10.0.0.2
      searchdomain: example.com
    ciupgrade: false                 # required for os: linux; upgrade packages on first boot
    # password: not allowed here. Set TPX_CLOUD_INIT_PASSWORD or enter it at the prompt.
  resources:
    cpu:
      core: 2                        # default 1
      socket: 1                      # default 1
    memory: 4G                       # 4096 (MiB), 4096M, or 4G
    disk: 20G                        # <int>G or <int>M
```

### Field rules

| Field | Rule |
|---|---|
| `apiVersion` | Must be `tpx/v1beta1` |
| `kind` | Must be `VirtualMachine` |
| `metadata.name` | Required |
| `metadata.id` | Optional. If set, must be 100 or higher |
| `metadata.proxmox.env` | Required. Letters, digits, `_`, `-` |
| `metadata.proxmox.node` | Required |
| `metadata.proxmox.resourceGroup` | Required. Proxmox resource pool for the new VM |
| `metadata.labels.templateId` | Required. Matches `[a-zA-Z0-9_-]+` |
| `metadata.labels.team` | Required. Matches `[a-zA-Z0-9_-]+` |
| `metadata.labels.os` | Required. `windows` or `linux`. Must match the template's OS tag |
| `metadata.labels.createdBy` | Optional. Matches `[a-zA-Z0-9_-]+`. Defaults to `$USER` |
| `metadata.labels.additionalLabels` | Optional. Comma-separated, each part matches `[a-zA-Z0-9_-]+` |
| `specs.image` | Required. Numeric template VM ID, not `0` |
| `specs.cloud-init` | Required for `os: linux`: `username` and `ciupgrade` must be set in the document. `password` is never allowed in the document. Must be omitted for `os: windows` |
| `specs.resources.cpu.core` / `socket` | Optional. Positive integers, default `1` |
| `specs.resources.memory` | Required. Bare integer is MiB; or `<int>M`; or `<int>G` |
| `specs.resources.disk` | Required. `<int>G` or `<int>M` |

Unknown fields are rejected. YAML and JSON use the same schema.

### Network

Each interface is an `ipconfigN` block (`ipconfig0`, `ipconfig1`, …). Each
accepts one of these forms:

- **CIDR**: `ip: 10.0.0.10/24`. Do not set `subnet`.
- **Plain IP**: `ip: 10.0.0.10` with a separate `subnet: 24`.
- **DHCP**: `ip: dhcp`. Do not set `gateway` or `subnet`.

A static IP requires a `gateway`. `nameserver` and `searchdomain` are optional.

### NICs (bridges)

`specs.networks` is an optional list of virtual NICs. Any number of entries is allowed.
The list index is the Proxmox device number: item 0 is `net0`, item 1 is `net1`, and so on.
This matches `ipconfigN`, so `ipconfig1` configures the address for `networks[1]`.

- `bridge` (required): the Proxmox bridge to attach to, for example `vmbr0`, `DTPVLANS`, or `env402`.
  Up to 15 characters from `[A-Za-z0-9_.-]`.
- `mac` (optional): a MAC address such as `AA:BB:CC:DD:EE:01`. If omitted, Proxmox generates one.
- `tag` (optional): the VLAN ID, an integer from 1 to 4094. Omit it for an untagged NIC.

Each NIC is written as `model=virtio,bridge=<bridge>[,tag=<vlan>][,macaddr=<mac>]`.

Two checks run before anything is created:

- **Alignment (offline):** when `networks` is set, every `ipconfigN` needs a `networks[N]`
  entry. For example, `ipconfig1` with only one network entry is rejected.
- **Bridges (on the node):** every `bridge` must exist on the target `metadata.proxmox.node`.
  If one does not, the error lists the bridges the node has, such as
  `available bridges: vmbr0, DTPVLANS, env402`. Nothing is cloned. If `networks` is omitted,
the NICs cloned from the template are kept unchanged.

### Tags

The new VM's tags are, in order and without duplicates:

1. The creator (`labels.createdBy`, or `$USER`)
2. The template ID (`labels.templateId`)
3. The OS tag copied from the template (a tag starting with `windows`, `ubuntu`, or `kali`)
4. The team (`labels.team`)
5. Any `additionalLabels`

All tags from the template are removed. If the template has no OS tag, a
warning is printed and no OS tag is set.

### Disk

`disk` is a minimum size. If it is larger than the template's boot disk, the disk
is grown. If it is smaller, `tpx` prints a warning and leaves the disk unchanged.
Disks are never shrunk.

## Creating VMs

```sh
tpx create vm -f web-01.yaml
tpx create vm -f web-01.yaml -f web-02.yaml
tpx create vm -d ./vms
tpx create vm -f web-01.yaml --ssh-check
```

1. **Validate.** Every file is parsed and checked. Problems are reported with the
   file name and field path, all at once. If any file is invalid, nothing is created.
2. **Resolve credentials.** Credentials for every environment used in the files
   are resolved before any API call.
3. **Create in order.** VMs are created in the order the files were given. For `-d`,
   files are sorted by name, and subdirectories are not read. If a VM fails, the
   run stops. VMs created before the failure are kept.

For each VM, the progress steps are: `Cloning`, `Configuring`, `Resizing disk`,
`Cloud-init`, `Tagging`, `Starting`, and `Done`. On a terminal, progress is drawn
as a bar. Otherwise, one line is printed per step.

### SSH check

`--ssh-check` waits for SSH on the VM's first static IP, then logs in with the
cloud-init username and password. The password is never printed. The check
requires at least one static IP in the document. The host key is not verified,
because a new VM has no known host key yet.

For a Windows template (OS tag starting with `windows`), the SSH check is skipped and a
line is printed. Windows guests do not run SSH by default.

### Windows VMs

Set `metadata.labels.os: windows` and leave out `specs.cloud-init`. The template's
`windows-*` tag must match: a `windows` document on a non-Windows template, or a `linux`
document on a Windows template, is refused before anything is cloned. The template's
own admin login is used, so no username or password is sent.

- **No cloud-init.** The template has no Cloudbase-Init, so Proxmox cloud-init settings
  (including `ipconfigN`) would not apply, and `tpx` sends none.
- **Static IPs on Windows** are not applied by `tpx`. Use a DHCP reservation for each MAC
  for now.
- **NICs** use `model=virtio`. The template needs the VirtIO network driver, which is usually
  present in Windows templates prepared for Proxmox.
- **`--ssh-check`** is skipped for Windows, as described above.

## Deleting VMs

```sh
tpx delete --env staging 200 201     # lists the VMs and asks for "y"
tpx delete -f --env staging 200      # stops if running, then deletes
```

- Without `-f`, the VMs to delete are listed and you are asked to type `y` or
  `yes`. Anything else cancels, and nothing is deleted.
- With `-f`, running VMs are stopped before they are deleted.
- A VM ID that does not exist is reported as a warning and skipped.
- If a VM fails to stop or delete, the others still run. The command then exits
  with code `1` and lists the failed IDs.

## JSON Schema

[`schema/create-vm.json`](schema/create-vm.json) is a JSON Schema for the VM
document. Use it with your editor or CI to catch errors before running
`tpx create vm`. `tpx` runs its own validation on every file, so the schema is
optional.

```sh
# Example with check-jsonschema (pip install check-jsonschema)
check-jsonschema --schemafile schema/create-vm.json examples/vm.yaml
```

## Development

```sh
make build        # build bin/tpx
make test         # run all tests
make vet          # go vet
make fmt          # gofmt -w
make lint         # vet and fmt
make clean        # remove bin/
```

Build output goes to `bin/`, which is git-ignored.

### Project layout

```
main.go             entry point; wires signal handling to the CLI
internal/cli/       commands, flags, usage text, exit codes
internal/config/    TPX_HOME, per-environment config.yaml, default env, file modes
internal/auth/      credential resolution, batch and interactive auth, rollback on failed validation
internal/proxmox/   HTTP client (API token and ticket auth), task polling
internal/vm/        document schema and validation, create/get/delete workflows, tags, templates
internal/output/    json, yaml, and table rendering
internal/progress/  progress bar for a terminal, plain lines otherwise
internal/ssh/       optional post-create SSH check
schema/             JSON Schema for the VM document
examples/           sample VM documents
testdata/           valid and invalid sample documents used by tests
doc/                specification
```
