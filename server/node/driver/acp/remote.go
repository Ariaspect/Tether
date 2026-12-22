package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/target/tools"
)

// A remote session of agy runs as agyRemoteAgent, a custom agent Tether
// writes into the session's scratch directory: it has none of agy's own
// tools, only the MCP server of the workspace's machine. agy ignores the
// client's fs and terminal, and its built-ins would act on the hub.
const agyRemoteAgent = "tether-remote"

// writeAgyRemoteAgent writes agyRemoteAgent for r into cwd, where agy looks
// for a project's agents.
func writeAgyRemoteAgent(cwd string, r *driver.Remote, extra []driver.MCPServer) error {
	dir := filepath.Join(cwd, ".agents", "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name, _, _ := r.MCPServer()
	mcpNames := []string{name}
	for _, s := range extra {
		if s.Name != "" && s.Name != name {
			mcpNames = append(mcpNames, s.Name)
		}
	}
	body := fmt.Sprintf(`---
name: %s
description: Works on a project on another machine, only through the tools of the %q MCP server.
mainAgent: true
subagent: false
tools: []
mcp: [%s]
---
%s
`, agyRemoteAgent, name, strings.Join(mcpNames, ", "), r.Prompt(fmt.Sprintf("%q MCP server's", name)))
	return os.WriteFile(filepath.Join(dir, agyRemoteAgent+".md"), []byte(body), 0o600)
}

// mcpServers are the MCP servers a session is given: the remote tools for a
// workspace on another machine, plus any plugin-supplied extra MCP servers.
func mcpServers(r *driver.Remote, extra []driver.MCPServer) []any {
	out := []any{}
	seen := map[string]bool{}
	if r != nil {
		name, command, args := r.MCPServer()
		seen[name] = true
		out = append(out, map[string]any{"name": name, "command": command, "args": args, "env": []any{}})
	}
	for _, s := range extra {
		if s.Name == "" || s.Command == "" || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		args := s.Args
		if args == nil {
			args = []string{}
		}
		env := make([]map[string]string, 0, len(s.Env))
		for _, k := range slices.Sorted(maps.Keys(s.Env)) {
			env = append(env, map[string]string{"name": k, "value": s.Env[k]})
		}
		out = append(out, map[string]any{
			"name":    s.Name,
			"command": s.Command,
			"args":    args,
			"env":     env,
		})
	}
	return out
}

// mcpCall is how agy shows a call of an MCP tool.
type mcpCall struct {
	ServerName string          `json:"ServerName"`
	ToolName   string          `json:"ToolName"`
	Arguments  json.RawMessage `json:"Arguments"`
}

// remoteTool is the remote tool u calls, "" when u calls none of them.
func remoteTool(u *toolCallUpdate) string {
	if u.Name != nil {
		for _, prefix := range []string{"mcp__target__", "target_", "target/", "target-"} {
			if name, ok := strings.CutPrefix(*u.Name, prefix); ok && slices.Contains(tools.Names, name) {
				return name
			}
		}
	}
	raw := u.RawInput
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = u.Args
	}
	var call mcpCall
	if json.Unmarshal(raw, &call) != nil || call.ServerName != tools.ServerName || !slices.Contains(tools.Names, call.ToolName) {
		return ""
	}
	return call.ToolName
}

// unwrapRemoteTool rewrites agy's call of a remote tool as a call of the
// built-in it stands in for, so it shows as a shell command, a read or an
// edit with its diff rather than as an MCP call.
func unwrapRemoteTool(u *toolCallUpdate) {
	name := remoteTool(u)
	if name == "" {
		return
	}
	raw := u.RawInput
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = u.Args
	}
	var call mcpCall
	json.Unmarshal(raw, &call)
	var in map[string]any
	if len(call.Arguments) == 0 {
		call.Arguments = raw
	}
	json.Unmarshal(call.Arguments, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	kind, title := "other", name
	switch name {
	case "Bash":
		kind, title = "execute", str("command")
	case "BashOutput", "KillShell":
		kind = "execute"
	case "Read":
		kind, title = "read", str("file_path")
	case "Write", "Edit":
		kind, title = "edit", str("file_path")
		content := toolContent{Type: "diff", Path: str("file_path"), NewText: str("content")}
		if name == "Edit" {
			old := str("old_string")
			content.OldText, content.NewText = &old, str("new_string")
		}
		var contents []toolContent
		if u.Content != nil {
			contents = *u.Content
		}
		contents = append(contents, content)
		u.Content = &contents
	case "Glob", "Grep":
		kind, title = "search", str("pattern")
	}
	u.Kind, u.Name = &kind, &name
	if title != "" {
		u.Title = &title
	}
	u.RawInput, u.Args = call.Arguments, nil
}
