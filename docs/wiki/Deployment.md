# Deployment & Operations

> 🌐 **English** · [简体中文](Deployment-zh.md)

This page covers deploying, configuring, connecting Nodes to, backing up, administering, and upgrading the Tether Hub (`tether-hub`) and Node daemon (`tether-node`). It is intended for users self-hosting and operating Tether day to day.

## Startup Flags

By default, `tether-hub` binds only to loopback (`127.0.0.1:47900`), leaving external access to an HTTPS reverse proxy or tunnel in front of it. All startup flags are defined in `server/cmd/tether-hub/main.go`:

| Flag | Default | Purpose |
|---|---|---|
| `--listen` | `127.0.0.1:47900` | Listen address for the web UI and API (supports both HTTP/1.1 and h2c) |
| `--origin` | *(none, repeatable)* | External HTTPS origin browsers use to reach the Hub (e.g. `https://code.example.com`). Local `http://localhost:<port>` is always allowed automatically. |
| `--data` | `~/.tether/hub` | Hub state directory (also accepted by management subcommands) |
| `--node-bin` | `<dir of tether-hub>/tether-node` | Node binary path for the local Node |
| `--node-root` | *(empty; defaults to `~/.tether/node`)* | State directory for the local Node |
| `--no-local-node` | `false` | Do not register or start a local Node—use for entry-only deployments |
| `--node-dist` | `<dir of tether-hub>/dist` | Cross-platform Node binary directory containing `tether-node_<os>_<arch>` (`.exe` on Windows) for SSH, WSL, Windows native, and Reverse Node updates |
| `--remote-dir` | `.tether` | Directory on SSH and WSL Nodes for binaries and state (relative to the remote home directory, or an absolute path) |
| `--ssh-config` | *(empty; defaults to `~/.ssh/config`)* | SSH config file used for host discovery and SSH connections |

When multiple `--origin` flags are provided, browsers can sign in with passkeys and open WebSockets on every listed origin. The **first** `--origin` is published in the Roster as this Entry's external URL for Node and client discovery; see [Multi-Entry & Failover](Multi-Entry.md).

## Data Directory Layout

Hub and Node state live independently under `~/.tether/hub` and `~/.tether/node` by default, both created with mode `0700`.

### Hub Directory (`~/.tether/hub`)

Only `identity.pem` and `hub.db` require persistent backups; all other files are runtime state (see `server/hub/hub.go`):

| Path | Mode | Purpose |
|---|---|---|
| `identity.pem` | `0600` | Hub P-256 identity private key (PKCS#8 PEM); also the Roster root key for a single-Entry deployment or the first Entry |
| `hub.db` | SQLite | Stores Roster statements, the Roster root, device last-seen timestamps, Node transport configs, logged-out tickets, and custom model pricing |
| `admin.sock` | Unix socket | Local management channel used by `tether-hub approve\|deny\|pairings\|devices\|revoke` |
| `hub.lock` / `hub.pid` | `0600` | Exclusive single-instance lock and current PID, preventing two Hubs from sharing one data directory |
| `ssh/` | `0700` | OpenSSH `ControlMaster` multiplexing socket directory (`ControlPath=<data>/ssh/<host hash>`, not enabled on Windows) |

### Node Directory (`~/.tether/node`)

All Node daemon state, agent Sessions, and local sockets live under `--root` (see `server/node/daemon.go`):

| Path | Mode | Purpose |
|---|---|---|
| `state.db` | SQLite | Workspaces, Sessions, timelines, tasks, usage records, watches, terminal metadata, and local Roster copy |
| `node_key.pem` | `0600` | Node's own P-256 identity private key (generated for local, SSH, and Reverse Nodes alike) |
| `entries.json` | `0600` | Roster root public key and bootstrap Entry saved by Reverse Nodes; legacy `hub.json` is migrated and deleted on startup |
| `node.log` | `0600` | Background daemon stdout and stderr log |
| `run/node.sock` | `0600` | Owner-channel Unix socket used by `attach`, `stop`, and `tether-node admin` |
| `run/node.lock` | `0600` | Exclusive daemon lock that also records the current PID |
| `run/tmux.sock` | Unix socket | Dedicated `tmux` socket for persistent terminals when `tmux` is installed on the host |
| `orch/s.sock` | `0600` | Dedicated agent orchestration socket exposing only `/internal/orch/*` |
| `orch/tether-node` | `0700` | Copy of the daemon binary written at startup for sandboxed agents to invoke (`.exe` on Windows) |
| `bin/<build>/` | `0755` | Immutable build directory used when Entries push updates to a Reverse Node |
| `attachments/` | — | Session message attachment storage |
| `review/blobs/` | — | Content-addressed file objects for review baselines |
| `browser/profile/` | — | Persistent profile directory for the managed headless browser |
| `probe/` | — | Working directory for probing agent CLI capabilities |
| `scripts.json` | — | Node-level shared project scripts manifest |
| `discussion-modes.json` | — | Optional user-level custom discussion mode manifest |

macOS caps a socket path at 103 bytes (Linux and Windows at 107). When `--root` is too deep for that, such as the desktop's standalone data directory `~/Library/Application Support/io.github.kheesu.tether.desktop/standalone-node`, `run/node.sock` and `run/tmux.sock` move to `~/.tether/run/<directory hash>/` and `orch/s.sock` to another such directory; the Hub's `ssh/` does the same. Every other file stays put.

On SSH and WSL Nodes, `<remote-dir>` (default `~/.tether`) is split into two subtrees: `bin/<build>/tether-node` holds immutable versioned binaries, and `node/` is the Node state directory described above.

## One-Line Installation

The fastest way to install Tether on Linux, macOS, or Windows is the unified setup script from GitHub Releases.

### Linux & macOS (`setup.sh`)

```bash
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh | sh
```

When run interactively, `setup.sh` asks which role this host will play and downloads only the minimal artifact required:
- **Hub + local Node** (`--role hub`), **entry-only** (`--role entry`), or **backup Entry** (`--role join`): downloads `tether_<version>_<os>_<arch>.tar.gz`, verifies it against `SHA256SUMS`, atomically replaces `~/.tether/app/`, creates symlinks in `~/.local/bin/`, and execs `tether-hub setup`.
- **Reverse Node** (`--role node`): downloads only the standalone `tether-node_<os>_<arch>` binary into `~/.tether/app/tether-node`, verifies `SHA256SUMS`, symlinks `~/.local/bin/tether-node`, and execs `tether-node setup`.

Non-interactive / scripted flags:

```bash
# Reverse node with pre-filled Hub URL and no prompts
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh \
  | sh -s -- --role node --hub https://code.example.com --yes

# Pin a version and forward extra arguments after -- to the setup wizard
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh \
  | sh -s -- --role entry --version v0.11.0 --yes -- --origin https://code.example.com
```

### Windows Reverse Node (`setup.ps1`)

```powershell
$env:TETHER_HUB="https://code.example.com"; irm https://github.com/kheesu/Tether/releases/latest/download/setup.ps1 | iex
```

`setup.ps1` downloads `tether-node_windows_<arch>.exe`, verifies `SHA256SUMS`, installs into `%LOCALAPPDATA%\Tether\bin\`, adds that directory to the user `PATH`, and launches `tether-node setup` (no Administrator privileges required).

## Getting the Binaries

Each GitHub Release ships Hub archives (`tether_<version>_linux_amd64.tar.gz`, `linux_arm64`, `darwin_arm64`, `darwin_amd64`), six standalone Node binaries (`tether-node_<os>_<arch>[.exe]`), `setup.sh`, `setup.ps1`, and a unified `SHA256SUMS` covering every release file. Each Hub archive contains `tether-hub`, the local Node `tether-node`, and `dist/` (`tether-node_<os>_<arch>`, which the Hub uses to install and upgrade SSH, WSL, Windows, and Reverse Nodes). Keep all three in the **same directory**, because `tether-hub` looks beside itself for `tether-node` and `dist/` by default (`--node-bin` and `--node-dist`). You can also build the same `bin/` layout from source with `make build`.

## Background Service & Logs

Both `tether-hub` and `tether-node` include built-in `service` and `logs` subcommands for managing a per-user background service without root/Administrator privileges:

```bash
# Hub: pass hub startup flags after --
tether-hub service install -- --origin https://code.example.com
tether-hub service status
tether-hub logs [-n 50] [-f]
tether-hub service uninstall

# Reverse Node: always registers `tether-node serve` (optionally with --root DIR)
tether-node service install [--root ~/.tether/node]
tether-node service status
tether-node logs [-n 50] [-f]
tether-node service uninstall
```

Re-running `service install` replaces the unit definition and restarts the service.

| Platform | Service Backend | Unit / Task Path | Logs Source (`logs`) |
|---|---|---|---|
| **Linux** | `systemd --user` | `~/.config/systemd/user/<name>.service` | `journalctl --user -u <name>.service` |
| **macOS** | `launchd` (`gui/<uid>`) | `~/Library/LaunchAgents/io.github.kheesu.<name>.plist` | `~/Library/Logs/Tether/<name>.log` |
| **Windows** | Task Scheduler (at logon, least privilege; no battery or run-time limits, restarts after a crash) | `\Tether\<name>` | `~/.tether/node/node.log` (`hub.log` for Hub) |

On Linux, enable user lingering (`sudo loginctl enable-linger "$USER"`) so user units keep running after you disconnect from SSH; `service status` warns if linger is disabled. If `systemd --user` is unavailable on a minimal container/host, `service install` reports the error along with the equivalent foreground command.

## Manual Service Templates

Ready-to-use service templates for macOS (`launchd`) and Linux (`systemd` user units) remain available under `deploy/` in the repository if you prefer managing unit files manually. Copy the relevant template and replace the placeholder domain and username.

### macOS (`launchd`)

The template is `deploy/launchd/io.github.kheesu.tether-hub.plist`. Place `tether-hub` (along with `tether-node` and `dist/` as needed) in `/usr/local/bin/`, then copy the plist into your user LaunchAgents directory:

```bash
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
cp deploy/launchd/io.github.kheesu.tether-hub.plist ~/Library/LaunchAgents/
```

Edit `~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist`:
- Replace `https://YOUR_DOMAIN_HERE` after `--origin` with your external HTTPS origin (add more `--origin` pairs if needed).
- Replace `/Users/YOUR_USER/Library/Logs/tether-hub.log` in both `StandardOutPath` and `StandardErrorPath` with your actual home directory path (`launchd` does not expand `~`).
- For an entry-only host that does not run a local Node, append `<string>--no-local-node</string>` inside `ProgramArguments`.

The template sets `RunAtLoad` and `KeepAlive` by default. Load, inspect logs, and reload after edits:

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist
tail -f ~/Library/Logs/tether-hub.log

# Reload after editing the plist
launchctl bootout gui/$(id -u)/io.github.kheesu.tether-hub
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist
```

### Linux (`systemd` User Unit)

The template is `deploy/systemd/tether-hub.service`, which launches `%h/.local/bin/tether-hub` with `Restart=on-failure` and `RestartSec=5`. Install `tether-hub` (plus `tether-node` and `dist/` as needed) into `~/.local/bin/`, then copy the unit file:

```bash
mkdir -p ~/.config/systemd/user
cp deploy/systemd/tether-hub.service ~/.config/systemd/user/
```

Edit `~/.config/systemd/user/tether-hub.service` to replace `https://YOUR_DOMAIN_HERE`; on an entry-only host, append `--no-local-node` to `ExecStart`. Enable the unit and user lingering so it stays running across logouts and reboots:

```bash
systemctl --user daemon-reload
systemctl --user enable --now tether-hub.service
sudo loginctl enable-linger "$USER"
journalctl --user -u tether-hub.service -f
```

## HTTPS and Entry-Only Deployment

Browser passkeys require a secure context (HTTPS or `localhost`), so remote access to the Hub must sit behind an HTTPS reverse proxy or tunnel whose external URL matches `--origin`:

- **Tailscale Serve (recommended, restricted to your tailnet)**: Run `tailscale serve --bg http://127.0.0.1:47900` and pass the assigned `https://<host>.<tailnet>.ts.net` URL to `--origin`.
- **Cloudflare Tunnel (public HTTPS without a public IP or open ports)**: Map your hostname to `http://127.0.0.1:47900` in `~/.cloudflared/config.yml` or the Zero Trust dashboard, run `cloudflared tunnel run`, and pass `https://<your-domain>` to `--origin`.
- **Caddy (public IP with your own domain)**: Configure `/etc/caddy/Caddyfile` with response buffering disabled so streaming events arrive immediately (Caddy handles WebSockets automatically):

```caddyfile
code.example.com {
	reverse_proxy 127.0.0.1:47900 {
		flush_interval -1
	}
}
```

**Entry-only deployment (`--no-local-node`)**: If a lightweight VPS serves strictly as a Hub Entry without running coding agents locally, start `tether-hub` with `--no-local-node`. You do not need a local `tether-node` binary and no local Node is registered. Keep `dist/` beside `tether-hub` if you still want this Entry to push automatic updates to Reverse Nodes.

## Adding Nodes

![Outbound Hub-connected nodes vs. Reverse Nodes behind NAT](../assets/node-modes-en.svg)

Tether supports five Node connection modes. The first four are dialed outbound by the Hub (configured in **Settings → Machines** or via `NodeService.AddNode`), while the fifth dials outbound from the Node back to the Hub.

### Local Node

Unless `--no-local-node` is set, the Hub automatically registers its own host as the local Node on startup (the ID is the lowercase slug of the first hostname label, e.g. `Mac-mini.local` → `mac-mini`, persisted in `hub.db` as `local_node_id`). `LocalDialer` (`server/hub/nodes/dial.go`) runs `<node-bin> attach` to start and connect to the local daemon. The local Node cannot be removed while enabled.

### SSH Node (Linux / macOS)

The Hub connects to remote hosts using the system OpenSSH client—reusing `~/.ssh/config`, `ProxyJump`, `ssh-agent`, and keys—with `ControlMaster=auto` (`ControlPersist=10m`, except when the Hub runs on Windows; see `server/hub/sshx/sshx.go`). In the UI, pick a host discovered by `ListSshHosts` or enter `[user@]host` directly.

`RemoteDialer` (`server/hub/nodes/remote.go`) handles first-time setup automatically with no remote runtime prerequisites and no SFTP dependency:
1. Runs `uname -sm` to detect OS and architecture (30 s timeout), selects `tether-node_<os>_<arch>` from `--node-dist`, and computes the first 12 hex characters of its SHA-256 as the build ID.
2. Checks whether `<remote-dir>/bin/<build>/tether-node` already exists via `test -x`. If missing, streams it with `dd of=….partial bs=65536` (5 min timeout), runs `chmod 700`, verifies `sha256sum` (`shasum -a 256` on macOS), and atomically moves it into place with `mv`.
3. Executes `<remote-dir>/bin/<build>/tether-node attach --root <remote-dir>/node` and establishes an h2c connection over its stdio.

### WSL Distro Node

A WSL distribution connects as an independent Node using the same `RemoteDialer` install-and-attach pipeline prefixed with `wsl.exe -d <distro> --exec`:
- **Hub running on Windows**: Leave the SSH target blank and enter only the WSL distro name; the Hub runs `wsl.exe -d <distro> --exec …` locally (with `WSL_UTF8=1`).
- **WSL on a remote Windows host**: Fill in both the SSH target and the WSL distro name; the Hub runs `ssh <host> wsl.exe -d <distro> --exec …`.

Because Windows OpenSSH passes command lines through its default shell first, each step executes a single binary with plain-character arguments (`A-Za-z0-9._/=-`)—never shell scripts—and queries `printenv HOME` to obtain the absolute home path inside the distro. Distro names must match `^[A-Za-z0-9._-]{1,64}$`.

### Windows Native Node

When you add an SSH Node with no WSL distro and remote `uname -sm` fails (for a reason other than an SSH exit code 255 disconnect), the Hub automatically runs a PowerShell probe (`server/hub/nodes/winprobe.go`) to check whether the target is Windows and collect its CPU architecture, OpenSSH `DefaultShell`, and installed WSL distros. Confirmed Windows hosts are handled by `server/hub/nodes/windows.go`:
- **Prerequisites**: Remote OpenSSH `DefaultShell` must be `cmd.exe`, Windows PowerShell, or PowerShell 7 (shells like Git Bash rewrite command lines; the Hub returns an explicit error pointing to `HKLM\SOFTWARE\OpenSSH\DefaultShell`), and `sshd` must have the SFTP subsystem enabled.
- **Install and launch**: Checks whether the build exists via PowerShell `Test-Path`; if missing, uploads `.partial` using `sftp -b -` with incremental `-mkdir` and `rename` to `tether-node.exe`. It then launches `.\.tether\bin\<build>\tether-node.exe attach --root .\.tether\node` (or an absolute `C:\…` path). When spawning the daemon, the Node detaches from the OpenSSH job object so it stays alive in the background.
- **Caveats**: Under Win32-OpenSSH public-key logins, Windows Credential Manager and DPAPI are unavailable (affecting `git push` or `gh` when backed by Git Credential Manager, but not file-based agent credentials). Windows lacks `tmux`, so terminals do not persist across daemon restarts. The Unix socket path under `--root` must stay shorter than 108 bytes.

### Reverse Node (`tether-node join` + `serve`)

Use Reverse Nodes for machines behind NAT, without a public IP, or where you do not want to expose `sshd`. The Node initiates an outbound connection to the Hub (see `server/node/join.go`, `server/cmd/tether-node/main.go`).

1. **Initial enrollment**: Run on the target machine:

```bash
tether-node join https://code.example.com [--title gpu-box] [--root ~/.tether/node]
```

Only `https://` URLs are accepted by default (except loopback `localhost` / `127.0.0.1` / `::1`); pass `--allow-insecure-http` explicitly for plain-HTTP LAN setups. The command generates `<root>/node_key.pem`, verifies and pins the Hub's identity public key, and prints a 6-digit verification code.
2. **Approve**: Enter the 6-digit code manually in the approval card on any signed-in web or Android client, or run `tether-hub approve <6-digit-code>` on the Hub host. Once approved, the Node writes the Roster root and bootstrap Entry to `<root>/entries.json` (`0600`). If the machine is already pinned to a different Hub, delete `entries.json` manually before joining a new Hub.
3. **Run persistently**: Run `tether-node service install` (passing `--root` if you used a custom directory), or start `tether-node serve` with your own unit (on Linux, the `deploy/systemd/tether-node.service` template is still available):

```bash
tether-node service install
# On Linux, keep user services running after SSH logout:
sudo loginctl enable-linger "$USER"
```

When `tether-node serve` starts, it checks `<root>/bin/<build>/` for a newer installed build pushed by an Entry (higher release version when both are release builds, otherwise the most recently installed build) and switches to it immediately so service restarts do not fall back to the initially installed binary. The legacy `--connect` flag from older service units is deprecated (kept as a no-op for backward compatibility); `serve` automatically connects to every Entry with a configured origin in `entries.json` and the Roster.

## Backup and Restore

All persistent Hub state resides in `<data>/identity.pem` and `<data>/hub.db`. `tether-hub backup` and `tether-hub restore` package them using `age` scrypt passphrase encryption and support live online backups while the Hub is running (`server/hub/backup.go`, `server/cmd/tether-hub/backup.go`).

```bash
# Online backup (SQLite VACUUM INTO consistent snapshot + age passphrase encryption)
tether-hub backup [--data ~/.tether/hub] --out ~/tether-hub.age

# Non-interactive usage (e.g. cron jobs) via environment variable
TETHER_BACKUP_PASSPHRASE='your-strong-passphrase' tether-hub backup --out ~/tether-hub.age
```

**Stop the Hub before restoring** (the command checks `admin.sock` and refuses to run if the Hub is still active):

```bash
# Restores directly into an empty target directory; pass --force for a non-empty directory
# (the previous directory is moved to <DIR>.bak-YYYYMMDD-HHMMSS)
tether-hub restore [--data ~/.tether/hub] --in ~/tether-hub.age [--force]
```

Restore validates the `tether-backup-v1` header and decrypts the archive completely before touching the target directory, so a wrong passphrase or corrupted file leaves existing data untouched. Backups do **not** include `~/.ssh` private keys, per-Node session databases (`~/.tether/node/state.db`), or local client configs. In multi-Entry deployments, always keep an off-site backup of the **root Entry**—see [Multi-Entry & Failover](Multi-Entry.md).

## Management Commands

While the Hub is running, the local owner can manage device pairings, Node/Entry enrollments, and authorized devices via `tether-hub` subcommands over `<data>/admin.sock` (`server/cmd/tether-hub/admin.go`). Every subcommand accepts `--data DIR` for non-default data directories:

| Command | Purpose |
|---|---|
| `tether-hub pairings` | List all pending device pairings and Node/Entry enrollments (with 6-digit code, source IP, proof status, and remaining TTL) |
| `tether-hub approve <CODE>` | Approve a device pairing, Reverse Node enrollment, or new Entry join by 6-digit code (or request ID) |
| `tether-hub deny <CODE>` | Reject the corresponding pairing or enrollment request |
| `tether-hub devices` | List all authorized devices in the Roster with type, pairing time, and last-seen time on this Entry |
| `tether-hub revoke <DEVICE>` | Revoke a device (`<ID>` or `devices/<ID>`), removing it from the Roster and immediately disconnecting all active sessions |

Two additional offline/initialization subcommands—`tether-hub entry join` and `tether-hub roster reset`—are documented in [Multi-Entry & Failover](Multi-Entry.md). If all Entries are unreachable, you can inspect Sessions and approve tool calls directly on a Node with `tether-node admin`; see [Node Internals](Node-Internals.md).

## Upgrading

For routine upgrades, run on the Hub host:

```bash
tether-hub upgrade --check              # is there a newer release?
tether-hub upgrade                      # install the latest release and restart the service
tether-hub upgrade --version 0.1.0      # install a given release, also an older one
```

It downloads the Hub archive for this platform from the GitHub release, checks it against `SHA256SUMS`, swaps it in for the directory of the running `tether-hub` (`~/.tether/app` for a `setup.sh` install), keeps the old programs in `<dir>.prev`, restarts the `tether-hub` background service and waits for the Hub to answer. The data directory is left alone, so paired devices, passkeys and the Roster carry over and nobody signs in again. `--no-restart` installs without restarting; `--force` reinstalls the same release or replaces a development build. The restart stops agent turns running on the Hub's own Node, so run it when they are idle. To go back, stop the service and move `<dir>.prev` into place.

Doing it by hand works the same way: replace `tether-hub`, the local `tether-node`, and the cross-platform binaries in `dist/` on the Hub host, then restart the Hub—you do not need to log into remote machines manually. On reconnect, the Hub compares each Node's reported version and build hash: between release versions (`MAJOR.MINOR.PATCH`), Nodes **only upgrade forward**; if either side is a dev build, replacement follows the build hash (dev builds for Reverse Nodes are pushed only by the Roster root Entry). Idle Nodes upgrade immediately (local/SSH Nodes hand off to the new build; Reverse Nodes receive the push and switch in place). If any Turn is active, the Node is marked pending update and upgrades automatically as soon as the last active Turn finishes. Old build directories are cleaned up automatically on Node startup. See [Node Internals](Node-Internals.md) for build hash and process handoff details.


## Related Pages

- [Network Topology & Data Paths](Network-Topology.md) — connection paths, WebSocket bridges, and default ports across clients and Nodes
- [Multi-Entry & Failover](Multi-Entry.md) — multi-Entry setup, Roster sync, automatic client failover, and root Entry recovery
- [Security Model](Security.md) — authentication, pairing rules, ticket renewal, proxy isolation, and threat model
- [Node Internals](Node-Internals.md) — build hashes, in-place upgrades, and `tether-node admin` emergency access
