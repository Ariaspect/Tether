package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

// An Antigravity session of a workspace on another machine runs as the
// custom agent that has only the remote tools, gets their MCP server, shows
// their calls as the built-ins they stand in for, reads without asking, and
// refuses any other tool.
func TestRemoteAntigravity(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	build := exec.Command("go", "build", "-o", bin, "../../../hub/testdata/fakeacp")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build fakeacp: %v", err)
	}
	log, argvFile := filepath.Join(dir, "log.jsonl"), filepath.Join(dir, "argv")
	t.Setenv("FAKEACP_LOG", log)
	t.Setenv("FAKEACP_ARGV", argvFile)
	d := New(Agent{ID: "antigravity", Title: "Antigravity", Command: bin, Args: []string{"acp"}}, filepath.Join(dir, "probe"), "")

	cwd := t.TempDir()
	remote := &driver.Remote{Target: "ssh:deck", Dir: "/srv/p", Tools: []string{"/n/tether-node", "mcp-target", "--root", "/srv/p"}}
	conn, err := d.Start(context.Background(), driver.Spec{Cwd: cwd, Remote: remote})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Send(driver.Input{Text: "remote-read remote-edit shell-rw"})
	var text string
	var edit *nodev1.ToolCall
	var refused bool
	for ev := range conn.Events() {
		switch ev := ev.(type) {
		case driver.Upsert:
			it := ev.Item
			if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
				// Only the edit asks: approve it.
				if err := conn.Answer(it, "allow_once", ""); err != nil {
					t.Fatal(err)
				}
			}
			if call := it.GetTool(); call != nil && it.Id == "tc-remote-edit-1" {
				edit = call
			}
			if strings.Contains(it.GetNotice().GetText(), "rm -rf /tmp/x") {
				refused = true
			}
			if s := it.GetText().GetText(); s != "" {
				text = s
			}
		case driver.TurnEnded:
			conn.Close()
		}
	}
	for _, want := range []string{"[remote-read:allow_once]", "[remote-edit:allow_once]", "[shell-rw:reject_once]"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in %q", want, text)
		}
	}
	if !refused {
		t.Error("no notice of the refused tool")
	}
	if edit == nil || edit.Kind != nodev1.ToolKind_TOOL_KIND_EDIT || edit.Title != "/srv/p/a.go" ||
		len(edit.GetFileChanges().GetChanges()) != 1 || !strings.Contains(edit.GetFileChanges().GetChanges()[0].UnifiedDiff, "+two") {
		t.Errorf("edit shown as %v", edit)
	}

	argv, _ := os.ReadFile(argvFile)
	if !strings.Contains(string(argv), "--agent\n"+agyRemoteAgent) {
		t.Errorf("argv %q", argv)
	}
	agent, err := os.ReadFile(filepath.Join(cwd, ".agents", "agents", agyRemoteAgent+".md"))
	if err != nil || !strings.Contains(string(agent), "tools: []\nmcp: [target]") || !strings.Contains(string(agent), "/srv/p") {
		t.Errorf("agent %q: %v", agent, err)
	}
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var servers []map[string]any
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var m struct {
			Method string `json:"method"`
			Params struct {
				McpServers []map[string]any `json:"mcpServers"`
			} `json:"params"`
		}
		json.Unmarshal(sc.Bytes(), &m)
		if m.Method == "session/new" {
			servers = m.Params.McpServers
		}
	}
	if len(servers) != 1 || servers[0]["name"] != "target" || servers[0]["command"] != "/n/tether-node" {
		t.Errorf("mcp servers %v", servers)
	}
}

// Agents that can't be kept to the remote tools refuse a remote workspace.
func TestRemoteUnsupported(t *testing.T) {
	d := New(Agent{ID: "opencode", Command: "opencode"}, t.TempDir(), "")
	_, err := d.Start(context.Background(), driver.Spec{Cwd: t.TempDir(), Remote: &driver.Remote{Target: "ssh:deck", Dir: "/srv/p", Tools: []string{"x"}}})
	if err != driver.ErrRemoteUnsupported {
		t.Fatalf("err %v", err)
	}
}

func TestExtraMCPServers(t *testing.T) {
	got := mcpServers(nil, []driver.MCPServer{{
		Name:    "tailnet-worker",
		Command: "/p/tailnet-worker",
		Args:    []string{"mcp"},
		Env:     map[string]string{"TAILNET_LLM_BASE_URL": "https://openrouter.ai/api/v1"},
	}})
	if len(got) != 1 {
		t.Fatalf("expected 1 mcp server, got %d", len(got))
	}
	entry := got[0].(map[string]any)
	env := entry["env"].([]map[string]string)
	if entry["name"] != "tailnet-worker" || len(env) != 1 || env[0]["name"] != "TAILNET_LLM_BASE_URL" {
		t.Fatalf("unexpected acp mcp server entry: %#v", entry)
	}
}

func TestNodeMCPOptIn(t *testing.T) {
	t.Setenv("TETHER_NODE_MCP_AGENTS", "opencode,copilot")
	r := &driver.Remote{Target: "node:box", Dir: "/remote", Tools: []string{"tether-node", "mcp-target"}}
	for _, id := range []string{"opencode", "copilot"} {
		if !r.NodeMCP(id) {
			t.Fatal(id)
		}
		c := &conn{agentID: id, spec: driver.Spec{Remote: r}}
		prompt := c.buildPrompt(driver.Input{Text: "hello"})[0].(textBlock)
		if !strings.Contains(prompt.Text, "/remote") || !strings.Contains(prompt.Text, "hello") {
			t.Fatal(prompt)
		}
	}
	r.Target = "ssh:box"
	if r.NodeMCP("copilot") {
		t.Fatal("changed legacy SSH behavior")
	}
}
