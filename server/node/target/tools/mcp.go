package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/target"
)

type request struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve answers MCP requests read from r, one JSON message a line, until r
// ends. Tool calls run concurrently.
func (t *Tools) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	defer t.Close()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var mu sync.Mutex
	reply := func(resp response) {
		resp.JSONRPC = "2.0"
		mu.Lock()
		defer mu.Unlock()
		enc.Encode(resp)
	}
	var wg sync.WaitGroup
	var calls sync.Mutex
	pending := map[string]context.CancelFunc{}
	ctx, stop := context.WithCancel(ctx)
	// Allow piped, one-shot calls to flush on EOF. A disconnected client
	// must not leave a long-running foreground command behind.
	defer func() {
		timer := time.AfterFunc(time.Second, stop)
		wg.Wait()
		timer.Stop()
		stop()
	}()

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			reply(response{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: " + err.Error()}})
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			if req.Method == "notifications/cancelled" {
				var params struct {
					ID json.RawMessage `json:"requestId"`
				}
				if json.Unmarshal(req.Params, &params) == nil {
					calls.Lock()
					if cancel := pending[string(params.ID)]; cancel != nil {
						cancel()
					}
					calls.Unlock()
				}
			}
			continue
		}
		if req.Method == "tools/call" {
			key := string(req.ID)
			calls.Lock()
			if pending[key] != nil {
				calls.Unlock()
				reply(response{ID: req.ID, Error: &rpcError{Code: -32600, Message: "duplicate request id"}})
				continue
			}
			callCtx, cancel := context.WithCancel(ctx)
			pending[key] = cancel
			calls.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer cancel()
				resp := t.handle(callCtx, req)
				calls.Lock()
				delete(pending, key)
				calls.Unlock()
				if callCtx.Err() == nil {
					reply(resp)
				}
			}()
			continue
		}
		reply(t.handle(ctx, req))
	}
	return scanner.Err()
}

func (t *Tools) handle(ctx context.Context, req request) response {
	resp := response{ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		resp.Result = map[string]any{
			"protocolVersion": cmpOr(p.ProtocolVersion, "2025-06-18"),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "tether-target", "version": version.Version},
			"instructions":    t.Instructions(),
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": t.schemas()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}
			break
		}
		resp.Result = t.Call(ctx, p.Name, p.Arguments)
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

// Instructions tell the agent where its tools work.
func (t *Tools) Instructions() string {
	return fmt.Sprintf("These tools work on %s, in the workspace %s. Relative paths are relative to it. "+
		"Each Bash call starts in the workspace directory; cd does not carry over to the next call.", t.where(), t.Root)
}

func (t *Tools) where() string {
	if id := t.T.ID(); id != "local" {
		return "the machine " + strings.TrimPrefix(id, "ssh:")
	}
	return "this machine"
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

func object(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

func (t *Tools) schemas() []tool {
	where := t.where()
	list := []tool{
		{Name: "Bash", Description: fmt.Sprintf("Runs a shell command on %s, in the workspace %s (bash when installed, else sh), and returns its combined stdout and stderr. "+
			"The working directory does not persist between calls. Default timeout 2 minutes, at most 10. "+
			"Set run_in_background for long-running commands such as dev servers, then read their output with BashOutput.", where, t.Root),
			InputSchema: object([]string{"command"}, map[string]any{
				"command":           prop("string", "The command to run"),
				"description":       prop("string", "What the command does, in 5-10 words"),
				"timeout":           prop("number", "Timeout in milliseconds (at most 600000)"),
				"run_in_background": prop("boolean", "Run the command in the background"),
			})},
		{Name: "BashOutput", Description: "Returns the new output of a background command and whether it is still running.",
			InputSchema: object([]string{"bash_id"}, map[string]any{"bash_id": prop("string", "The background shell's id")})},
		{Name: "KillShell", Description: "Stops a background command.",
			InputSchema: object([]string{"shell_id"}, map[string]any{"shell_id": prop("string", "The background shell's id")})},
		{Name: "Read", Description: fmt.Sprintf("Reads a file on %s. Returns lines numbered from 1 (cat -n format), at most 2000 lines unless limit says otherwise; images are returned as images.", where),
			InputSchema: object([]string{"file_path"}, map[string]any{
				"file_path": prop("string", "Absolute path of the file"),
				"offset":    prop("number", "Line to start from, from 1"),
				"limit":     prop("number", "Number of lines to read"),
			})},
		{Name: "Write", Description: fmt.Sprintf("Writes a file on %s, replacing it if it exists and creating missing directories.", where),
			InputSchema: object([]string{"file_path", "content"}, map[string]any{
				"file_path": prop("string", "Absolute path of the file"),
				"content":   prop("string", "The whole new content"),
			})},
		{Name: "Edit", Description: fmt.Sprintf("Replaces exact text in a file on %s. old_string must occur exactly once unless replace_all is set; keep indentation exactly as in the file.", where),
			InputSchema: object([]string{"file_path", "old_string", "new_string"}, map[string]any{
				"file_path":   prop("string", "Absolute path of the file"),
				"old_string":  prop("string", "The text to replace"),
				"new_string":  prop("string", "The replacement"),
				"replace_all": prop("boolean", "Replace every occurrence"),
			})},
		{Name: "Glob", Description: fmt.Sprintf("Finds files on %s by glob pattern (**, *, ?, {a,b}), e.g. \"**/*.go\". Leaves out .git and, where ripgrep is installed, ignored files.", where),
			InputSchema: object([]string{"pattern"}, map[string]any{
				"pattern": prop("string", "The glob pattern"),
				"path":    prop("string", "Directory to search; the workspace when omitted"),
			})},
		{Name: "Grep", Description: fmt.Sprintf("Searches file contents on %s with ripgrep (grep -E where ripgrep is missing).", where),
			InputSchema: object([]string{"pattern"}, map[string]any{
				"pattern":     prop("string", "Regular expression"),
				"path":        prop("string", "File or directory to search; the workspace when omitted"),
				"glob":        prop("string", "Only files matching this glob, e.g. \"*.ts\""),
				"type":        prop("string", "Only files of this ripgrep type, e.g. \"go\""),
				"output_mode": map[string]any{"type": "string", "enum": []string{"content", "files_with_matches", "count"}, "description": "What to return; files_with_matches by default"},
				"-i":          prop("boolean", "Ignore case"),
				"-n":          prop("boolean", "Line numbers in content mode (default true)"),
				"-A":          prop("number", "Lines after each match (content mode)"),
				"-B":          prop("number", "Lines before each match (content mode)"),
				"-C":          prop("number", "Lines around each match (content mode)"),
				"multiline":   prop("boolean", "Let the pattern span lines"),
				"head_limit":  prop("number", "Return at most this many lines"),
				"offset":      prop("number", "Skip this many lines first"),
			})},
	}
	for i := range list {
		list[i].Annotations = map[string]any{"readOnlyHint": slices.Contains(ReadOnly, list[i].Name)}
		// Claude Code: never defer these behind tool search.
		list[i].Meta = map[string]any{"anthropic/alwaysLoad": true}
	}
	if target.DrivePath(t.Root) {
		list[0].Description = strings.Replace(list[0].Description, "bash when installed, else sh", "Windows PowerShell", 1)
	}
	if t.Restricted {
		list = slices.DeleteFunc(list, func(v tool) bool { return !slices.Contains(ReadOnly, v.Name) })
	}
	return list
}
