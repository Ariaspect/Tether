package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kheesu/tether/server/node/driver"
)

const (
	historyUUID   = "01234567-89ab-cdef-0123-456789abcdef"
	historyInput  = `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-23T03:14:01Z","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>\n<ADDITIONAL_METADATA>hidden"}` + "\n"
	historySystem = `{"step_index":1,"type":"SYSTEM_MESSAGE","status":"DONE","content":"hidden"}` + "\n"
	historyAnswer = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-23T03:14:03Z","content":"hello","thinking":"hidden"}` + "\n"
)

func TestAgyNativePolicy(t *testing.T) {
	d := &antigravityDriver{}
	for v, want := range map[string]driver.NativeMode{"1.6.1": driver.NativeHistory, "v1.10.0": driver.NativeHistory, "1.6.0": driver.NativeResume, "": driver.NativeResume, "1.6.1-dev": driver.NativeResume, "2.0.0": driver.NativeResume} {
		if p := d.NativePolicy(v); p.Mode != want || !p.ReleaseIdle || p.StartServer {
			t.Errorf("%s: %+v", v, p)
		}
	}
}

func TestAgyHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := resolveAgyTranscriptPath(filepath.Join(home, ".gemini", "antigravity-cli"), historyUUID, "")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	d := &antigravityDriver{}
	read := func() driver.NativeSnapshot {
		t.Helper()
		got, err := d.ReadNativeHistory(t.Context(), historyUUID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, id := range []string{"", "../" + historyUUID, historyUUID + "/..", historyUUID} {
		if _, err := d.ReadNativeHistory(t.Context(), id); err == nil {
			t.Errorf("accepted unavailable session %q", id)
		}
	}
	start := time.Date(2026, 12, 23, 3, 14, 1, 0, time.UTC)
	want := driver.NativeSnapshot{Turns: []driver.NativeTurn{{ID: "agy:" + historyUUID + ":0:2026-12-23T03:14:01Z", UserText: "hi", AssistantText: "hello", StartedAt: start, EndedAt: start.Add(2 * time.Second)}}}
	complete := historyInput + historySystem + historyAnswer
	write(complete)
	for range 2 {
		if got := read(); !reflect.DeepEqual(got, want) {
			t.Fatalf("unexpected exchange %+v", got)
		}
	}
	write(complete + strings.Replace(historyInput, "index\":0", "index\":3", 1))
	want.Busy = true
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending input %+v", got)
	}
	revision := func() os.FileInfo {
		t.Helper()
		var revisions driver.NativeHistoryRevisions = d
		info, err := revisions.NativeHistoryRevision(historyUUID)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	// Keep the size and timestamp identical to exercise file identity.
	write(complete)
	fixed := time.Unix(1760000000, 0)
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	previous := revision()
	if !os.SameFile(previous, revision()) {
		t.Fatal("unchanged file has unstable identity")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	write(strings.Replace(complete, "14:01", "14:02", 1))
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	current := revision()
	if previous.Size() != current.Size() || !previous.ModTime().Equal(current.ModTime()) || os.SameFile(previous, current) {
		t.Fatal("expected new identity with unchanged size and timestamp")
	}
	if got := read(); len(got.Turns) != 1 || got.Turns[0].ID == want.Turns[0].ID {
		t.Fatalf("rotation %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ReadNativeHistory(ctx, historyUUID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	write(strings.Repeat(" ", agyMaxTranscriptBytes+1))
	if _, err := d.ReadNativeHistory(t.Context(), historyUUID); err == nil {
		t.Fatal("accepted oversized transcript")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".old", path); err == nil {
		if _, err := d.ReadNativeHistory(t.Context(), historyUUID); err == nil {
			t.Fatal("accepted linked transcript")
		}
		if _, err := d.NativeHistoryRevision(historyUUID); err == nil {
			t.Fatal("accepted linked revision")
		}
	}
}

func TestAgyHistoryRecords(t *testing.T) {
	tool := strings.Replace(historyAnswer, `"thinking"`, `"tool_calls":[{"name":"hidden"}],"thinking"`, 1)
	for name, tc := range map[string]struct {
		data          string
		busy, invalid bool
	}{
		"empty":              {"", false, true},
		"partial first line": {historyInput[:20], false, true},
		"only system":        {historySystem, false, true},
		"unsupported":        {historyInput + strings.Replace(historyAnswer, "hello", "", 1), false, true},
		"input":              {historyInput, true, false},
		"partial":            {historyInput + historyAnswer[:30], true, false},
		"no newline":         {historyInput + strings.TrimSpace(historyAnswer), true, false},
		"pending":            {historyInput + strings.Replace(historyAnswer, "DONE", "RUNNING", 1), true, false},
		"tool":               {historyInput + tool, true, false},
		"orphan":             {historyAnswer, false, true},
		"hidden":             {strings.Replace(historyInput, "</USER_REQUEST>", "", 1) + historyAnswer, false, true},
		"bad record":         {historyInput + "{bad}\n" + historyAnswer, false, true},
		"missing index":      {historyInput + strings.Replace(historyAnswer, `"step_index":2,`, "", 1), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseAgyHistory(t.Context(), historyUUID, []byte(tc.data))
			if (err != nil) != tc.invalid || got.Busy != tc.busy || len(got.Turns) != 0 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	got, err := parseAgyHistory(t.Context(), historyUUID, []byte(historyInput+tool+strings.Replace(historyAnswer, "DONE", "ERROR", 1)))
	if err != nil || got.Busy || len(got.Turns) != 1 || !got.Turns[0].Failed {
		t.Fatalf("%+v %v", got, err)
	}
}

// Switching writers can reuse step indexes in the same transcript.
func TestAgyHistoryStepReset(t *testing.T) {
	step := func(record string, index, second int) string {
		record = regexp.MustCompile(`"step_index":[0-9]+`).ReplaceAllString(record, fmt.Sprintf(`"step_index":%d`, index))
		return strings.NewReplacer("14:01Z", fmt.Sprintf("14:%02dZ", second), "14:03Z", fmt.Sprintf("14:%02dZ", second)).Replace(record)
	}
	data := historyInput + step(historyAnswer, 1, 2) + step(historyInput, 2, 3) + step(historySystem, 3, 4) + step(historyAnswer, 4, 5) + step(historyInput, 2, 6) + step(historyAnswer, 3, 7)
	got, err := parseAgyHistory(t.Context(), historyUUID, []byte(data))
	if err != nil || len(got.Turns) != 3 || got.Busy || got.Turns[1].ID == got.Turns[2].ID {
		t.Fatalf("reused step indexes: %+v %v", got, err)
	}
}
