package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kheesu/tether/server/node/driver"
)

// maxTranscriptBytes bounds one read of a Claude Code transcript. Transcripts
// keep tool output and request records, so they grow faster than the chat.
const maxTranscriptBytes = 128 << 20

var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// configDir is where Claude Code keeps its state, honouring CLAUDE_CONFIG_DIR.
func configDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// openTranscript opens projects/<project>/<handle>.jsonl. The project
// directory is derived from the working directory (and a worktree's), so
// look in each one and take the most recently written match.
func openTranscript(handle string) (*os.File, error) {
	if !sessionIDRe.MatchString(handle) {
		return nil, errors.New("invalid Claude Code session ID")
	}
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Join(dir, "projects"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := readDir(root)
	if err != nil {
		return nil, err
	}
	var best string
	var bestTime time.Time
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(e.Name(), handle+".jsonl")
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime = path, info.ModTime()
		}
	}
	if best == "" {
		return nil, os.ErrNotExist
	}
	return root.Open(best)
}

func readDir(root *os.Root) ([]os.DirEntry, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (*Driver) NativeHistoryRevision(handle string) (os.FileInfo, error) {
	f, err := openTranscript(handle)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// ReadNativeHistory reopens the transcript on each poll so that a rewritten
// or truncated file never depends on a cached offset.
func (*Driver) ReadNativeHistory(ctx context.Context, handle string) (driver.NativeSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return driver.NativeSnapshot{}, err
	}
	f, err := openTranscript(handle)
	if err != nil {
		return driver.NativeSnapshot{}, err
	}
	defer f.Close()
	return parseTranscript(ctx, io.LimitReader(f, maxTranscriptBytes+1))
}

// NativePolicy reconciles turns typed in the terminal from the transcript
// Claude Code writes. An enabled Remote Control bridge upgrades the link to
// live (session.prepareBridge).
func (*Driver) NativePolicy(string) driver.NativePolicy {
	return driver.NativePolicy{Mode: driver.NativeHistory, ReleaseIdle: true}
}

type transcriptRecord struct {
	Type         string    `json:"type"`
	UUID         string    `json:"uuid"`
	PromptID     string    `json:"promptId"`
	PromptSource string    `json:"promptSource"`
	Timestamp    time.Time `json:"timestamp"`
	IsSidechain  bool      `json:"isSidechain"`
	IsMeta       bool      `json:"isMeta"`
	APIError     bool      `json:"isApiErrorMessage"`
	Message      struct {
		ID         string          `json:"id"`
		Content    json.RawMessage `json:"content"`
		StopReason *string         `json:"stop_reason"`
	} `json:"message"`
}

type transcriptBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// parseTranscript returns the completed exchanges typed into an interactive
// CLI. Prompts Tether sent through stream-json (promptSource "sdk") are
// already in the timeline, so they only delimit turns.
func parseTranscript(ctx context.Context, r io.Reader) (driver.NativeSnapshot, error) {
	var snapshot driver.NativeSnapshot
	var (
		turn      driver.NativeTurn
		managed   bool
		done      bool
		answerMsg string
		records   int
		total     int
	)
	flush := func() {
		if !managed && done && turn.UserText != "" && turn.AssistantText != "" {
			snapshot.Turns = append(snapshot.Turns, turn)
		}
		turn, managed, done, answerMsg = driver.NativeTurn{}, false, false, ""
	}
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return driver.NativeSnapshot{}, err
		}
		line, err := br.ReadBytes('\n')
		total += len(line)
		if total > maxTranscriptBytes {
			return driver.NativeSnapshot{}, errors.New("Claude Code transcript exceeds size limit")
		}
		if err == io.EOF {
			if len(bytes.TrimSpace(line)) > 0 {
				// The CLI may still be appending this record.
				snapshot.Busy = true
			}
			break
		}
		if err != nil {
			return driver.NativeSnapshot{}, err
		}
		// Skip large request and attachment records without decoding them.
		if !bytes.Contains(line, []byte(`"user"`)) && !bytes.Contains(line, []byte(`"assistant"`)) {
			continue
		}
		var rec transcriptRecord
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain || rec.IsMeta {
			continue
		}
		switch rec.Type {
		case "user":
			records++
			text, isPrompt := userPrompt(rec.Message.Content)
			if !isPrompt {
				continue
			}
			if strings.HasPrefix(text, "[Request interrupted by user") {
				if turn.ID != "" && !done {
					turn.Failed, done = true, turn.AssistantText != ""
					if turn.EndedAt.IsZero() {
						turn.EndedAt = rec.Timestamp
					}
				}
				snapshot.Busy = false
				continue
			}
			flush()
			turn = driver.NativeTurn{ID: "claude:" + cmp.Or(rec.PromptID, rec.UUID), UserText: text, StartedAt: rec.Timestamp}
			managed = rec.PromptSource == "sdk"
			snapshot.Busy = true
		case "assistant":
			records++
			if turn.ID == "" {
				continue
			}
			var blocks []transcriptBlock
			_ = json.Unmarshal(rec.Message.Content, &blocks)
			var texts []string
			for _, b := range blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					texts = append(texts, strings.TrimSpace(b.Text))
				}
			}
			stop := ""
			if rec.Message.StopReason != nil {
				stop = *rec.Message.StopReason
			}
			if stop == "tool_use" {
				// Text before a tool call is commentary, not the answer.
				turn.AssistantText, answerMsg, done = "", "", false
				snapshot.Busy = true
				continue
			}
			if len(texts) > 0 {
				// One message is written as a record per content block.
				if rec.Message.ID != "" && rec.Message.ID == answerMsg {
					turn.AssistantText += "\n\n" + strings.Join(texts, "\n\n")
				} else {
					turn.AssistantText = strings.Join(texts, "\n\n")
				}
				answerMsg = rec.Message.ID
			}
			if stop != "" && !rec.Timestamp.Before(turn.StartedAt) {
				turn.EndedAt = rec.Timestamp
				turn.Failed = turn.Failed || rec.APIError
				done = turn.AssistantText != ""
				snapshot.Busy = !done
			}
		}
	}
	flush()
	if records == 0 {
		return driver.NativeSnapshot{}, errors.New("Claude Code transcript contains no conversation")
	}
	return snapshot, nil
}

// userPrompt extracts a prompt a person typed. Tool results, slash commands
// and shell escapes are part of a turn, not a prompt.
func userPrompt(raw json.RawMessage) (string, bool) {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		var blocks []transcriptBlock
		if json.Unmarshal(raw, &blocks) != nil {
			return "", false
		}
		var parts []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				return "", false
			case "text":
				parts = append(parts, b.Text)
			}
		}
		text = strings.Join(parts, "\n\n")
	}
	text = strings.TrimSpace(text)
	for _, p := range []string{"<command-", "<local-command-", "<bash-", "<task-notification"} {
		if strings.HasPrefix(text, p) {
			return "", false
		}
	}
	return text, text != ""
}
