package node

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
)

const managedDelegationSkill = `---
name: tether-delegation
description: Delegate parallel sub-tasks to other coding agents (Claude, Codex, Antigravity, OpenCode, Copilot) on this machine or remote machines connected to the Tether hub, read session results, and watch for completion.
---

# Tether Multi-Agent Orchestration

You are running inside Tether. The environment already provides:
- ` + "`$TETHER_CLI`" + ` — path to the orchestration CLI
- ` + "`$TETHER_SOCKET`" + `, ` + "`$TETHER_SESSION`" + `, ` + "`$TETHER_SESSION_TOKEN`" + ` — bound to your current session

## Core Commands

1. **Discover machines, workspaces, and agents**
   ` + "```bash" + `
   "$TETHER_CLI" nodes
   ` + "```" + `

2. **Browse, read, pull, or push files and directories across workspaces and machines** (no remote agent needed; supports binary files and recursive directory copy):
   ` + "```bash" + `
   "$TETHER_CLI" file ls     [--node <node-id>] [--workspace <workspaces/...>] [--path <dir>]
   "$TETHER_CLI" file search [--node <node-id>] [--workspace <workspaces/...>] --query <pattern>
   "$TETHER_CLI" file read   [--node <node-id>] [--workspace <workspaces/...>] --path <file>
   "$TETHER_CLI" file pull   [--node <node-id>] [--workspace <workspaces/...>] --path <file-or-dir> [--dest <dest>] [--force]
   "$TETHER_CLI" file push   --path <file-or-dir> [--node <node-id>] [--workspace <workspaces/...>] [--dest <dest>] [--force]
   ` + "```" + `
   - Reading (` + "`ls`" + `, ` + "`search`" + `, ` + "`read`" + `, ` + "`pull`" + ` into your current workspace) never requires approval.
   - Pushing (` + "`push`" + `) to a different machine prompts the user for approval by default (configurable in Settings).
   - Omitting ` + "`--dest`" + ` places the copied file or directory at its base name in the destination workspace root; pass ` + "`--force`" + ` to overwrite existing files.

3. **Delegate a task as a real child session** (pass ` + "`--watch`" + ` to subscribe until the delegated turn finishes — intermediate ` + "`needs_input`" + ` and ` + "`stalled`" + ` notices do not consume the watch)
   ` + "```bash" + `
   "$TETHER_CLI" delegate start \
     --agent claude \
     --task-name "Audit webhook verification" \
     --watch \
     --task "Review src/webhook.ts for signature and replay bugs."
   ` + "```" + `
   Optional flags:
   - ` + "`--node <node-id>`" + ` and ` + "`--workspace <workspaces/...>`" + ` to delegate to another machine on the hub (max 1 cross-node hop)
   - ` + "`--model <id>`" + ` / ` + "`--mode <id>`" + ` to override the default model or permission mode
   - ` + "`--worktree <branch>`" + ` (and optional ` + "`--base <ref>`" + `) to isolate parallel code edits in ` + "`<repo>.worktrees/<branch>`" + `

4. **List and inspect sessions or earlier turns** (` + "`<ref>`" + ` is ` + "`sessions/<id>`" + ` or ` + "`<node>/sessions/<id>`" + `)
   ` + "```bash" + `
   "$TETHER_CLI" thread list [--node <node-id>] [--parent <sessions/...>]
   "$TETHER_CLI" thread read <ref>
   "$TETHER_CLI" thread read <ref> --messages --from 1 --to 5
   ` + "```" + `

5. **Follow up, answer a child's approval/question, wait, cancel, or manage watches**
   ` + "```bash" + `
   "$TETHER_CLI" thread send <ref> --watch [--interrupt] [--note "..."] --text "Please also add a regression test."
   "$TETHER_CLI" thread answer <ref> --item <item-id> [--option <option-id>] [--text "..."] [--answers-json '[["Option A"]]']
   "$TETHER_CLI" thread wait <ref> [--timeout 300s]
   "$TETHER_CLI" thread cancel <ref>
   "$TETHER_CLI" thread archive <ref>
   "$TETHER_CLI" thread watch <ref> [--note "..."]
   "$TETHER_CLI" thread unwatch <ref>
   "$TETHER_CLI" thread watches
   ` + "```" + `

   (For MCP-native tools, ` + "`\"$TETHER_CLI\" mcp`" + ` also exposes the same orchestration commands over stdio JSON-RPC.)

## Recommended Workflow
- For parallel tasks, launch all child sessions with ` + "`--watch`" + ` and finish your turn concisely; Tether keeps each watch alive until that delegated turn (and any queued follow-ups) finishes, and coalesces callbacks into one follow-up turn once you are idle.
- When reporting delegation status or results to the user, reference each child session with a Markdown link ` + "`[task name](tether-session://<node>/sessions/<id>)`" + ` (matching the watch callback format) so the client renders it as a clickable subagent link.
- Use ` + "`--worktree <branch>`" + ` only when multiple agents will edit files concurrently in the same Git repository; read-only reviews should share the current workspace directly.
- If a child reports ` + "`needs_input`" + `, the callback already lists the pending prompt title, ` + "`item`" + ` id, and option IDs so you can answer directly via ` + "`thread answer`" + ` (omitting ` + "`--option`" + ` selects the primary allow/submit option automatically) or ask the user. **The watch remains active after answering — do not re-run ` + "`thread watch`" + `.**
- If a child reports ` + "`stalled`" + ` (no progress for 15 minutes), inspect it with ` + "`thread read <ref>`" + `, nudge it with ` + "`thread send`" + `, or stop it with ` + "`thread cancel`" + `; the watch still stays active until the turn ends or you call ` + "`thread unwatch <ref>`" + `.
- After reading a child's result with ` + "`thread read`" + `, confirming no follow-up is needed, and verifying it is not a failure awaiting investigation, archive it via ` + "`thread archive <ref>`" + ` to release its idle process; users can still open archived sessions via ` + "`tether-session://`" + ` links.

## Multi-Agent Discussion Rooms

When you want multiple agents on this node to independently analyze a design, debate trade-offs, or review a proposal without manually relaying messages between them, open a **discussion room** (deterministic moderator: blind round → incremental cross-examination → chair synthesis; participants default to read-only):

1. **Start a discussion room with ` + "`--watch`" + `** (presets: ` + "`committee`" + `, ` + "`oxford`" + ` [pro/con/judge], ` + "`review`" + ` [author/reviewer]):
   ` + "```bash" + `
   "$TETHER_CLI" discuss start \
     --preset committee \
     --title "Auth redesign review" \
     --participant claude \
     --participant codex \
     --participant opencode \
     --watch \
     --topic "Compare JWT vs opaque session tokens for our hub API."
   ` + "```" + `
   - Repeatable ` + "`--participant agent[:model[:role[:name]]]`" + ` or ` + "`--participants-json '[...]'" + ` configures participants (min 2; same node).
   - End your turn concisely after starting with ` + "`--watch`" + `; Tether will wake you automatically when the chair finishes synthesis (or if a participant triggers ` + "`needs_input`" + `, which you can answer on the room ref via ` + "`thread answer`" + `).

2. **Read the synthesis & entries, follow up, summarize early, or stop**:
   ` + "```bash" + `
   "$TETHER_CLI" discuss read <ref>
   "$TETHER_CLI" discuss post <ref> --watch --text "What about mobile offline refresh?"
   "$TETHER_CLI" discuss post <ref> --steer --text "Please also consider Windows compatibility."
   "$TETHER_CLI" discuss post <ref> --summarize --watch
   "$TETHER_CLI" discuss stop <ref>
   ` + "```" + `
`

const managedSkillMarker = ".tether-sha256"

// ensureDelegationSkills writes the managed tether-delegation SKILL.md into
// standard agent skill directories under homeDir, skipping any file that the
// user manually customized.
func ensureDelegationSkills(homeDir string) {
	if homeDir == "" {
		return
	}
	roots := []string{
		filepath.Join(homeDir, ".agents", "skills"),
		filepath.Join(homeDir, ".claude", "skills"),
	}
	for _, root := range roots {
		dir := filepath.Join(root, "tether-delegation")
		if err := installManagedSkill(dir, managedDelegationSkill); err != nil {
			slog.Warn("install managed delegation skill", "dir", dir, "err", err)
			continue
		}
	}
}

func installManagedSkill(dir, content string) error {
	skillPath := filepath.Join(dir, "SKILL.md")
	markerPath := filepath.Join(dir, managedSkillMarker)
	wantHash := sha256Hex([]byte(content))

	if existing, err := os.ReadFile(skillPath); err == nil {
		curHash := sha256Hex(existing)
		if curHash == wantHash {
			return nil
		}
		recorded, merr := os.ReadFile(markerPath)
		if merr != nil || string(recorded) != curHash {
			// User modified or authored SKILL.md themselves; never overwrite.
			return nil
		}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(skillPath, []byte(content), 0o644); err != nil {
		return err
	}
	return writeFileAtomic(markerPath, []byte(wantHash), 0o644)
}

// removeManagedSkill removes dir/SKILL.md only when it still matches the hash
// recorded by installManagedSkill, leaving user-edited files intact.
func removeManagedSkill(dir string) {
	skillPath := filepath.Join(dir, "SKILL.md")
	markerPath := filepath.Join(dir, managedSkillMarker)
	existing, err := os.ReadFile(skillPath)
	if err != nil {
		return
	}
	recorded, merr := os.ReadFile(markerPath)
	if merr != nil || string(recorded) != sha256Hex(existing) {
		return
	}
	_ = os.Remove(skillPath)
	_ = os.Remove(markerPath)
	_ = os.Remove(dir)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tether-skill-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
