package driver

import (
	"fmt"
	"os"
	"strings"

	"github.com/kheesu/tether/server/node/target"
	"github.com/kheesu/tether/server/node/target/tools"
)

// Host is the machine the workspace is on, as the agent is told it.
func (r *Remote) Host() string { return strings.TrimPrefix(r.Target, "ssh:") }

// MCPServer is the name, command and arguments of the MCP server on stdio
// that serves the remote tools.
func (r *Remote) MCPServer() (name, command string, args []string) {
	return tools.ServerName, r.Tools[0], r.Tools[1:]
}

// Prompt is the instruction every agent of a remote workspace is given.
// toolRef is how the agent names the remote tools, e.g. "mcp__target__*".
func (r *Remote) Prompt(toolRef string) string {
	prefix := ""
	if target.DrivePath(r.Dir) {
		prefix = "The Bash tool runs Windows PowerShell. Use PowerShell syntax and drive paths with forward slashes.\n"
	}
	return prefix + fmt.Sprintf(`# Remote workspace
The project you work on is on the machine %[1]q, in %[2]s. You yourself run on another machine, in a scratch directory that is not the project: ignore that directory and its git status.
Work on the project only with the %[3]s tools (%[4]s); they act on %[1]q. Give paths under %[2]s, absolute or relative to it. Each Bash call starts in %[2]s.
Before starting, read %[2]s/CLAUDE.md (and AGENTS.md) if they exist: they are the project's instructions.`,
		r.Host(), r.Dir, toolRef, strings.Join(tools.Names, ", "))
}

// NodeMCPEnabled opts individual drivers into experimental target MCP
// support. These CLIs may retain built-ins, so never advertise SSH parity.
func NodeMCPEnabled(id string) bool {
	switch id {
	case "opencode", "copilot", "codex":
	default:
		return false
	}
	for _, name := range strings.Split(os.Getenv("TETHER_NODE_MCP_AGENTS"), ",") {
		if strings.TrimSpace(name) == id {
			return true
		}
	}
	return false
}

func (r *Remote) NodeMCP(id string) bool {
	return r != nil && strings.HasPrefix(r.Target, "node:") && len(r.Tools) > 0 && NodeMCPEnabled(id)
}
