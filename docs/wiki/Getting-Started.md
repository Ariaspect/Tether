# Getting Started

> 🌐 **English** · [简体中文](Getting-Started-zh.md)

This guide takes about **5 minutes** to go from installation to running your first coding-agent task, approving an action, and reviewing the resulting diff.

Tether gives you one control surface for the coding agents installed on your machines—Claude Code, Codex, Antigravity, OpenCode, and GitHub Copilot. You can start locally on a single computer with the desktop app, or run an always-on Hub so your browser, desktop app, and Android phone stay in sync across multiple hosts.

> [!TIP]
> **10-second preflight check**: Tether invokes the agent CLIs already installed on your machine—it does not proxy accounts or charge fees. Verify that at least one CLI is installed and authenticated on your target machine:
> ```bash
> which claude codex agy opencode copilot
> claude --version   # or whichever CLI you use
> ```

---

## 0:00 — Pick Your Path

![Three setup paths](../assets/choose-path-en.svg)

- **Path 1: Standalone Desktop App** (fastest, ~1 minute) — Try every core feature on your current computer without configuring a server, domain, or TLS certificate.
- **Path 2: Always-On Hub + Mobile Access** (~5 minutes) — Run a persistent Hub on a Mac mini or Linux VPS so you can monitor sessions and approve actions from a browser or Android phone anywhere.
- **Path 3: Connect to an Existing Hub** — Pair another laptop, browser, or Android phone to a Hub you already have running.

---

## 0:30 — Install and Start

### Path 1: Standalone Desktop App

In standalone mode, the desktop app starts a local Hub and local Node in the background and pairs with them automatically—no terminal commands required.

1. Download the desktop installer for your platform from GitHub Releases:

| Platform | Package |
|---|---|
| macOS (Apple Silicon / arm64) | `.dmg` image |
| Windows (x64) | `*-setup-*.exe` installer |
| Linux (x64) | `.deb`, `.rpm`, or `.tar.gz` |

> [!NOTE]
> On Linux, the desktop app requires WebKitGTK 4.1 (`libwebkit2gtk-4.1-0` on Debian/Ubuntu, `webkit2gtk4.1` on Fedora) and `libayatana-appindicator3-1` for tray support. On Windows, the Microsoft Edge WebView2 Runtime is required.

2. Install and launch Tether. The start screen defaults to **Standalone local endpoint** on the left.
3. The default port is `47910` (if busy, Tether increments and tries up to 25 ports). Enable **LAN access** if you want other devices on the same local network to connect.
4. Click **Start local endpoint and enter**. The main workspace opens in a few seconds.
5. Once running, you can also open `http://localhost:47910` (or the active port) in your local browser, or launch the local web UI from the system tray menu.

### Path 2: Always-On Hub + Mobile Access (One-Command Setup Wizard)

If you have an always-on Mac mini or Linux VPS, run the unified setup script—it downloads the verified binaries, configures **Tailscale Serve** (or your own HTTPS domain), registers the background service, runs a health check, and prints a one-time QR code and link for your first device:

```bash
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh | sh
```

1. **Choose a role**: Select **Hub + local node (recommended)**, or pick entry-only / backup entry / reverse node.
2. **Configure HTTPS**: When Tailscale is signed in, the wizard defaults to configuring `tailscale serve --bg http://127.0.0.1:47900` automatically and uses `https://<machine>.<tailnet>.ts.net` as the Hub origin; otherwise enter your own `https://` origin or keep local `http://localhost:47900` for now.
3. **Pair your first device without typing a code**: When the Hub has 0 paired devices, `tether-hub setup` generates a one-time link (`https://<origin>/#bootstrap=<token>`, valid for 10 minutes) and renders a terminal QR code alongside the plain-text URL. Open it in a browser (or paste the full link into the Android app's **Hub URL** field) and complete passkey or biometric device-key registration—the Hub approves it automatically and invalidates the token.
4. **Inspect or re-pair later**: Run `tether-hub status` for a one-screen health summary (`--json` for scripts), `tether-hub logs` for service logs, or `tether-hub bootstrap` to generate a fresh first-device link if you exited before pairing.

> For manual service templates (`launchd` / `systemd`), Cloudflare Tunnel or Caddy HTTPS setups, and adding SSH, WSL, Windows, or Reverse Nodes (`tether-node setup`), see [Deployment](Deployment.md).

### Path 3: Connect More Clients to an Existing Hub

Once you have a running Hub URL (such as `https://mac-mini.tailnet.ts.net` or local `http://localhost:47900`), you can connect any combination of clients:

- **Browser (Web)**: Open the Hub URL, click **Pair this device**, enter a recognizable device name, click **Create passkey and request approval**, and complete biometric or system-password verification. Requires Chrome 132+, Safari 18.4+, or another browser supporting modern WebAuthn JSON APIs.
- **Browser (password and authenticator)**: Choose **Set up password and authenticator**, enter a username, and show the six-digit pairing code to the hub owner. The owner runs `tether-hub approve <code>` on the hub. Once the browser shows the QR code, scan it with an authenticator app, choose a password, and enter the app's current code. For later visits, choose **Sign in with password and authenticator** and enter a fresh code. Use the same hub entry where you enrolled.
- **Android**: Download `tether_<version>_android.apk` from GitHub Releases (requires Android 12+). On the **Connect to hub** screen, fill in **Hub address** and **Device name (shown when approving)**, tap **Pair device**, and verify your fingerprint or screen lock. Google Play Services (GMS) is not required.
- **Desktop App (remote Hub)**: On the start screen, switch to **Connect to an existing hub**, enter the Hub URL and device name, and click **Pair this device with the hub**. If you started in standalone mode, you can switch later under **Settings → Devices** by clicking **Switch to address…**—this stops the local standalone Hub and its Node.

#### First-Time Pairing and Approval

Aside from standalone desktop mode (which auto-approves itself) and the first device paired via a fresh Hub's one-time `#bootstrap=` link (`tether-hub setup` / `tether-hub bootstrap`, valid 10 minutes, spent on first use, still requiring passkey or device-key registration), every new client completes a one-time 6-digit pairing handshake:

![Three-step 6-digit pairing flow](../assets/pairing-flow-en.svg)

1. The new device submits its name, completes local authentication, and displays a **6-digit verification code** (valid for 3 minutes).
2. Confirm the code matches, then approve using either method:
   - **An already-signed-in client**: An approval banner appears at the top of any signed-in browser, desktop, or Android client. Verify the details and click **Approve**.
   - **First device on a fresh Hub**: Run `tether-hub pairings` (optional, to list pending requests) and `tether-hub approve <6-digit-code>` in a terminal on the Hub host.
3. Within seconds, the new client opens the main view. Subsequent logins use your passkey, biometrics, or local device key without re-pairing. See [Security Model](Security.md) for details on keys and credentials.

> [!IMPORTANT]
> **When opening a local Hub in a browser, always use `http://localhost:47900` (or `http://localhost:47910` for standalone desktop)—never `http://127.0.0.1`**. Browser security rules disallow binding WebAuthn passkeys to raw IP addresses, so `127.0.0.1` will block login. For remote access, always use an HTTPS domain or Tailscale Serve URL.

---

## 2:00 — Tour the UI and Run Your First Task

Take 30 seconds to locate the six main areas of the workspace:

- **① Sidebar (Machines & Workspaces)**: Three-level tree of Machine (Node) → Workspace → Session, showing online status and active work at a glance.
- **② Session Header & Worktree**: Displays the active Node, Workspace, Git branch, and quick actions.
- **③ Conversation Timeline**: Streams thinking steps, tool calls, and final responses by Turn; completed historical Turns collapse automatically.
- **④ Approval & Review Dock**: Pending tool approvals and unreviewed file diffs stay pinned directly above the composer so scrolling up never hides them.
- **⑤ Composer & Controls**: Supports `/` slash commands, `@` file/session references, pasted images, model and permission-mode pickers, message queuing, and mid-turn steering.
- **⑥ Right Workbench & IDE Toggle**: Opens panels for Terminal, Files, Git Diff, Services, Browser preview, or switches to full **IDE ↗** mode.

Now send your first task:

1. Click **New session** at the top of the sidebar (`⌘+Shift+O` / `Ctrl+Shift+O`).
2. Choose a **Machine (Node)** (defaults to the local machine in standalone mode).
3. Select a **Workspace** (a project directory on that machine; add one if this is your first run).
4. Leave the mode on **Single agent**, pick an installed agent (such as Claude Code or Codex), and choose a model and permission mode if desired.
5. Paste the prompt below into the composer and press `Enter`:

```text
Read this repository's README and summarize the directory structure and main purpose in 5 bullet points.
```

The Node launches the agent CLI and streams its reasoning, file reads, and final summary into the timeline.

---

## 3:30 — Approve an Action and Review Changes

### Approving a Tool Call

Under default permissions, an agent pauses before running shell commands, editing files, or invoking sensitive tools and asks for an **Approval**.

- An approval card docks above the composer titled **Approval required: …** with a preview of the command or edit. An inline marker also appears in the timeline—clicking it jumps to the card.
- Click **Allow once**, **Always allow** (at the scope offered by the agent), or **Deny**. When focus is outside the text box, press `Enter` to allow once or `Esc` to deny.
- Approvals sync across every signed-in client: approving from your phone immediately dismisses the card on your desktop and lets the agent proceed.

### Reviewing File Edits

When an agent modifies files, a `+N −M` diff badge appears in the top-right header and a **N files to review** bar docks above the composer:

1. Click **View** to inspect the diff hunk by hunk.
2. Click **Accept** (or **Accept all**) on changes you want to keep, or **Deny** to revert them (use **Reject with reason** to revert and tell the agent why).
3. Accepting only marks a change as reviewed by you—it does **not** touch your Git staging area. You remain in full control of when and what to `git commit`.

---

## 5:00 — Next Steps

- **Understand the architecture**: Read [Concepts](Concepts.md) for a concise overview of Hubs, Nodes, Workspaces, Sessions, and Reverse Nodes.
- **Learn the everyday workflow**: See [Daily Use](Daily-Use.md) for queuing and steering, persistent tmux terminals, IDE mode, multi-session splits, web preview annotations, and the full shortcut reference.
- **Connect more machines or phones**: Go to [Deployment](Deployment.md) for service templates and SSH, WSL, Windows, and Reverse Node setup.
- **Coordinate multiple agents**: Explore [Discussion Rooms](Discussion-Rooms.md) and [Multi-Agent Orchestration](Orchestration.md).
- **Hit a snag or missing CLI?**: Check [FAQ](FAQ.md).
