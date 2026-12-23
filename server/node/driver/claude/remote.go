package claude

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/target/tools"
)

// remoteTool is the name Claude gives the remote tool of a built-in.
func remoteTool(name string) string { return "mcp__" + tools.ServerName + "__" + name }

// builtinName is the built-in a remote tool stands in for, else name.
func builtinName(name string) string {
	if rest, ok := strings.CutPrefix(name, "mcp__"+tools.ServerName+"__"); ok && slices.Contains(tools.Names, rest) {
		return rest
	}
	return name
}

// mcpConfigArgs returns the --mcp-config flag combining any remote target
// server and plugin-supplied ExtraMCPServers, or nil when neither is set.
func mcpConfigArgs(spec driver.Spec) []string {
	servers := make(map[string]any)
	if r := spec.Remote; r != nil && len(r.Tools) > 0 {
		name, command, args := r.MCPServer()
		// alwaysLoad keeps the tools in the prompt rather than behind tool
		// search: they replace the built-ins the agent always has.
		servers[name] = map[string]any{"type": "stdio", "command": command, "args": args, "alwaysLoad": true}
	}
	if spec.Remote != nil {
		spec.ExtraMCPServers = nil
	}
	for _, s := range spec.ExtraMCPServers {
		if s.Name == "" || s.Command == "" {
			continue
		}
		if _, exists := servers[s.Name]; exists {
			continue
		}
		args := s.Args
		if args == nil {
			args = []string{}
		}
		entry := map[string]any{
			"type":    "stdio",
			"command": s.Command,
			"args":    args,
		}
		if len(s.Env) > 0 {
			entry["env"] = s.Env
		}
		servers[s.Name] = entry
	}
	if len(servers) == 0 {
		return nil
	}
	config, _ := json.Marshal(map[string]any{"mcpServers": servers})
	return []string{"--mcp-config", string(config)}
}

// remoteArgs are the flags that make a conversation work on spec.Remote.
func remoteArgs(spec driver.Spec) []string {
	r := spec.Remote
	if r == nil || len(r.Tools) == 0 {
		return nil
	}
	var allowed []string
	for _, name := range tools.ReadOnly {
		allowed = append(allowed, remoteTool(name))
	}
	return []string{
		"--tools", "", "--strict-mcp-config", "--disable-slash-commands",
		// Reading needs no approval, as with the built-ins.
		"--allowedTools", strings.Join(allowed, ","),
		"--append-system-prompt", r.Prompt(remoteTool("*")),
	}
}

// autoAllowed tells whether the CLI asks about a tool that the current mode
// allows without asking: the CLI allows its own edits in acceptEdits mode,
// but not the remote ones that stand in for them.
func (c *conn) autoAllowed(toolName string) bool {
	switch builtinName(toolName) {
	case "Edit", "Write":
		if toolName == builtinName(toolName) {
			return false
		}
		c.mu.Lock()
		mode := c.settings.Mode
		plan := c.settings.Plan
		c.mu.Unlock()
		return !plan && (mode == "acceptEdits" || mode == "bypassPermissions")
	}
	return false
}
