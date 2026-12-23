package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kheesu/tether/server/node/driver"
)

const historyHandle = "7f6c0228-23fd-476b-8414-9bc17bd5c4b8"

// A transcript as Claude Code 2.1 writes it: one record per content block,
// with request and attachment records between them.
var historyTranscript = strings.Join([]string{
	`{"type":"session-owner","sessionId":"x"}`,
	// A prompt Tether sent through stream-json.
	`{"type":"user","promptSource":"sdk","entrypoint":"sdk-cli","promptId":"p1","uuid":"u1","timestamp":"2026-12-23T03:15:20Z","message":{"role":"user","content":"web prompt"}}`,
	`{"type":"assistant","uuid":"a1","timestamp":"2026-12-23T03:15:22Z","message":{"id":"m1","content":[{"type":"text","text":"web reply"}],"stop_reason":"end_turn"}}`,
	// A prompt typed in the CLI that runs a tool first.
	`{"type":"user","promptSource":"typed","entrypoint":"cli","promptId":"p2","uuid":"u2","timestamp":"2026-12-23T03:16:00Z","message":{"role":"user","content":"terminal prompt"}}`,
	`{"type":"attachment","uuid":"x1","timestamp":"2026-12-23T03:16:00Z"}`,
	`{"type":"assistant","uuid":"a2","timestamp":"2026-12-23T03:16:01Z","message":{"id":"m2","content":[{"type":"text","text":"Let me look."}],"stop_reason":"tool_use"}}`,
	`{"type":"assistant","uuid":"a3","timestamp":"2026-12-23T03:16:01Z","message":{"id":"m2","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}],"stop_reason":"tool_use"}}`,
	`{"type":"user","uuid":"u3","timestamp":"2026-12-23T03:16:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	`{"type":"assistant","uuid":"a4","isSidechain":true,"timestamp":"2026-12-23T03:16:03Z","message":{"id":"s1","content":[{"type":"text","text":"subagent"}],"stop_reason":"end_turn"}}`,
	`{"type":"assistant","uuid":"a5","timestamp":"2026-12-23T03:16:04Z","message":{"id":"m3","content":[{"type":"thinking","thinking":""}],"stop_reason":"end_turn"}}`,
	`{"type":"assistant","uuid":"a6","timestamp":"2026-12-23T03:16:04Z","message":{"id":"m3","content":[{"type":"text","text":"terminal reply"}],"stop_reason":"end_turn"}}`,
	// Slash commands and meta records are not prompts.
	`{"type":"user","isMeta":true,"uuid":"u4","timestamp":"2026-12-23T03:17:00Z","message":{"role":"user","content":"Caveat: hidden"}}`,
	`{"type":"user","uuid":"u5","timestamp":"2026-12-23T03:17:00Z","message":{"role":"user","content":"<command-name>/model</command-name>"}}`,
	// An interrupted prompt with no answer is dropped.
	`{"type":"user","promptSource":"typed","promptId":"p3","uuid":"u6","timestamp":"2026-12-23T03:18:00Z","message":{"role":"user","content":[{"type":"text","text":"stopped"}]}}`,
	`{"type":"user","promptId":"p3","uuid":"u7","timestamp":"2026-12-23T03:18:02Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
	``,
}, "\n")

func writeTranscript(t *testing.T, data string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path := filepath.Join(dir, "projects", "-work-repo", historyHandle+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNativeHistory(t *testing.T) {
	path := writeTranscript(t, historyTranscript)
	d := New("")
	if p := d.NativePolicy("2.1.357"); p.Mode != driver.NativeHistory || !p.ReleaseIdle || p.StartServer {
		t.Fatalf("policy %+v", p)
	}
	for _, id := range []string{"", "../" + historyHandle, historyHandle + "/..", "01234567-89ab-cdef-0123-456789abcdef"} {
		if _, err := d.ReadNativeHistory(t.Context(), id); err == nil {
			t.Errorf("accepted unavailable session %q", id)
		}
	}
	got, err := d.ReadNativeHistory(t.Context(), historyHandle)
	if err != nil {
		t.Fatal(err)
	}
	if got.Busy || len(got.Turns) != 1 {
		t.Fatalf("snapshot %+v", got)
	}
	turn := got.Turns[0]
	if turn.ID != "claude:p2" || turn.UserText != "terminal prompt" || turn.AssistantText != "terminal reply" || turn.Failed ||
		!turn.StartedAt.Equal(time.Date(2026, 12, 23, 3, 16, 0, 0, time.UTC)) || !turn.EndedAt.Equal(time.Date(2026, 12, 23, 3, 16, 4, 0, time.UTC)) {
		t.Fatalf("turn %+v", turn)
	}
	info, err := d.NativeHistoryRevision(historyHandle)
	if err != nil || info.Size() != int64(len(historyTranscript)) {
		t.Fatalf("revision %v, %v", info, err)
	}

	// A prompt still being answered, then a record still being written.
	pending := historyTranscript + `{"type":"user","promptSource":"typed","promptId":"p4","uuid":"u8","timestamp":"2026-12-23T03:19:00Z","message":{"role":"user","content":"next"}}` + "\n"
	for _, data := range []string{pending, historyTranscript + `{"type":"assistant"`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := d.ReadNativeHistory(t.Context(), historyHandle)
		if err != nil || !got.Busy || len(got.Turns) != 1 {
			t.Fatalf("pending: %+v, %v", got, err)
		}
	}

	if err := os.WriteFile(path, []byte(`{"type":"session-owner"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReadNativeHistory(t.Context(), historyHandle); err == nil {
		t.Fatal("accepted a transcript without a conversation")
	}
}

// A symlinked transcript could point at another session.
func TestNativeHistoryRejectsLinks(t *testing.T) {
	path := writeTranscript(t, historyTranscript)
	other := filepath.Join(t.TempDir(), "other.jsonl")
	if err := os.Rename(path, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Skip(err)
	}
	if _, err := New("").ReadNativeHistory(t.Context(), historyHandle); err == nil {
		t.Fatal("followed a symlinked transcript")
	}
}
