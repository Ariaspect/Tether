package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

func TestLocalCodexImportFollowsNewNativeTurns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	mgr, workspace := openWave2Mgr(t, &steerFakeDriver{id: "codex", nativeSteer: true})
	const id = "native-codex"
	dir := filepath.Join(home, "sessions")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "rollout.jsonl")
	event := func(turn, typ, text string) string {
		return fmt.Sprintf("{\"timestamp\":\"2026-12-14T20:00:00Z\",\"type\":\"event_msg\",\"payload\":{\"type\":%q,\"turn_id\":%q,\"message\":%q}}\n", typ, turn, text)
	}
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(log, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	original := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"cwd\":%s}}\n", id, jsonQuote(workspace)) +
		event("original", "task_started", "") + event("original", "user_message", "prior user") +
		event("original", "agent_message", "prior reply") + event("original", "task_complete", "")
	write(original)
	data, _, err := mgr.ImportNative(t.Context(), &nodev1.ImportNativeSessionRequest{Workspace: "workspaces/w", Agent: "codex", NativeId: id})
	if err != nil {
		t.Fatal(err)
	}
	s, err := mgr.Get(data.Name)
	if err != nil {
		t.Fatal(err)
	}
	locked := func(work func()) {
		t.Helper()
		if err := s.do(t.Context(), func() error { work(); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	locked(func() {
		// Simulate an import created before Tether recorded the rollout path.
		s.data.LocalCodexRollout = ""
		s.sleep()
		if err := s.wake(); err != nil || s.data.LocalCodexRollout != filepath.ToSlash(log) {
			t.Errorf("legacy import recovered rollout %q, error %v", s.data.LocalCodexRollout, err)
		}
		s.turn = "tether-turn"
		s.upsert(userSaid("tether-user", "sent from Tether"))
		s.noteNativeCodexTurn("owned")
		s.upsert(agentSaid("tether-reply", "already recorded reply"))
	})
	part := original + event("owned", "task_started", "") + event("owned", "user_message", "sent from Tether") +
		event("owned", "agent_message", "already recorded reply") + event("owned", "task_complete", "") +
		event("external", "task_started", "") + event("external", "user_message", "sent from Desktop")
	write(part)
	locked(s.pollCodexRollout)
	view, err := s.View(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 6 || view.Items[5].GetUser().GetText() != "sent from Desktop" {
		t.Fatalf("expected one external user message and no synthetic end or duplicate: %v", view.Items)
	}
	write(part + event("external", "agent_message", "Desktop reply") + event("external", "task_complete", ""))
	locked(s.pollCodexRollout)
	locked(s.pollCodexRollout)
	view, err = s.View(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 8 || view.Items[6].GetText().GetText() != "Desktop reply" || view.Items[7].GetTurnEnd() == nil {
		t.Fatalf("expected the reply and turn end to sync once: %v", view.Items)
	}
}
