package claude

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

func TestRemoteArgs(t *testing.T) {
	spec := driver.Spec{ReadOnly: true, Remote: &driver.Remote{Target: "ssh:deck", Dir: "/home/deck/game", Tools: []string{"/n/tether-node", "mcp-target", "--target", "ssh:deck"}}}
	a := args(spec, "s1")
	flag := func(name string) []string {
		var vals []string
		for i, v := range a {
			if v == name && i+1 < len(a) {
				vals = append(vals, a[i+1])
			}
		}
		return vals
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command    string   `json:"command"`
			Args       []string `json:"args"`
			AlwaysLoad bool     `json:"alwaysLoad"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(flag("--mcp-config")[0]), &cfg); err != nil {
		t.Fatal(err)
	}
	if s := cfg.MCPServers["target"]; !s.AlwaysLoad || s.Command != "/n/tether-node" || !slices.Equal(s.Args, []string{"mcp-target", "--target", "ssh:deck"}) {
		t.Fatalf("mcp config %+v", cfg)
	}
	if flags := flag("--tools"); len(flags) != 1 || flags[0] != "" || !slices.Contains(a, "--strict-mcp-config") {
		t.Fatal(a)
	}
	disallowed := strings.Join(flag("--disallowedTools"), ",")
	for _, name := range []string{"mcp__target__Edit", "mcp__target__Write"} {
		if !slices.Contains(strings.Split(disallowed, ","), name) {
			t.Errorf("%s not disallowed: %s", name, disallowed)
		}
	}
	if allowed := flag("--allowedTools"); len(allowed) != 1 || !strings.Contains(allowed[0], "mcp__target__Read") || strings.Contains(allowed[0], "Bash,") {
		t.Errorf("allowed %v", allowed)
	}
	if p := flag("--append-system-prompt"); len(p) != 1 || !strings.Contains(p[0], "/home/deck/game") {
		t.Errorf("prompt %v", p)
	}
	if local := args(driver.Spec{}, "s1"); slices.Contains(local, "--mcp-config") {
		t.Errorf("local session got remote flags: %v", local)
	}
}

func TestRemoteToolsShowAsBuiltins(t *testing.T) {
	it := toolItem("t1", "mcp__target__Edit", json.RawMessage(`{"file_path":"/w/a.go","old_string":"a","new_string":"b"}`))
	call := it.GetTool()
	if call.Kind != nodev1.ToolKind_TOOL_KIND_EDIT || call.Title != "/w/a.go" || len(call.GetFileChanges().GetChanges()) != 1 {
		t.Fatalf("edit shown as %v", call)
	}
	if k := toolItem("t2", "mcp__target__Bash", json.RawMessage(`{"command":"ls"}`)).GetTool().Kind; k != nodev1.ToolKind_TOOL_KIND_SHELL {
		t.Fatalf("bash kind %v", k)
	}
	if k := toolItem("t3", "mcp__other__Bash", json.RawMessage(`{}`)).GetTool().Kind; k != nodev1.ToolKind_TOOL_KIND_OTHER {
		t.Fatalf("other server's tool kind %v", k)
	}
}

func TestRemoteEditsFollowMode(t *testing.T) {
	c := &conn{}
	for _, tc := range []struct {
		mode string
		plan bool
		tool string
		want bool
	}{
		{"acceptEdits", false, "mcp__target__Edit", true},
		{"acceptEdits", false, "mcp__target__Write", true},
		{"acceptEdits", false, "mcp__target__Bash", false},
		{"acceptEdits", false, "Edit", false}, // the CLI decides its own
		{"default", false, "mcp__target__Edit", false},
		{"acceptEdits", true, "mcp__target__Edit", false},
	} {
		c.settings = driver.Settings{Mode: tc.mode, Plan: tc.plan}
		if got := c.autoAllowed(tc.tool); got != tc.want {
			t.Errorf("%s plan=%v %s: %v", tc.mode, tc.plan, tc.tool, got)
		}
	}
}

// Claude Code's own interface opened on a remote workspace has the same
// remote tools as its sessions.
func TestInteractiveRemote(t *testing.T) {
	d := &Driver{Bin: "/bin/claude"}
	argv := d.InteractiveRemote(&driver.Remote{Target: "ssh:deck", Dir: "/home/deck/game", Tools: []string{"/n/tether-node", "mcp-target"}})
	if argv[0] != "/bin/claude" || !slices.Contains(argv, "--mcp-config") || !slices.Contains(argv, "--tools") || !slices.Contains(argv, "--append-system-prompt") {
		t.Fatalf("argv %q", argv)
	}
	if slices.Contains(argv, "--session-id") || slices.Contains(argv, "-p") {
		t.Fatalf("not interactive: %q", argv)
	}
}

func TestExtraMCPServersArgs(t *testing.T) {
	spec := driver.Spec{
		ExtraMCPServers: []driver.MCPServer{{
			Name:    "tailnet-worker",
			Command: "/p/tailnet-worker",
			Args:    []string{"mcp"},
			Env:     map[string]string{"TAILNET_LLM_BASE_URL": "https://openrouter.ai/api/v1"},
		}},
	}
	argv := args(spec, "s1")
	idx := slices.Index(argv, "--mcp-config")
	if idx < 0 || idx+1 >= len(argv) {
		t.Fatalf("missing --mcp-config: %q", argv)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argv[idx+1]), &cfg); err != nil {
		t.Fatalf("invalid mcp-config: %v", err)
	}
	srv := cfg.MCPServers["tailnet-worker"]
	if srv.Command != "/p/tailnet-worker" || srv.Env["TAILNET_LLM_BASE_URL"] != "https://openrouter.ai/api/v1" {
		t.Fatalf("unexpected mcp-config entry: %+v", srv)
	}
}
