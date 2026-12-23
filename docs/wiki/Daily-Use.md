# Daily Use

> 🌐 **English** · [简体中文](Daily-Use-zh.md)

This guide covers the features you will use every day—from timelines, message queuing, steering, and approvals to persistent terminals, review diffs, IDE mode, multi-session splits, live web annotations, host monitoring, client differences, and keyboard shortcuts.

---

## Conversation Timeline and Messaging

### Reading the Timeline

Every Session renders its history Turn by Turn:

- **Active Turns expand inline**: You see elapsed thinking time, while consecutive similar tool calls (such as multiple file reads or searches) group into a single live counter. As soon as a Turn finishes it collapses into a single summary line, its to-do list included, above the final reply; click it to see the steps. Collapsing never shifts the page while you are scrolled up reading.
- **To-dos**: When the agent keeps a to-do list (such as Claude's TodoWrite or a Codex plan), a chip above the composer shows its progress, such as **3/7** (**Done 7/7** once all are done); click it for the full list. It goes away when you send your next message and returns when the agent updates its list.
- **Sticky user prompts**: While scrolling through a long reply, the prompt for the current Turn pins to the top of the viewport for context.
- **On-demand loading and search**: Opening a Session loads the latest 2 Turns; scroll to the top to load older Turns. Click the Session title or press `⌘/Ctrl+F` for **in-session search** (earlier Turns load automatically if needed).
- **Subagent overlay**: When an agent delegates work to a Subagent session, a status card appears inline showing its progress. Click it to inspect the full Subagent stream or continue chatting in an overlay; the sidebar also displays parent/child Sessions as a tree alongside each Session's Git Worktree branch.
- Native Codex subagents appear as cards in the parent timeline. Open a card to see the steps, reasoning summaries and result that Codex reported. When the parent turn finishes, expand its work log to see completed cards.

### Sending, Queuing, and Steering

The composer at the bottom supports:

- **Quick inputs**: Type `/` to list agent slash commands and skills, or `@` to reference workspace files, Sessions, or Discussion Room participants. Paste or upload images and file attachments directly. Use the bottom-left controls to switch models (`⌘/Ctrl+Shift+M`), cycle permission modes (`⌘/Ctrl+Shift+A`), or toggle plan mode.
- **Queuing**: While a Turn is running, the composer prompts **Keep typing (Enter to queue, Alt+Enter to interject now)**. Press `Enter` to add your message to the **Queued** list above the composer; queued items send sequentially once the current Turn finishes. You can edit, remove, or click **Interject now** on any queued item.
- **Mid-turn steering**: If an agent starts drifting or needs extra constraints, press `Alt+Enter` or click **Interject**. Drivers with native steering (Claude Code, Codex, and Discussion Rooms) inject your instruction directly into the running Turn without aborting it; other drivers automatically cancel the current Turn and re-send immediately.
- **Stopping a Turn**: Press `Esc` while focused in the composer to stop immediately; when focus is elsewhere, press `Esc` twice within 1.5 seconds.

### Approvals and Questions

Whenever an agent requests an **Approval** (to run a command or edit files), asks multi-choice **questions**, or waits for confirmation on a **plan**, the prompt docks directly above the composer:

- Approval cards display **Approval required: …** and **Waiting for your approval**, with buttons to deny, always allow, or allow once. Multiple pending requests can be cycled left and right.
- When focus is outside the composer, press `Enter` to allow once or `Esc` to deny.
- Multi-question cards step through each question with **Next question** and finish with **Commit**.

---

## Terminals and Native Agent CLIs

You can open a real interactive shell on any remote Node at any time:

- **Three ways to open**: From a Workspace menu in the sidebar, the **Terminal** button in the **New session** header, or the **Terminal** pane in the right workbench (`` Ctrl+` `` to toggle, `` Ctrl+Shift+` `` for a new terminal). The first two open standalone terminals, listed under their Workspace in the sidebar; terminals opened in the right pane or the IDE's bottom panel stay in that pane and are left out of the sidebar.
- **tmux persistence**: With `tmux` on the node, Tether can keep standalone terminals in a dedicated tmux session. Long builds, log tails, and interactive programs survive browser disconnects and automatic Node upgrades and reattach automatically. (Without `tmux`, terminals exit when the Node daemon restarts.)
- Select **Open the original CLI in a terminal** from the session header or sidebar context menu to resume that conversation in the agent’s CLI. The terminal uses the session’s working directory. The sidebar groups it directly below the session, so they move together when the list is sorted. On Linux and macOS with Codex CLI 0.177.4 or later, a local Tether-created Codex session shares its App Server with the terminal. Messages sent from either view and streaming replies appear in both. Unsent drafts stay in their own view. If the agent hasn’t assigned a conversation ID yet, send a message in Tether first.
- For local workspaces with OpenCode 2.x starting at 2.5.1, wait for the current turn and background tasks to finish before opening the CLI. The terminal and Tether then share one local server for that session. Sent messages and streaming replies appear in both views. After you close the last linked terminal, the next web message uses ACP again. Live and History links last only until the node restarts.
- **Claude Code (experimental)**. In a local writable session, close any existing **Resume** terminal. Select **Turn on Claude Remote Control** from the title menu, then **Attach Claude CLI via Remote Control (experimental)** from the session menu. This tries to join the same session through Anthropic. The **Live** badge describes the requested connection. Check the terminal for sign-in or account errors. Tether allows this on Claude Code 2.x from 2.1.337. Interactive attachment to a Remote Control session still needs verification with an eligible account. If the CLI rejects the connection, use **Open in Claude**. Turning off Remote Control closes attached terminals and restores **Resume** for subsequent opens.
- The sidebar labels a linked terminal **Live** when the two views share a server, **History** when Tether imports completed CLI exchanges, and **Resume** when the CLI opens the conversation without synchronization. Standalone terminals have no linked thread.
- With local Antigravity CLI (agy 1.x from 1.6.1), **History** checks the transcript every two seconds and before the next web send. Only completed user messages and visible replies are imported. The terminal may need reopening to see web messages. Wait for a CLI turn to finish before sending from the web. If the transcript is unavailable, the terminal opens in **Resume** mode. Close that terminal before continuing in Tether.
- Local Claude Code sessions without Remote Control use **History** the same way. Tether reads the session's transcript under `~/.claude/projects` (or `$CLAUDE_CONFIG_DIR/projects`). Prompts typed in the terminal and their final replies appear in the session, and the next web message resumes the conversation with them. Tool calls made in the terminal are not imported.
- For **Run on hub** workspaces, only agents that support a restricted remote CLI can open a terminal. The local Codex and OpenCode sharing modes are disabled for these workspaces.

---

## Right Workbench, Files, Git Diff, and Review

On wide viewports, the top-right header includes the workbench toggle (`⌘/Ctrl+\`) and the `+N −M` diff badge. The workbench defaults to one column and can split into up to two side-by-side columns across 7 pane types:

| Pane | Shortcut | Purpose |
|---|---|---|
| **Background tasks** | `⌘/Ctrl+Shift+B` | Inspect and stop background commands/tasks spawned by agents |
| **Terminal** | `` Ctrl+` `` | Remote Node shells and native CLIs (stays alive when switching tabs) |
| **Git** | `⌘/Ctrl+Shift+G` | Diffs, staging, commits/pushes, Worktrees, and commit graph |
| **Files** | `⌘/Ctrl+Shift+E` | Browse directory tree, edit files inline, and save (`⌘/Ctrl+S`) |
| **Side chat** | `⌘/Ctrl+Shift+K` | Quick side questions or forking a follow-up from current context |
| **Services** | `⌘/Ctrl+Shift+V` | Auto-discovered dev server ports on the Node; open or stop in one click |
| **Browser** | `⌘/Ctrl+Alt+W` | Preview dev pages and capture visual annotations (stays alive across tab switches) |

### Files, Git Diff, and Worktrees

- **File browsing and editing**: Press `⌘/Ctrl+P` to fuzzy-jump to any Workspace file. The built-in editor supports syntax highlighting, saving (`⌘/Ctrl+S`), and quoting selected lines into the composer.
- **Git pane**: Provides three views—**Modifications**, **Worktrees**, and **Commit graph**. Under **Changes**, filter by **All uncommitted changes**, **Staged**, **Unstaged**, **Branch**, **To review**, or **Recent commits**. Stage or unstage by file or hunk, click **Discard changes to this file**, write a commit message, and click **Commit** (`⌘/Ctrl+Enter`) and push.
- **Line-level code annotations**: Click the comment button beside any diff line, type your note, and click **Add comment**. Annotations queue above the composer and are sent with file paths and line numbers on your next message.
- **Worktrees and Commit Graph**: To have two agents work on separate features in the same repository concurrently, pick a dedicated Git Worktree when creating a Session. The **Worktrees** and **Commit Graph** views show every Worktree, branch topology, dirty status, and attached active Sessions. Click any Worktree to inspect its diff, start a Session there, click **Back to this session's worktree**, or safely prune Worktrees that have no unarchived Sessions.

### Review (Accept / Reject Changes)

Each Node maintains an independent **review baseline** per Workspace. Every file modification—whether applied by an agent edit tool or produced by a shell script—accumulates into the pending review list so you can inspect everything in one pass.

![Review baseline vs. Git staging area](../assets/review-vs-git-en.svg)

- When unreviewed edits exist, an **N files to review** bar appears above the composer with an expandable file list plus **View**, **Reject all**, and **Accept all**.
- Opening a file lets you act on each hunk individually: **Accept**, **Deny**, or **Reject with a reason**, which reverts the hunk and drops a code reference into the composer so you can tell the agent what to do instead.
- **Key distinction**: **Accept** only advances the review baseline ("I have inspected and approved this edit") and does **not** touch Git's staging area. **Reject** writes the baseline content back to disk (and deletes newly created files).

---

## IDE Mode and Multi-Session Splits

### IDE Mode

Click **IDE ↗** in the top-right Session header to switch to a VS Code–style engineering layout:

- Left activity bar with five views: **Explorer**, **Search**, **To review**, **Source control**, and **Extensions**;
- Tabbed Monaco code editor in the center with a collapsible terminal drawer below;
- Docked agent conversation pane on the right so you can steer the agent while reading code;
- Layout and editor preferences are editable via the settings dialog or directly in JSON via **Open settings.json** (or the command palette).

### Multi-Session Splits

In the standard wide conversation view (viewport width ≥ 900px, non-mobile), the main area supports up to **4 panes** in arbitrary split arrangements:

- **Menu and shortcuts**: Open the **…** menu in a pane's top-right corner and choose **Split right** (`⌘/Ctrl+Alt+D`), **Split down** (`⌘/Ctrl+Alt+Shift+D`), or **Close pane** (`⌘/Ctrl+Alt+X`), or right-click a Session in the sidebar and choose **Open in a split on the right**.
- **Drag to split**: Drag any Session from the sidebar into the main area—dropping on the outer 25% of any edge previews and creates a split in that direction; dropping in the center replaces the target pane.
- **Deduplication and persistence**: Clicking a Session that is already open in another pane moves focus there instead of opening a duplicate. Split layout and divider ratios persist locally across reloads.

---

## Dev Server Preview and Web Annotations

When building web apps on a remote host, you do not need to set up manual SSH port forwarding:

1. Open the **Services** pane in the right workbench. The Node automatically scans listening dev-server ports (labeled with process name and Workspace). Click **Open** to preview or **Stop** to terminate the process.
2. The page opens inside the **Browser** pane:
   - **Web client**: The Node launches headless Chromium on demand and streams the viewport to your browser, with mobile/tablet/desktop viewport toggles.
   - **Desktop app**: Remote loopback dev servers are tunneled to the matching local port on your machine for native rendering and lower-latency interaction.
3. Click **Annotate** in the browser toolbar to enter visual annotation mode:
   - **Click an element** or **drag to box-select a region**, type your feedback, and click **Add annotation**.
   - **Hold Space** whenever you need to click buttons, scroll, or navigate normally; release Space to return to annotation mode.
   - Annotations queue above the composer with element selectors and cropped screenshots (you can strip screenshots or remove items individually) and are sent with your next prompt.

---

## Machine Monitoring and Usage Analytics

- **Machines**: Click **Machines** in the sidebar. The top half shows the live topology (`This device → Hub → Nodes`, including WSL distros nested under remote Windows hosts) and online status. Select any online Node to view per-core **CPU**, **Memory**, **Network** up/down throughput graphs, **Disk** mount availability, and process counts. To add, edit, or remove hosts, click **Manage machines** in the top-right (same as **Settings → Machines**).
- **Usage**: Click **Usage** in the sidebar. The top card displays **Account quota** (remaining subscription window percentage and reset time per agent account). Below it are token totals, estimated cost, **Daily trend**, and **By model** across **24-hour**, **7 days**, **30 days**, and **All**, with Node/agent filters, **Custom prices** overrides, and **Export CSV**.

---

## Fork, Rewind, and Importing Local Sessions

- **Fork**: Want to test a different approach from an earlier point without losing your current thread? Hover a historical reply and click the fork icon (branching a new Session from Turn N). The original Session stays intact. The **Side chat** pane also offers **Fork from current context to ask**.
- **Rewind**: Click **Roll back** beside a historical Turn to discard all subsequent Turns and reset session state (unavailable while a Turn is actively running; use Fork if you want to keep the original history).
- To import a local session, open **Find existing sessions → Local CLI sessions** in the **New session** header. Search by title, session ID, or path. Codex sessions appear from any directory on the selected Node, including those started in Codex Desktop through an SSH connection to that Node. Choose **Import and take over** to load the selected transcript. Tether uses its original working directory and registers the workspace if needed. Claude Code and supported ACP sessions are listed for the selected workspace.
- Imported local Codex sessions use the node's shared Codex App Server to send messages and receive updates on the original thread. Incoming events trigger a transcript update while Tether is idle. Tether checks the transcript periodically if the shared server is unavailable. Open an older import once to start following it.

## Shared Codex Cloud and Claude sessions

- For **Codex Cloud**, sign in to Codex with ChatGPT on the Tether node using Codex's file credential storage. Open **Find existing sessions → Codex Cloud**, choose a thread, and select **Connect Cloud thread**. The selected Tether workspace groups the session in the sidebar. Codex runs in the thread's Cloud environment. Send follow-ups from Tether or the Codex app. Handle Cloud approval or input prompts and settings in the Codex app. Archiving the Tether entry disconnects its view. Opening the thread again loads any newer turns.
- To use **Claude Remote Control**, open a writable Claude Code session's title menu and select **Turn on Claude Remote Control**. **Open in Claude** takes you to the same session and Claude Code continues running on the node. Send messages from either client. Tether keeps this Claude process available during idle time while Remote Control is on. Turning it off, archiving the session, or stopping its process closes the connection. Enable it again after a node restart. Claude Code must be signed in to a Claude account that allows Remote Control.

---

## Notifications

- **Web and Desktop**: Whenever any Session awaits an approval, finishes a Turn, or encounters an error, Tether fires OS notifications, optional sound alerts, in-app toasts, and tab-title / Dock / taskbar badges according to your settings. Closing the desktop window hides it to the system tray by default so background notifications keep arriving; clicking a notification restores and focuses the window.
- **Android**: Because Tether does not rely on Google Play Services (GMS), signing in starts a lightweight foreground service (persistent status bar entry: **Connected to hub**) to hold the event stream open. When the app is backgrounded, approvals and Turn completions raise instant notifications. **Approval notifications include inline Deny / Allow actions** so you can approve directly from the notification shade (allowing requires unlocking the device); handling an approval on any client immediately clears the notification everywhere.

---

## Client Comparison

All three clients connect to the same Hub and share the same real-time state:

| Capability | Desktop App | Browser (Web) | Android |
|---|---|---|---|
| Messaging, queuing, steering, Discussion Rooms | ✅ | ✅ | ✅ |
| Approvals & question prompts | ✅ | ✅ | ✅ (including notification-shade actions) |
| Session Fork & import local session | ✅ | ✅ | ✅ |
| Session Rewind | ✅ | ✅ | ❌ |
| Interactive terminal & "Open native CLI" | ✅ | ✅ | ❌ |
| Files & Git Diff | ✅ Edit & commit | ✅ Edit & commit | Read-only view |
| Review baseline (Accept/Reject) & Worktrees management | ✅ | ✅ | ❌ |
| IDE mode & multi-session splits (up to 4 panes) | ✅ | ✅ | ❌ |
| Dev server preview & web annotations | ✅ Local port tunnel | ✅ Headless Chromium stream | ✅ Local WebView + touch annotations |
| Machine monitoring & usage analytics | ✅ | ✅ | ✅ |
| Auth & multi-entry automatic failover | Device key · ✅ Auto-failover | Passkey · Single origin | Biometric device key · ✅ Auto-failover |
| Standalone local endpoint (zero-server mode) | ✅ | — (can open local desktop web URL) | ❌ |
| Background presence & OS notifications | ✅ System tray + badges | While tab is open | ✅ Foreground service (no GMS) |

**Which client to pick**:
- **Desktop App** for daily coding and multi-machine work: dedicated window, standalone mode, multi-entry failover, and local-port dev server preview.
- **Browser (Web)** when working from another machine or without installing software: open your HTTPS URL, sign in with your passkey, and access nearly every desktop feature.
- **Android** when away from your desk: no GMS dependency, direct notification-shade approvals, quick diff checks, and live host metrics.

---

## Keyboard Shortcuts

In the table below, `mod` is `⌘` (Command) on macOS and `Ctrl` on Windows/Linux. Press `⌘/Ctrl+/` at any time to open the built-in shortcut reference.

| Category | Shortcut | Action |
|---|---|---|
| **General** | `mod+K` | Open command palette |
| | `mod+P` | Fuzzy jump to Workspace file |
| | `mod+B` | Toggle left sidebar |
| | `mod+O` | Open Workspace in preferred external editor |
| | `mod+,` | Open Settings |
| | `mod+/` | Show keyboard shortcuts |
| **Sessions** | `mod+Shift+O` | New Session |
| | `mod+Alt+[` / `mod+Alt+]` | Previous / next Session |
| | `mod+F` | Search within Session |
| **Right Workbench** | `mod+\` | Toggle right workbench |
| | `` Ctrl+` `` | Open Terminal pane (`` Ctrl+Shift+` `` new terminal) |
| | `mod+Shift+E` | Open Files pane |
| | `mod+Shift+G` | Open Git pane |
| | `mod+Shift+B` | Open Background Tasks pane |
| | `mod+Shift+K` | Open Side Chat pane |
| | `mod+Shift+V` | Open Services pane |
| | `mod+Alt+W` | Open Browser pane |
| | `mod+Alt+E` | Maximize / restore active pane |
| | `mod+Alt+B` | Close all workbench panes |
| **Splits & Editing** | `mod+Alt+D` | Split right |
| | `mod+Alt+Shift+D` | Split down |
| | `mod+Alt+X` | Close active split pane |
| | `mod+S` | Save current file |
| | `mod+R` | Run current file script |
| | `Alt+←` / `Alt+→` | Navigate back / forward to previous edit location |
| **Composer & Approvals** | `mod+Shift+M` | Open model picker |
| | `mod+Shift+A` | Cycle permission mode |
| | `mod+Shift+S` | Stash current draft |
| | `Alt+Enter` | Steer running Turn immediately |
| | `Esc` (in composer) / double `Esc` (outside) | Stop current Turn |
| | `Enter` / `Esc` (pending approval, focus outside composer) | Allow once / Deny |

## Run a session on the hub with files on another machine

In **Add workspace**, choose the machine that owns the files. Browse its folders and select **Run on hub** or **Run on [machine]**. The web client remembers your choice in this browser. With no available agents on the destination, the dialog selects the hub if it has a compatible agent. SSH-only hosts keep using the existing SSH connection.

For a connected node, the hub uses its existing link, including reverse connections. The hub needs a local runner on Linux or macOS. Update both nodes and the hub to enable this option. Native Windows destinations need Windows PowerShell and ripgrep on the node's PATH. In Windows sessions, the Bash tool runs PowerShell commands. WSL distributions have separate folders and appear as separate machines.

Choose the machine and workspace in **New session**. The workspace determines which machine supplies the agents. Adding the same directory with both choices creates two independent session histories sharing the same files. Existing SSH workspaces keep using SSH even when the same host appears as a node.

Run on hub uses restricted MCP tools for project operations. Supported CLI versions are Claude Code 2.1.337 and 2.1.355, Antigravity 1.6.1, Codex 0.179.0, OpenCode 1.19.6 and Copilot 1.0.129. Other versions can still run on the machine. An interactive agent terminal requires separate support. SSH-only targets need POSIX sh and SFTP.

Agents read project instructions remotely. Tether does not import repository hooks, skills, settings or MCP servers into the hub. The hub account and its installed CLIs and configuration must be trusted. Review commands before approval.

On updated nodes, MCP shell jobs survive brief link interruptions. The hub tries to reconnect for 90 seconds. Each job retains the last 1 MiB of output. Abandoned jobs expire after two minutes without a poll. A node restart loses the jobs. SSH, older nodes and interactive terminals do not offer this recovery. If a command or write has an unknown outcome, check the destination before repeating it.

The runner keeps session history and terminal attachments. If the node link drops, start a fresh shell after reconnecting. A hub restart can end active remote jobs. Check the destination before repeating a write or a command whose result did not arrive.
