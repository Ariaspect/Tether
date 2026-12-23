# Hub-run agents with remote execution

Goal: agent CLIs (claude, codex, agy, opencode, copilot) run on the hub
machine; the files they read and the commands they run live on another machine
(a "target"). Upstream Trizano runs every agent on the Node of the machine it
works on, and its hub never runs agents itself.

Why: one place where the CLIs are installed and signed in; sessions and their
timelines survive a target that sleeps or drops off the network (a laptop,
a handheld);
targets need nothing installed (plain SSH) or only the small Node.

## Roadmap

Items have names rather than numbers, so the other sections can refer to
them however the order changes. Tracks group related work; within a track,
items are in the order they can be done.

| Track | Item | Status |
|---|---|---|
| Remote targets | Groundwork | Done |
| | Target package | Done |
| | Claude on a remote target | Done |
| | Workspace panes on a remote target | Done |
| | Remaining remote gaps | In progress: scripts, terminals that survive a drop, ports and preview, worktrees, agent terminals done |
| | SSH instructions fallback | Done: every agent without remote tools works over ssh as told |
| | ACP agents on a remote target | In progress: agy done; others use the fallback |
| | Codex on a remote target | To do, last of the agents; uses the fallback until then |
| Machines | One machine list | To do; approach B preferred |
| | Node-first targets | Dropped; see "Scope" |
| | VPN per machine | To do, after One machine list |
| | Remote targets and VPNs in the UI | To do, later; cosmetic first |
| Reach | Push and relay | To do |
| Agents | Workspace API for agents | To do |
| | pi | To do |
| Original Tether | Its features | To do; ask the user which first |

### Scope

A machine that can run `tether-node` keeps today's model: the agent runs
on that machine and its node serves every pane. Remote targets are only for
machines that can't or shouldn't run the node: nothing may be installed
there (a locked-down or shared server), it sleeps or drops off often (a
handheld, a laptop) and the timeline should stay on the hub, or the agent
CLIs and their sign-ins live only on the hub. Nothing in this track changes
how a node's workspaces work; everything keys on a workspace whose target
is `ssh:<host>`.

So the runner is chosen per workspace, not per session: a conversation
lives with the agent CLI on the machine that ran it and cannot move
between a node and the hub. A machine with a node gets its workspaces
there; a machine without one gets an SSH target. "Node-first targets" (an
agent on the hub whose tools go through the machine's node) is dropped: by
this rule such a machine runs the agent itself.

### Done

**Groundwork.** Tests get a temporary HOME (`internal/testhome`) instead
of writing the managed skill into the real `~/.claude/skills`.

**Target package.** `node/target`: `Local` + `SSH` with tests against a
throwaway sshd (`server/node/target`, `internal/sshdtest`,
`sshx.Subsystem`): run, terminate/kill of the whole remote process group,
ctx cancel, file ops, sftp reconnect. `TETHER_TEST_SSHD=1` runs the sshd
tests; `TETHER_TEST_TARGET_HOST=<host>` checks a real machine.

**Claude on a remote target.** Proto + store: `Workspace.target`; create a
workspace on an `ssh:` target from the hub's local Node. Claude driver
remote mode + `mcp-target`. Milestone: from the phone, Claude on the hub
edits files on a remote machine. Checked with the real `claude` against a
throwaway sshd and a real remote machine.

- `Workspace.target` / `CreateWorkspaceRequest.target`; clients without
  the field give `host:/abs/path` (or `host:~/…`) as the path. The web
  dialog's path bar takes `host:~` and browses the host
  (`BrowseDirectory` / `CreateDirectory` accept `host:path`). Android
  cannot add workspaces (upstream), only use them.
- `workspaces.Path` refuses remote workspaces, so what still reads local
  paths fails cleanly instead of reading the hub's disk; sessions use
  `Location`. Worktrees were refused on remote workspaces until
  "Remaining remote gaps" (below).
- A remote session runs its agent in `<node root>/runs/<session id>`
  (stable, so `--resume` finds the conversation) with
  `driver.Spec.Remote`; codex and ACP drivers refuse it for now.
- `tether-node mcp-target` serves Bash (background jobs via
  BashOutput/KillShell), Read (images too), Write, Edit, Glob, Grep with
  Claude's argument names; stderr is joined to stdout on the target.
- Claude: `--mcp-config` with `alwaysLoad` (else tool search defers
  them), built-ins disallowed, remote Read/Glob/Grep/BashOutput allowed,
  appended system prompt naming the host and directory and asking to
  read its CLAUDE.md/AGENTS.md. The driver shows `mcp__target__X` as the
  built-in X (diffs, shell cards) and allows remote Edit/Write itself in
  acceptEdits/bypassPermissions, which the CLI does only for its own.
- Needs: an ssh config alias for the target (the node uses
  `~/.ssh/config`, BatchMode), a key usable without a prompt by the node
  daemon.

**Workspace panes on a remote target.** Terminal, git, files and review
over the Target, with PTY exec for terminals and file search run on the
target instead of walking SFTP. Checked against a throwaway sshd
(`TestRemoteTerminal`, `TestRemoteWorkspaceServices`).

- `workspaces.At` gives a request's context the workspace's target
  (`target.WithContext`); `git`, `files` and the file index take it from
  there, `Local` when none. The review manager finds each workspace's
  target itself (its hooks come from sessions, not requests) and keys a
  remote directory's baseline by target and path.
- Git runs through `Target.Start`; the temporary index of untracked
  diffs goes to `FS.MkdirTemp` (`/tmp` over SFTP).
- Files go through `Target.OpenRoot`: an `os.Root` locally, an SFTP root
  on an ssh host that checks names lexically. A symlink there leads
  wherever it points, as it does for the agent's own tools.
- Search: the file list comes from `git ls-files` on the target, else
  `find`. Content search keeps the node's matcher; for a fixed string
  `xargs grep -lF` on the target first picks the files to read, a
  regular expression reads every listed file over SFTP. `rg` is not
  used: its regex dialect and ignore rules differ from the matcher's.
- Terminal: a local PTY (in the node's tmux when there is one) runs
  `ssh -tt host` with the login shell in the workspace directory.
- What it leaves out is under "Remaining remote gaps".

**Shared remote setup.** `driver.Remote` gives every driver the MCP
server (`MCPServer`) and the instruction naming the host and directory
(`Prompt`); the Claude driver keeps only its flags.

**Remaining remote gaps, done so far.**

- Scripts: `.tether/scripts.json` is read through the target
  (`workspaces.repoScripts`) and typed into the remote terminal.
- Terminals that survive a drop: when the host has tmux, the remote
  shell runs in `tmux new-session -A -s tether-<terminal id>` (status line
  off), and a local `sh` loop runs ssh again whenever it exits with 255,
  printing a notice. Killing the terminal ends that tmux session
  (`SSH.EndShell`). `TestRemoteTerminal` drops the master connection and
  checks a shell variable survives.
- Ports, preview, browser: `ports.ScanTarget` runs one script on the host
  (`ss -Hltnp` and `/proc`, or `lsof` and `ps` on macOS) and keeps the
  servers whose directory or command line is in a workspace there. The
  node forwards each to its loopback (`portForwards`: one
  `ssh -N -L` per host and port with its own connection, `ControlPath=none`,
  so it doesn't end with the shared master; the same port number when free;
  restarted when it drops; stopped a minute after scans stop finding the
  server). `ListeningPort.port` is that loopback port, so preview, the
  browser pane and Desktop forwards work unchanged; `host` and
  `remote_port` say where the server is, and `KillPortRequest.workspace`
  stops it on the host. A host that doesn't answer within 5 s has no
  servers in that scan, rather than failing the node's list.
  `TestRemotePorts`.
- Worktrees: the session manager runs a worktree's git on the workspace's
  target (`Locator.At`), and `git.CreateWorktree` and friends check and
  make directories through the target's `FS`, with POSIX paths there. A
  remote worktree goes where a local one does,
  `<repo>.worktrees/<branch>` beside the checkout on the host, and the
  agent's tools (`mcp-target --root`) and prompt name the worktree.
  Delegation into a worktree goes through the same path.
  `TestRemoteWorktree`.
- Agent terminals: a driver whose CLI can work on a remote workspace
  implements `driver.RemoteInteractive` (Claude: its own binary with the
  remote flags of its sessions). The terminal runs it on the hub in
  `<node root>/runs/workspaces/<workspace id>`, kept so the CLI finds its
  conversations again; other agents are refused with
  `ErrRemoteUnsupported` until they gain remote support.

### To do: remote targets

**Remaining remote gaps.** What a remote workspace still lacks next to a
local one, in this order:

- knowledge, and external file reads (workspace roots on other machines
  are left out).

**ACP agents on a remote target.** agy done; opencode and copilot next,
each checked against the real CLI. What agy taught (checked with the real
`agy` 1.5):

- agy ignores the client's `fs` and `terminal` capabilities: its
  `run_command` and `view_file` act on its own machine whatever the client
  advertises, so serving them from the Target buys nothing for it.
- It takes stdio MCP servers in `session/new` and shows their calls as
  `call_mcp_tool` with `{ServerName, ToolName, Arguments}`.
- A project agent, `.agents/agents/<name>.md` in its working directory,
  with `mainAgent: true`, `tools: []` and `mcp: [target]`, leaves it with
  only `call_mcp_tool`, `list_resources`, `read_resource` and
  `manage_task`: none of its file or shell tools. This holds in untrusted
  directories too. An unknown `--agent` falls back to the default agent
  with only a log warning, so Tether writes the file itself before every
  start.

So a remote agy session: `writeAgyRemoteAgent` writes `tether-remote.md`
(body `driver.Remote.Prompt`) into the scratch directory, agy starts with
`--agent tether-remote`, the MCP server goes in `mcpServers` of
`session/new`, `load` and `resume`, the delegation prompt is left out (no
shell here to run `$TETHER_CLI`), `unwrapRemoteTool` shows remote calls as
the built-ins (shell, read, edit with a diff, search), remote reads are
allowed without asking, and as a backstop `handlePermission` refuses any
other tool with a notice. `TestRemoteAntigravity` (fakeacp calls the
target tools as agy does); a one-off run of the real agy through the
driver edited the remote file and left the scratch directory alone.

For opencode and copilot: check whether they honour client `fs` and
`terminal` (then serve them from the Target), else how to turn their own
tools off (opencode: tool config; copilot: tool-deny flags). Until then
they use the SSH instructions fallback below.

**SSH instructions fallback (done).** An agent whose driver doesn't set
`Agent.remote_workspaces` is no longer refused. Its session (and its
interactive terminal) runs in the scratch directory, which holds a
generated `AGENTS.md` naming the host and directory and a `remote` helper
(`session/ssh_instructions.go`): `./remote '<cmd>'` runs a command in the
project over one ssh master connection whose socket is in the scratch
directory; `--pull PATH` and `--push PATH` copy a file to `files/PATH` and
back, so the agent edits with its own tools. The spec carries
`Network: true`; Codex then sends `networkAccess: true` with its
`workspaceWrite` sandbox so `ssh` isn't blocked. It costs what remote tools
avoid: reliability depends on the agent following the instructions, edits
are copies or shell, and approvals can't tell reading from writing (every
action is a shell command). Clients label such agents "over SSH" rather
than greying them out. Remote tools per agent remain the goal where they
pay off.

**Codex on a remote target.** Built-in shell off, tools through MCP.
Last of the agents: `apply_patch` still writes locally (see "Agent tool
remoting"). First check whether the installed version can turn
`apply_patch` off; if so Codex is like the ACP agents. If not, a fallback
to weigh: a `workspace-write` sandbox on the scratch directory, so
`apply_patch` can only write there, and the driver applies the patch
carried by the `fileChange` approval on the target.

### To do: machines

These build on each other: the machine record first, then the rest on top
of it.

**One machine list.** One list for both fleets; see "Machines and
connections" below, approach B preferred.

**Node-first targets.** Dropped (see "Scope"): a machine with a node runs
its agents itself. Kept only as an idea for an opt-in "keep the timeline on
the hub" if someone asks for it.

**VPN per machine.** See "VPN per machine" below.

**Remote targets and VPNs in the UI.** Make the second fleet and its
connections visible and manageable from the clients instead of leaving them
as SSH config plus a container on the hub: show each SSH target's
reachability, which VPN profile/container a host depends on and whether it
is connected or signed out, and let the user start a login helper terminal
when manual sign-in or OTP is needed. Adding a target/workspace should ask
for the connection method up front (node, reverse node, SSH target, VPN)
and keep the target as a first-class object rather than a string in a
workspace path. The hub's own machine should not look like just another
remote node: list it as "this hub"/local first, with remote machines
separate; it can still show its own node, SSH targets and VPNs. This is
mostly presentation and builds on the machine record from One machine list
and on VPN profiles; defer it until those exist.

### To do: other

**Push and relay.** Push notifications without a held connection
(UnifiedPush), and a relay for hubs without a public address.

**Workspace API for agents.** Let a session list and manage workspaces
through the orchestration channel: `workspace.list|create|update|delete` in
`internal/orch`, CLI subcommands under `tether-node workspace ...`, and MCP
tools `tether_workspace_*`. They call the same node logic as
`WorkspaceService` (`workspaces.create/update/delete`), so
`workspace.create` accepts a local path or `host:path` and a
`ssh:<host>` target; the host must be in `~/.ssh/config` and the remote
directory reachable, or creation fails as it does from the client. Add
`target` to `WorkspaceSummary` in `nodes.list` so an agent can tell remote
workspaces apart. Mutating methods obey `forbidOrchMutation` (read-only
sessions and Discussion Room participants are refused); consider asking the
user before `delete`/`update`, as those change where other sessions run.
Agents still do not get Hub credentials or the owner socket.

**pi.** A driver for the `pi` coding agent: check which headless
interface it offers (its RPC mode over stdio, or an ACP adapter) and
reuse `driver/rpc` or `acp` accordingly; probe its models and modes like
the others. Remote targets through the same MCP server. Terms: like
OpenCode, pi can sign in to subscription plans of other vendors; document
that Tether users should give it API keys or providers that allow
third-party use, never a Claude Pro/Max login.

**The original Tether's features.** See "Features from the original
Tether" below; ask the user which pieces they want first.

## Model

- **Runner**: the Node on the hub machine (the hub's local Node). It owns the
  session actor, the driver, the agent process and the SQLite timeline — all
  unchanged from upstream.
- **Target**: where a workspace's files and commands are. A workspace gets a
  `target`:
  - `local` — today's behaviour (default; upstream workspaces migrate to it);
  - `ssh:<host>` — a machine reached with the system OpenSSH client
    (`hub/sshx` already gives ControlMaster multiplexing), nothing installed.
  A machine that runs `tether-node` is not a target: its workspaces live on
  its node and its agents run there (see "Scope").
- The agent process runs in a scratch directory on the hub
  (`<root>/runs/<session>`), never in a real checkout, so a stray local tool
  call cannot touch hub files that matter. The remote workspace path is the
  path the agent is told it works in.

## `node/target` package

```go
type Target interface {
    ID() string
    // Exec runs argv (or a shell line) in dir with env; optional PTY for terminals.
    Exec(ctx context.Context, spec ExecSpec) (Process, error)
    // Files: Stat, ReadFile, WriteFile (atomic), ReadDir, MkdirAll, Remove, Rename.
    FS() FS
}
```

- `Local` — `os` and `os/exec`; what upstream code does today.
- `SSH` — `Exec` via `ssh -T host 'cd … && exec …'` (`ssh -tt` for PTY);
  files via one long-lived `ssh -s host sftp` per host, spoken with
  `github.com/pkg/sftp` over the pipe, so ssh config, agent and keys apply
  unchanged. Glob/grep run `rg`/`find` remotely when present, else walk sftp.
- `Node` — a new small `ExecService` (exec + file ops) on `tether-node`, called
  through the hub's node link; falls back to `SSH` for the same host.

## Agent tool remoting

Every driver gets the same remote tool set from an MCP server the runner
starts: `tether-node mcp-target --target <id> --root <path>` (stdio), tools
`Bash` (with background jobs), `Read`, `Write`, `Edit`, `Glob`, `Grep`, `LS`.
Approvals keep working: the agents ask before MCP tool calls the same way.

| Agent | Built-in tools off | Remote tools in | Notes |
|---|---|---|---|
| claude | `--disallowedTools Bash,Read,Write,Edit,MultiEdit,NotebookEdit,Glob,Grep,LS` | `--mcp-config` (+ `--strict-mcp-config` off so user MCPs still load) | Keep WebFetch/WebSearch/Task/Todo. Append a system prompt naming the remote cwd. Copy the target's `CLAUDE.md`/`.claude/` into the scratch dir so project memory and settings load. |
| ACP (agy, opencode, copilot) | per agent, where it can | advertise `fs.readTextFile`/`fs.writeTextFile` + `terminal`, served by the Target; also pass the MCP server in `session/new` | Upstream advertises neither. Check per agent which of its own tools ignore client fs. |
| codex | `--disable shell_tool --disable unified_exec` | MCP | `apply_patch` still writes locally: unsolved. Codex 0.172 has `deferred_executor`, `multi_environment_mcp` (under development) — watch them. Last. |

Open question: path semantics. The agent's real cwd is the scratch dir; tools
take remote absolute paths. Relative paths in tool args resolve against the
remote workspace root in the MCP server.

## Workspace services over Target

The clients' files, git, terminal, review views of a remote-target workspace
are served by the runner Node through the Target:

1. terminal — `Exec` with PTY (tmux on the target when present);
2. git — already shells out to `git` (12 call sites) → `Exec`;
3. files — 25 `os` call sites → `FS`;
4. review — blob snapshots read through `FS`;
5. ports / preview / browser — later, via `ssh -L`.

## Machines and connections

Today the UI shows the node fleet only. The sidebar has one folder per
node; a workspace on an SSH target shows up under the hub's own node with
a `host:path` path, so the target machine has no place of its own, no
status and no telemetry. The two fleets are:

- **node fleet**: machines running `tether-node` (local, installed over
  SSH, reverse, WSL, Windows); agents run on the machine;
- **tunnel fleet**: machines reached as SSH targets (directly or through a
  reverse tunnel); agents run on the hub, tools on the machine.

### Approaches

A. **Two sections.** "Machines" (nodes) and "Remote targets" in the
   sidebar and on the Machines page. Smallest change: targets get a list of
   their own built from the workspaces' targets. But the same machine can
   be in both (a laptop with a node that is also an SSH target), and the
   split makes the user think about plumbing first.

B. **Machines first, connection is a property** (preferred). A machine is
   listed once, with the ways the hub can reach it:
   - `node` — a `tether-node` connection (any of today's kinds);
   - `ssh` — an SSH target (alias, through a tunnel or not).
   Each workspace belongs to a machine and says where its agent runs:
   "on this machine" (node) or "on the hub" (target), fixed when the
   workspace is added: a machine with a node gets its workspaces there, one
   without gets an SSH target. Sessions don't switch between the two (a
   conversation stays with the CLI that ran it). Status per connection:
   node online, SSH reachable, both, neither.

C. **Workspaces first.** Hide machines and list workspaces with a badge for
   where they run. Simple, but loses the machine view (telemetry, adding
   machines), which Trizano's users rely on.

### What B needs

- A hub-level machine record (hub store + `tether.hub.v1`): id, title,
  connections (node id, SSH alias), created from "Add machine" either way.
  Today SSH targets exist only as strings inside workspace paths.
- Identity, so one machine with both connections is listed once: read
  `/etc/machine-id` (or the Windows MachineGuid) over each connection and
  match; let the user merge or split by hand when it can't be read.
- Workspaces keyed by machine plus path rather than by the node that runs
  them; the runner (hub's node or the machine's node) is derived from the
  chosen connection. Existing `host:path` workspaces migrate to a machine
  with an `ssh` connection.
- Status and telemetry for SSH connections: a periodic cheap probe
  (`ssh host true` through the shared ControlMaster), and CPU/memory/disk
  from `/proc` or `uptime`/`df` over the same connection, so the Machines
  page shows both fleets alike.
- UI: the sidebar groups by machine with a small connection badge per
  machine and per workspace; the Add machine dialog offers "install the
  node" or "use SSH only" for the same host; Android follows the same model
  (`state/Store` mirrors the web).
- Order: the machine record and migration first, then the sidebar and the
  Machines page.

## Presenting remote workspaces

The person thinks "work on the Deck", not "an SSH target run from the
hub". The UI says where the files are and where the agent runs once, at
the workspace, and otherwise looks like a local workspace. Until "One
machine list" lands, this is the near-term version; the machine-first
sidebar of approach B replaces the grouping parts.

**Adding a workspace.**

- The dialog gets a machine picker above the path: this node, then
  "Another machine over SSH…" listing the `Host` aliases of the node's
  `~/.ssh/config` (a small `ListSSHHosts` RPC; `host:~` in the path bar
  keeps working). Picking a host browses it as the path bar does now.
- If the chosen host already runs a node (a node installed over SSH
  records its alias; later, the machine record of approach B matches it
  by machine id), the dialog says so and offers to add the workspace on
  that node instead, with one line on the difference: "Agents run on the
  Deck itself" vs "Agents run on the hub; the Deck only needs SSH". The
  node is the default; SSH is a deliberate choice.
- The first time someone picks SSH, a short note says what that means:
  the agent and its history stay on the hub, the machine only has to be
  reachable while it works, nothing is installed there.

**Telling remote workspaces apart.**

- Sidebar: a remote workspace carries a host chip (`⇄ deck`) after its
  title, with the path `deck:/srv/proj` in its tooltip. It stays under the
  hub's node until approach B groups by machine.
- Session header: "Runs on hub · files on deck" for a remote session, so a
  phone user knows why a sleeping laptop doesn't end the session.
- Ports: `deck:5173` rather than `:5173` (done on Web and Android);
  "Open" goes through the forward without the person seeing it.
- Terminal: the tab title is the host (done); while it connects again it
  prints a notice line (done), and the tab could show a dimmed status dot.

**Reachability.**

- The node checks each remote host it has workspaces on cheaply
  (`ssh host true` over the shared master, backing off when idle) and
  publishes its state; the chip turns grey when the host can't be
  reached.
- While it can't be reached, the panes of that workspace show one
  banner ("deck can't be reached: <ssh error>. The session is kept; its
  tools fail until deck is back.") instead of an error per pane. The
  composer stays usable: the agent can still answer, and a tool call
  fails with the same message.

**Agents.**

- Agents without remote tools (`Agent.remote_workspaces` false) work
  through the SSH instructions fallback; the picker says so ("over SSH"
  and a hint on what is weaker) instead of greying them out.
- A remote session's tool cards look like local ones: the driver already
  names the remote tools as the built-ins.

**Status.** Done on Web: the machine picker in Add workspace (with the
"runs its own node" hint; the SSH note shows whenever a host is picked,
not only the first time), the host chip in the sidebar, session header and
new-session picker, `host:path` in tooltips and "Copy path", "Open in"
hidden for remote workspaces, the reachability watch (every 30 s) with the
grey chip and the session banner, and the "over SSH" hint for agents
without remote tools. Done on Android: `host:path` in the workspace list,
the host in the new-session header, the "over SSH" label and the session
banner; no machine picker there yet (Android doesn't add workspaces).
Still open: a status dot on reconnecting terminal tabs.

**After One machine list.** The sidebar groups by machine; each machine
shows its connections (node, SSH, both) and their state; each workspace
says "runs here" or "runs on hub". "Add machine" offers "Install the
Tether node (recommended)" and "SSH only: nothing installed, agents run on
the hub", with the trade-off table of the Remote Targets wiki page.

## Features from the original Tether

Before this fork, Tether was a separate project (the user's own repo,
checked out at `~/repos/tether`): a Rust daemon plus a Kotlin app for a
Galaxy Z Fold 7, reaching machines over SSH through a relay VPS. Its
README describes each feature; the ones to bring over:

- **The Rust binary** (`lab-daemon/`: `tether-daemon` and `tether-ctl` in one
  static musl binary). It is rootless and needs no open port:
  - finds agents that run in tmux on its own (walks the process tree, so
    `node …/claude` counts) and through `tether-ctl hook` calls from the
    agents' hooks, so agents started by hand in a terminal show up too;
  - approvals answered by typing into the pane, signed by the phone
    (`--pair`), and dropped once stale;
  - a durable event log with ids (`events.since`, snapshots), workload ids
    and lifecycle events, machine identity and tags, keep-awake on AC;
  - push through UnifiedPush or Web Push with curl, retried for about five
    minutes.
  Decide per feature whether to port it to Go in `tether-node` or to keep
  the Rust binary as a light "observer" node for machines where installing
  the full node is not wanted, such as a shared university account. Tracking
  agents that Tether did not start, which `tether-node` cannot do, is the
  main gain.
- **Info display panels**: `tether-ctl pane open --slot right --watch
  ./report.html --title "Exp 04"` shows a file in a side pane and reloads it
  when it is rewritten; `--port 6006` shows a local web server such as
  TensorBoard. Panels are tied to an agent (its dashboards) and can be
  pinned across workspaces. Here they would be a session or workspace panel
  next to the chat, fed through the node's preview proxy (the dev-server
  preview already proxies ports), plus a CLI or MCP tool so an agent can
  open one itself.
- **Phone core** (`rust-core/`: russh with ProxyJump, reconnects across
  Wi-Fi/5G handoffs, PTY re-attach, a WebView proxy restricted to
  `*.tether.local` with a per-process token, tree-sitter highlighting). The
  Android client here talks to the hub instead, so take ideas rather than
  code: the handoff handling and the foldable layouts (board with a detail
  pane when unfolded, Cover Screen approval queue).
- Also worth a look: `scripts/bootstrap-lab.sh` and `setup-deck.sh`
  (rootless setup, SteamOS caveats), and dictating a change for a selected
  range of lines.

Check the user's to-do in that repo before starting; confirm with them
which pieces they want first.

## VPN per machine

Some machines are reachable only through a VPN, such as a university
server behind the campus VPN. Routing all of the hub's traffic through that
VPN is not acceptable. Only the connections to the machines that need it
should go through it. Today the only answer is a reverse tunnel from the
machine (see docs/wiki/Remote-Targets.md).

The goal is a VPN profile as a property of a machine's connection:
"reach `uni` through VPN profile `campus`". It builds on the
machine record of One machine list.

- **No system-wide tunnel.** Run the VPN in user space and use it only as
  a dialer for that machine's SSH (and node) connections, so no routes,
  DNS or root change on the hub:
  - WireGuard: `wireguard-go` with a gVisor netstack (as in
    `golang.zx2c4.com/wireguard/tun/netstack`), dialing in-process from Go;
  - OpenConnect (AnyConnect, GlobalProtect, Pulse/Ivanti, Fortinet),
    common at universities: `openconnect --script-tun --script "ocproxy
    -D <port>"` (or `tunsocks`) gives a local SOCKS proxy without root; SSH
    then goes through it with a `ProxyCommand`;
  - OpenVPN has no rootless mode of its own; fall back to a network
    namespace or a container with a SOCKS proxy.
- **Vendor clients**: some universities ship their own Linux VPN binary
  that wants root, routes and DNS. Run it inside a private network
  namespace or a small container (rootless where the host allows user
  namespaces, else a systemd unit with `NET_ADMIN` and `/dev/net/tun`) and
  expose only a SOCKS or TCP forward from that namespace; the machine's
  SSH uses it through `ProxyCommand`. A small VM is the fallback when the
  client needs a kernel module or GUI. If the client cannot be driven
  headlessly or its sign-in needs a browser, keep the laptop-on-VPN hop
  (`ProxyJump`) as the supported setup. AXGATE's Linux package
  (`sslvpnd` + `axgate_sslvpn_cui`) is this shape: root install under
  `/usr/local/axgate`, a TAP device, `udhcpc` and route/DNS rewrites from
  `/etc/resolv.conf`, plus an interactive CUI with password/OTP/autologin.
  Give it its own network and mount namespace (or container) and reach the
  target through a TCP connector or SOCKS proxy run inside that namespace.
- **Profiles**: stored on the hub (config file, credentials kept apart,
  not readable through the file views), each attached to machines; brought
  up when a connection needs it and torn down when idle; status shown next
  to the machine.
- **Sign-in**: campus VPNs often ask for a second factor and expire
  sessions. Prompt for it through the clients, like an approval, and keep
  the session cookie (`openconnect --authenticate`) as long as the server
  allows.
- **Policies**: some institutions forbid sharing VPN access or running it
  from a server. Check the acceptable-use policy and say so in the docs.
- **Order**: after One machine list, start with OpenConnect plus SOCKS (the
  university case), then WireGuard.
