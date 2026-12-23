package hub_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub"
)

func TestAgyHistoryTerminal(t *testing.T) {
	bin := tools(t)
	agy := filepath.Join(bin, "agy"+exe)
	build(t, agy, "./testdata/fakeacp")
	t.Setenv("PATH", bin)
	const handle = "01234567-89ab-cdef-0123-456789abcdef"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("FAKEACP_SESSION_ID", handle)
	log := filepath.Join(home, "acp.log")
	t.Setenv("FAKEACP_LOG", log)
	th := startHub(t, bin, hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	view := runSession(t, th, &nodev1.CreateSessionRequest{Agent: "antigravity", Text: "web prompt"})
	assertTurnEnd(t, view)
	api := th.client("/nodes/" + th.local)
	terminals := nodev1connect.NewTerminalServiceClient(api)
	sessions := nodev1connect.NewSessionServiceClient(api)
	req := &nodev1.CreateTerminalRequest{Workspace: view.Session.Workspace, Agent: "antigravity", Session: view.Session.Name}

	// Agy writes the transcript independently of the ACP process.
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", handle, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	web := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"%s","content":"<USER_REQUEST>web prompt</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"收到：web prompt"}
`, view.Items[0].CreateTime.AsTime().Format(time.RFC3339Nano), view.Items[len(view.Items)-1].CreateTime.AsTime().Format(time.RFC3339Nano))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cli := fmt.Sprintf(`{"step_index":2,"type":"USER_INPUT","status":"DONE","created_at":"%s","content":"<USER_REQUEST>terminal prompt</USER_REQUEST>"}
{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"terminal reply"}
`, now, now)
	if err := os.WriteFile(path, []byte(web), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		created, err := terminals.CreateTerminal(th.ctx, req)
		if err != nil || created.Terminal.NativeMode != "history" {
			t.Fatalf("open: %v, %v", created, err)
		}
		name := created.Terminal.Name
		renamed, err := terminals.UpdateTerminal(th.ctx, &nodev1.UpdateTerminalRequest{Name: name, Title: "Agy CLI"})
		if err != nil || renamed.Terminal.NativeMode != "history" {
			t.Fatalf("rename: %v, %v", renamed, err)
		}
		list, err := terminals.ListTerminals(th.ctx, &nodev1.ListTerminalsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, term := range list.Terminals {
			if term.Name == name && term.NativeMode == "history" && term.Session == req.Session {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing linked terminal: %v", list)
		}
		tc := attachAgentTerminal(t, th, name)
		tc.outputUntil("fake agy interactive --resume " + handle)
		if i == 0 {
			if err := os.WriteFile(path, []byte(web+cli), 0600); err != nil {
				t.Fatal(err)
			}
			waitFor(t, th.events, "terminal turn", itemText("terminal reply"))
		}
		tc.input("/exit\r")
		if exit := tc.outputUntilExit(); exit.ExitCode != 0 {
			t.Fatalf("exit: %v", exit)
		}
	}

	if _, err := sessions.SendMessage(th.ctx, &nodev1.SendMessageRequest{Session: req.Session, Text: "back on web"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "web follow-up", turnEnded(req.Session))
	waitFor(t, th.events, "idle session", sessionIdle(req.Session))
	after, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: req.Session})
	if err != nil {
		t.Fatal(err)
	}
	assertTurnEnd(t, after)
	var users, answers []string
	for _, it := range after.Items {
		if u := it.GetUser(); u != nil {
			users = append(users, u.Text)
		}
		if text := it.GetText(); text != nil {
			answers = append(answers, text.Text)
		}
	}
	if len(users) != 3 || users[0] != "web prompt" || users[1] != "terminal prompt" || users[2] != "back on web" || len(answers) != 3 || answers[1] != "terminal reply" {
		t.Fatalf("unexpected history: users %q, answers %q", users, answers)
	}
	var resume struct {
		SessionID string `json:"sessionId"`
	}
	if !requestParams(t, log, "session/resume", &resume) || resume.SessionID != handle {
		t.Fatalf("ACP did not resume %q: %+v", handle, resume)
	}

	// Force a PTY launch error after the node reserves a history link.
	// Unix lets us replace the fixture while its ACP process is running.
	if runtime.GOOS != "windows" {
		if err := os.Rename(agy, agy+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agy, []byte("invalid executable"), 0700); err != nil {
			t.Fatal(err)
		}
		_, launchErr := terminals.CreateTerminal(th.ctx, req)
		if err := os.Rename(agy+".saved", agy); err != nil {
			t.Fatal(err)
		}
		if launchErr == nil || connect.CodeOf(launchErr) != connect.CodeUnknown {
			t.Fatalf("expected PTY exec failure, got %v", launchErr)
		}
	}

	// A stale reservation would keep reporting history even after the transcript disappeared.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fallback, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil || fallback.Terminal.NativeMode != "resume" {
		t.Fatalf("missing transcript: %v, %v", fallback, err)
	}
	tc := attachAgentTerminal(t, th, fallback.Terminal.Name)
	tc.outputUntil("fake agy interactive --resume " + handle)
	tc.input("/exit\r")
	if exit := tc.outputUntilExit(); exit.ExitCode != 0 {
		t.Fatalf("exit: %v", exit)
	}
}
