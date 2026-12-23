package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/driver"
)

// Both polling and reads must stay inside the selected conversation.
func openAgyHistory(handle string) (*os.File, error) {
	if !isValidUUID(handle) {
		return nil, errors.New("invalid agy session ID")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Reject links even to sibling sessions inside the same home directory.
	var path string
	for _, part := range []string{".gemini", "antigravity-cli", "brain", handle, ".system_generated", "logs"} {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("unsafe agy transcript path")
		}
	}
	path = filepath.Join(path, "transcript.jsonl")
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("unsafe agy transcript file")
	}
	return root.Open(path)
}

func (*antigravityDriver) NativeHistoryRevision(handle string) (os.FileInfo, error) {
	f, err := openAgyHistory(handle)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// ReadNativeHistory reopens the selected transcript on each poll so replacements
// and truncations do not depend on a cached file offset.
func (*antigravityDriver) ReadNativeHistory(ctx context.Context, handle string) (driver.NativeSnapshot, error) {
	var empty driver.NativeSnapshot
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	f, err := openAgyHistory(handle)
	if err != nil {
		return empty, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, agyMaxTranscriptBytes+1))
	if err != nil {
		return empty, err
	}
	if len(data) > agyMaxTranscriptBytes {
		return empty, errors.New("agy transcript exceeds size limit")
	}
	return parseAgyHistory(ctx, handle, data)
}

type agyHistoryStep struct {
	Index   *int              `json:"step_index"`
	Type    string            `json:"type"`
	Status  string            `json:"status"`
	Created time.Time         `json:"created_at"`
	Content string            `json:"content"`
	Tools   []json.RawMessage `json:"tool_calls"`
}

func parseAgyHistory(ctx context.Context, handle string, data []byte) (driver.NativeSnapshot, error) {
	var snapshot driver.NativeSnapshot
	var turn driver.NativeTurn
	flush := func() {
		if turn.UserText != "" && turn.AssistantText != "" {
			snapshot.Turns = append(snapshot.Turns, turn)
		}
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return driver.NativeSnapshot{}, err
		}
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if !complete {
			// A writer may still be appending this record.
			snapshot.Busy = true
			break
		}
		data = rest
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var step agyHistoryStep
		if json.Unmarshal(line, &step) != nil || step.Index == nil || *step.Index < 0 || step.Type == "" || step.Status == "" {
			return driver.NativeSnapshot{}, errors.New("invalid agy transcript record")
		}
		switch step.Type {
		case "USER_INPUT":
			flush()
			turn = driver.NativeTurn{}
			snapshot.Busy = step.Status != "ERROR"
			if step.Status != "DONE" || step.Created.IsZero() {
				continue
			}
			request, ok := strings.CutPrefix(strings.TrimSpace(step.Content), "<USER_REQUEST>")
			if !ok {
				continue
			}
			request, _, ok = strings.Cut(request, "</USER_REQUEST>")
			if !ok {
				continue
			}
			turn = driver.NativeTurn{
				ID:       fmt.Sprintf("agy:%s:%d:%s", handle, *step.Index, step.Created.UTC().Format(time.RFC3339Nano)),
				UserText: strings.TrimSpace(request), StartedAt: step.Created,
			}
		case "PLANNER_RESPONSE":
			// A planner step requesting tools is intermediate, even when DONE.
			turn.AssistantText = ""
			snapshot.Busy = step.Status != "ERROR" && (step.Status != "DONE" || len(step.Tools) > 0)
			if snapshot.Busy || len(step.Tools) > 0 || step.Created.Before(turn.StartedAt) {
				continue
			}
			turn.AssistantText = strings.TrimSpace(step.Content)
			turn.EndedAt = step.Created
			turn.Failed = step.Status == "ERROR"
		}
	}
	flush()
	// A valid pending prompt also demonstrates that the format is supported.
	if len(snapshot.Turns) == 0 && !(snapshot.Busy && turn.UserText != "") {
		return driver.NativeSnapshot{}, errors.New("agy transcript contains no readable exchange or pending request")
	}
	return snapshot, nil
}

func (*antigravityDriver) NativePolicy(v string) driver.NativePolicy {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	mode := driver.NativeResume
	if strings.HasPrefix(v, "1.") && version.IsRelease(v) && version.Compare(v, "1.6.1") >= 0 {
		mode = driver.NativeHistory
	}
	return driver.NativePolicy{Mode: mode, ReleaseIdle: true}
}
