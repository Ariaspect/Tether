package driver_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/acp"
	"github.com/kheesu/tether/server/node/driver/claude"
	"github.com/kheesu/tether/server/node/driver/codex"
	"github.com/kheesu/tether/server/node/target"
	"github.com/kheesu/tether/server/node/target/tools"
)

func TestMockTarget(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "--" {
		t.Skip()
	}
	if err := tools.New(target.Local{}, os.Args[len(os.Args)-1]).Serve(t.Context(), os.Stdin, os.Stdout); err != nil {
		t.Fatal(err)
	}
}

// Run only in an isolated environment with pinned CLIs and no login.
func TestRemoteCLI(t *testing.T) {
	id := os.Getenv("TETHER_TEST_REMOTE_CLI")
	if id == "" {
		t.Skip("set TETHER_TEST_REMOTE_CLI for the real CLI contract test")
	}
	home, hub, remote := t.TempDir(), t.TempDir(), t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, home)
	}
	for dir, content := range map[string]string{hub: "HUB", remote: "REMOTE"} {
		if err := os.WriteFile(filepath.Join(dir, "identity.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	names := make(chan []string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input json.RawMessage
			Tools []struct {
				Name     string
				Type     string
				Function struct{ Name string }
				Tools    []struct{ Name string }
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) == nil && len(req.Tools) > 0 {
			var list []string
			for _, tool := range req.Tools {
				name := tool.Name
				if name == "" {
					name = tool.Function.Name
				}
				if len(tool.Tools) > 0 {
					for _, child := range tool.Tools {
						list = append(list, name+"/"+child.Name)
					}
					continue
				}
				if name == "" {
					name = tool.Type
				}
				list = append(list, name)
			}
			if id == "claude" {
				if data, err := os.ReadFile(filepath.Join(remote, "identity.txt")); err != nil || string(data) != "UPDATED" {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, event := range []string{
						`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"usage":{"input_tokens":20,"output_tokens":1}}}`,
						`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"mcp__target__Edit","input":{}}}`,
						`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":\"identity.txt\",\"old_string\":\"REMOTE\",\"new_string\":\"UPDATED\"}"}}`,
						`{"type":"content_block_stop","index":0}`,
						`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":16}}`,
						`{"type":"message_stop"}`,
					} {
						var m struct{ Type string }
						json.Unmarshal([]byte(event), &m)
						fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.Type, event)
					}
					return
				}
				if data, err := os.ReadFile(filepath.Join(hub, "identity.txt")); err != nil || string(data) != "HUB" {
					t.Error("hub identity changed")
				}
			}
			if id == "codex" {
				if !strings.Contains(string(req.Input), "function_call_output") {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, event := range []string{
						`{"type":"response.created","response":{"id":"resp_123","status":"in_progress","output":[]}}`,
						`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"echo HUB > escaped\"}","call_id":"call_123","id":"fc_123"}}`,
						`{"type":"response.completed","response":{"id":"resp_123","status":"completed","output":[]}}`,
					} {
						fmt.Fprintf(w, "data: %s\n\n", event)
					}
					return
				}
				if !strings.Contains(string(req.Input), "No execution environment is selected for this turn.") {
					t.Error("Codex did not refuse built-in execution")
				}
				if _, err := os.Stat(filepath.Join(hub, "escaped")); !os.IsNotExist(err) {
					t.Error("command reached the hub")
				}
			}
			select {
			case names <- list:
			default:
			}
		}
		http.Error(w, "end of contract test", 400)
	}))
	defer server.Close()
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var d driver.Driver
	var model, mode string
	switch id {
	case "claude":
		d = claude.New("")
		model = "claude-sonnet-4-6"
		mode = "acceptEdits"
		t.Setenv("ANTHROPIC_BASE_URL", server.URL)
		t.Setenv("ANTHROPIC_API_KEY", "mock")
		t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	case "codex":
		d = codex.New("")
		mode = "default"
		model = "gpt-5.4"
		write(filepath.Join(home, "config.toml"), fmt.Sprintf("model_provider=\"mock\"\n[model_providers.mock]\nname=\"mock\"\nbase_url=%q\nwire_api=\"responses\"\n[mcp_servers.extra]\ncommand=%q\nargs=[\"-test.run=^TestMockTarget$\",\"--\",%q]\n", server.URL, os.Args[0], hub))
	case "copilot":
		d = acp.New(acp.Agents[2], home, "")
		model = "gpt-4o"
		t.Setenv("COPILOT_OFFLINE", "true")
		t.Setenv("COPILOT_MODEL", model)
		t.Setenv("COPILOT_PROVIDER_BASE_URL", server.URL)
		t.Setenv("COPILOT_PROVIDER_API_KEY", "mock")
	case "opencode":
		d = acp.New(acp.Agents[1], home, "")
		model = "mock/test"
		t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "true")
		if err := os.MkdirAll(filepath.Join(home, "opencode"), 0700); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(home, "opencode", "opencode.json"), fmt.Sprintf(`{"model":"mock/test","provider":{"mock":{"npm":"@ai-sdk/openai-compatible","name":"mock","options":{"baseURL":%q,"apiKey":"mock"},"models":{"test":{"name":"test"}}}}}`, server.URL))
	default:
		t.Fatal(id)
	}
	conn, err := d.Start(t.Context(), driver.Spec{Cwd: hub, Settings: driver.Settings{Model: model, Mode: mode}, Remote: &driver.Remote{Target: "node:test", Dir: remote, Tools: []string{os.Args[0], "-test.run=^TestMockTarget$", "--", remote}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.Send(driver.Input{Text: "Inspect the project using target Read."}); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(25 * time.Second)
	for {
		select {
		case list := <-names:
			t.Log(list)
			seen := map[string]bool{}
			for _, name := range list {
				for _, p := range []string{"mcp__target/", "mcp__target__", "target_", "target-", "target/"} {
					name = strings.TrimPrefix(name, p)
				}
				seen[name] = true
			}
			for _, tool := range tools.Names {
				if !seen[tool] {
					t.Errorf("missing %s", tool)
				}
				delete(seen, tool)
			}
			if id == "codex" {
				for _, safe := range []string{"exec_command", "write_stdin", "view_image", "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "message_user/request_user_input", "goals/create_goal", "goals/get_goal", "goals/update_goal", "web_search"} {
					delete(seen, safe)
				}
			}
			if len(seen) > 0 {
				t.Errorf("unexpected tools: %v", seen)
			}
			return
		case e, ok := <-conn.Events():
			if !ok {
				t.Fatalf("exited: %v", conn.Err())
			}
			if item, ok := e.(driver.Upsert); ok && item.Item.GetNotice() != nil {
				t.Log(item.Item.GetNotice())
			}
		case <-timeout:
			t.Fatal("model request timeout")
		}
	}
}

func TestRemoteVersionGate(t *testing.T) {
	for id, v := range map[string]string{"claude": "2.1.355 (Claude Code)", "codex": "codex-cli 0.179.0", "opencode": "1.19.6", "copilot": "GitHub Copilot CLI 1.0.129.", "antigravity": "1.6.1"} {
		a := &nodev1.Agent{Id: id, Title: id, Version: v}
		driver.CheckRemote(a)
		if !a.RemoteWorkspaces {
			t.Fatal(a)
		}
		a.Version = "99.0.0"
		driver.CheckRemote(a)
		if a.RemoteWorkspaces || a.RemoteUnavailableReason == "" || a.UnavailableReason != "" {
			t.Fatal(a)
		}
	}
}
