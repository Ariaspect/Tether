<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-light.svg" />
    <img alt="Tether logo" src="docs/assets/logo-light.svg" width="96" />
  </picture>
</p>

<h1 align="center">Tether</h1>

<p align="center">
  <strong>A self-hosted hub for coding agents.</strong><br />
  Sign in to Claude Code, Codex and friends once, on one always-on machine, and point them at any machine you can SSH into. Follow, steer and approve from the browser, desktop or Android.
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/kheesu/Tether?style=flat-square&color=d97757" alt="License" /></a>
  <img src="https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.27+" />
  <img src="https://img.shields.io/badge/Clients-Web%20%7C%20Desktop%20%7C%20Android-3fc076?style=flat-square" alt="Clients: Web, Desktop, Android" />
</p>

<p align="center">
  <a href="#quick-start">Quick Start</a> ·
  <a href="docs/wiki/Home.md">Documentation</a> ·
  <a href="docs/wiki/Remote-Targets.md">Remote targets</a> ·
  <a href="CHANGELOG.md">Changelog</a>
</p>

Tether is a fork of [Trizano](https://github.com/1molchuan/Trizano) by 1molchuan. It keeps Trizano's hub, nodes, clients and multi-agent features, and adds two things:

- **Agents run on the hub and work on remote machines.** A workspace can live on any SSH host (`deck:~/project`). The agent runs on the hub, where its CLI is installed and signed in, while its shell commands and file edits happen on the remote machine, which needs nothing installed. Sessions and their history stay on the hub, so they survive a laptop that sleeps or a machine that drops off the network. See [Remote targets](docs/wiki/Remote-Targets.md).
- **English interface.** The Web, Desktop and Android clients, the hub and the node default to English. Chinese stays available under **Settings → Language**.

## Highlights

- **All your machines in one place.** Manage local machines, SSH servers, WSL distros, Windows hosts and reverse nodes behind NAT from one sidebar, with live CPU, memory, network and disk figures. The hub installs and upgrades nodes on its own.
- **Remote targets.** Run an agent on the hub against a workspace on another machine, over plain SSH.
- **Pick up from any device.** Start a session at your desk, then approve a tool call, queue follow-ups or steer a running turn from your phone. The Android app keeps its connection without Google Play Services and can approve or deny straight from a notification.
- **Agent controls probed live.** Models, reasoning effort, fast mode and permission modes are read from each CLI, never hard-coded. Any agent's own TUI can also be opened in a persistent terminal.
- **Cross-node delegation.** Agents hand subtasks to other agents on local or remote machines. Each runs as a subagent session in its own Git worktree and reports back.
- **Discussion rooms.** Put Claude Code, Codex, Antigravity, OpenCode or Copilot in one room for round tables, debates, reviews or tournaments, or script your own flow in Starlark.
- **Built-in IDE and review.** A Monaco workbench with hunk-by-hunk review independent of `git stage`, persistent tmux terminals, dev-server preview with element annotation, and a worktree-aware Git graph.
- **Passwordless and multi-entry.** The Web client signs in with passkeys, Desktop and Android with device keys. Several entry machines can share one signed roster, and clients fail over when one goes down.

## Agents and clients

Tether drives the agent CLIs that are already installed and signed in. It never stores or proxies your model accounts or API keys.

| Agent | CLI | Protocol | Remote targets |
|---|---|---|---|
| **Claude Code** | `claude` | `stream-json` with the control protocol | Yes |
| **Codex** | `codex` | `codex app-server` JSON-RPC | Not yet |
| **Antigravity** | `agy` | ACP (`agy acp`) | Not yet |
| **OpenCode** | `opencode` | ACP (`opencode acp`) | Not yet |
| **GitHub Copilot** | `copilot` | ACP (`copilot --acp`) | Not yet |

| Client | Platforms | Sign-in |
|---|---|---|
| **Web** | Any current browser (Chrome 132+, Safari 18.4+) | Passkey |
| **Desktop** | macOS (Apple Silicon), Windows x64, Linux x64 | Device key, with failover between entries |
| **Android** | Android 12+ (API 31+), no Google Play Services needed | Hardware-backed device key, with failover between entries |

## Architecture

<p align="center">
  <img src="docs/assets/arch-en.svg" alt="Tether architecture" width="96%" />
</p>

- **Hub (`tether-hub`)** listens only on `127.0.0.1` (port `47900` by default), behind HTTPS from Tailscale Serve, a Cloudflare Tunnel or Caddy. It handles sign-in, the API, the Web UI and event aggregation.
- **Nodes (`tether-node`)** run on local, SSH, WSL, Windows or reverse-connected hosts and own agent processes, terminals, files and Git. The hub's own node also runs the agents for workspaces on remote targets.
- **One entry point.** Clients talk only to the hub, which routes requests to each node by path prefix (`/nodes/{node}/`). See [Architecture](docs/wiki/Architecture.md) and [Network Topology](docs/wiki/Network-Topology.md).

## Quick Start

Install at least one agent CLI (`claude`, `codex`, `agy`, `opencode` or `copilot`) and sign in to it on the machine where it will run.

Build from source (Go 1.27, Node 24, pnpm 12 and `buf`):

```bash
git clone https://github.com/kheesu/Tether.git && cd Tether
pnpm install
make build              # bin/: the hub with the Web UI, the local node, node binaries for six platforms
bin/tether-hub setup    # guided setup: hub and local node, entry only, backup entry, or reverse node
```

Or, from a published release:

```bash
# Linux & macOS (hub or reverse node)
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh | sh
```

```powershell
# Windows (reverse node, in PowerShell)
irm https://github.com/kheesu/Tether/releases/latest/download/setup.ps1 | iex
```

Then open the hub's URL in a browser (locally, use `localhost`, not `127.0.0.1`), install the Android APK, or choose **Connect to hub** in the Desktop app. Approve the first device's six-digit pairing code on the hub machine with `tether-hub approve <code>`; after that, any signed-in client approves new devices in one click.

[Getting Started](docs/wiki/Getting-Started.md) walks through it step by step, and [Deployment](docs/wiki/Deployment.md) covers always-on setups.

## Documentation

| For | Pages |
|---|---|
| **New users** | [Getting Started](docs/wiki/Getting-Started.md) · [Concepts](docs/wiki/Concepts.md) · [Daily Use](docs/wiki/Daily-Use.md) · [FAQ](docs/wiki/FAQ.md) |
| **Self-hosting** | [Deployment](docs/wiki/Deployment.md) · [Remote Targets](docs/wiki/Remote-Targets.md) · [Network Topology](docs/wiki/Network-Topology.md) · [Multi-Entry](docs/wiki/Multi-Entry.md) · [Security](docs/wiki/Security.md) |
| **Internals** | [Architecture](docs/wiki/Architecture.md) · [Event Sync](docs/wiki/Event-Sync.md) · [Node Internals](docs/wiki/Node-Internals.md) · [Node Services](docs/wiki/Node-Services.md) · [Agent Drivers](docs/wiki/Agent-Drivers.md) · [Orchestration](docs/wiki/Orchestration.md) · [Discussion Rooms](docs/wiki/Discussion-Rooms.md) · [Client Internals](docs/wiki/Client-Internals.md) |
| **Contributors** | [Development](docs/wiki/Development.md) · [Contributing](CONTRIBUTING.md) · [Roadmap](docs/wiki/Roadmap.md) · [Hub-run agents design](docs/hub-agents.md) |

## Development

| Directory | Contents |
|---|---|
| `proto/` | API contracts (Protobuf and Connect); `make gen` generates the Go and TypeScript code |
| `server/` | Go backend: hub (`cmd/tether-hub`, `hub/`), node (`cmd/tether-node`, `node/`), agent drivers (`node/driver/`), remote targets (`node/target/`) |
| `web/` | Web client (React 19, Vite, Tailwind v4) |
| `android/` | Android client (Kotlin, Jetpack Compose) |
| `desktop-go/` | Desktop client (MyGo); embeds the Web UI and can run the hub in-process |
| `deploy/` | `launchd` and `systemd` service templates |
| `scripts/i18n/` | Tools that keep the English text and the Chinese catalogs in step |

```bash
pnpm install
make test       # go vet (also for Windows), go test -race, and the web typecheck
make dev        # terminal 1: hub on 127.0.0.1:47900 with a local node
make dev-web    # terminal 2: Vite on localhost:5733, proxying the API to the hub
```

Tests run against fake agent CLIs in `server/hub/testdata/` and never call real agents. [Development](docs/wiki/Development.md) has the full toolchain and the Desktop and Android commands.

## License and credits

- Tether is licensed under the [GNU Affero General Public License v3.0](LICENSE), like [Trizano](https://github.com/1molchuan/Trizano), from which it is derived; Trizano's copyright stays with its authors. Tether's changes are listed in the [changelog](CHANGELOG.md) and the Git history.
- `web/` includes MIT-licensed code from [pingdotgg/t3code](https://github.com/pingdotgg/t3code); see [`web/LICENSE-t3code`](web/LICENSE-t3code).
- Bundled fonts in [`web/public/fonts/`](web/public/fonts/): [Maple Mono](https://github.com/subframe7536/maple-font) (SIL OFL 1.1) and Nerd Fonts Symbols (MIT).
