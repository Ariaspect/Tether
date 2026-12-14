package cloud

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

func (c *client) history(ctx context.Context, id string, seen map[string]bool) (driver.CloudHistory, []string, error) {
	var turns []message
	err := collectPages(func(cursor string) (message, error) {
		data := appendText(nil, 1, id)
		data = appendNumber(data, 3, 50)
		data = appendNumber(data, 4, 2) // newest turns first
		if cursor != "" {
			data = appendText(data, 2, cursor)
		}
		return c.call(ctx, "ListTurns", data)
	}, func(turn message) (bool, error) {
		if seen[turn.text(4)] {
			return true, nil
		}
		turns = append(turns, turn)
		return false, nil
	})
	if err != nil {
		return driver.CloudHistory{}, nil, err
	}
	var history driver.CloudHistory
	var finished []string
	slices.Reverse(turns)
	for _, turn := range turns {
		turnID, status := turn.text(4), turn.number(8)
		if turnID == "" {
			return history, nil, fmt.Errorf("Codex Cloud returned a turn without an ID")
		}
		started := time.Unix(turn.number(7), 0)
		items, err := c.turnItems(ctx, id, turnID, started)
		if err != nil {
			return history, nil, err
		}
		history.Items = append(history.Items, items...)
		if status == 4 {
			history.ActiveTurn, history.StartedAt = turnID, started
			continue
		}
		finished = append(finished, turnID)
		end := &nodev1.TurnEnd{Outcome: nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED}
		switch status {
		case 1:
		case 2:
			end.Outcome = nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED
		default:
			end.Outcome = nodev1.TurnOutcome_TURN_OUTCOME_FAILED
			failure, err := turn.child(3)
			if err != nil {
				return history, nil, err
			}
			if text := failure.text(3); text != "" {
				history.Items = append(history.Items, &nodev1.Item{Id: "cloud-error-" + turnID, Turn: turnID, CreateTime: timestamppb.New(started), Body: &nodev1.Item_Notice{Notice: &nodev1.Notice{Level: nodev1.NoticeLevel_NOTICE_LEVEL_ERROR, Text: text}}})
			}
		}
		if ms := turn.number(2); ms > 0 {
			end.Duration = durationpb.New(time.Duration(ms) * time.Millisecond)
		}
		finishedAt := started
		if seconds := turn.number(1); seconds != 0 {
			finishedAt = time.Unix(seconds, 0)
		}
		history.Items = append(history.Items, &nodev1.Item{Id: "end-" + turnID, Turn: turnID, CreateTime: timestamppb.New(finishedAt), Body: &nodev1.Item_TurnEnd{TurnEnd: end}})
	}
	return history, finished, nil
}

func (c *client) turnItems(ctx context.Context, id, turnID string, started time.Time) ([]*nodev1.Item, error) {
	var items []*nodev1.Item
	err := collectPages(func(cursor string) (message, error) {
		data := appendText(nil, 1, id)
		data = appendText(data, 2, turnID)
		data = appendNumber(data, 4, 100)
		data = appendNumber(data, 5, 1) // oldest items first
		if cursor != "" {
			data = appendText(data, 3, cursor)
		}
		return c.call(ctx, "ListItems", data)
	}, func(row message) (bool, error) {
		if row.text(1) != turnID {
			return false, fmt.Errorf("Codex Cloud returned history for a different turn")
		}
		item, err := row.child(2)
		if err != nil {
			return false, err
		}
		when := started
		if ms := row.number(3); ms != 0 {
			when = time.UnixMilli(ms)
		}
		entry, err := timelineItem(turnID, when, item, row.number(4) == 0)
		if entry != nil {
			items = append(items, entry)
		}
		return false, err
	})
	return items, err
}

func timelineItem(turn string, when time.Time, wire message, streaming bool) (*nodev1.Item, error) {
	item := &nodev1.Item{Turn: turn, CreateTime: timestamppb.New(when)}
	for _, tag := range []protowire.Number{1, 3, 6, 7, 8} {
		if wire.last(tag).bytes == nil {
			continue
		}
		body, err := wire.child(tag)
		if err != nil {
			return nil, err
		}
		var id string
		switch tag {
		case 1: // user message
			id = body.text(3)
			text, err := userText(body)
			if err != nil {
				return nil, err
			}
			item.Body = &nodev1.Item_User{User: &nodev1.UserMessage{Text: text}}
		case 3: // assistant message
			id = body.text(2)
			item.Body = &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: body.text(6), Streaming: streaming}}
		case 6: // reasoning
			id = body.text(2)
			lines, err := body.child(3)
			if err != nil {
				return nil, err
			}
			if len(lines[1]) == 0 {
				lines, err = body.child(1)
				if err != nil {
					return nil, err
				}
			}
			var text []string
			for _, line := range lines[1] {
				text = append(text, string(line.bytes))
			}
			item.Body = &nodev1.Item_Reasoning{Reasoning: &nodev1.Reasoning{Text: strings.Join(text, "\n\n"), Streaming: streaming}}
		case 7: // command execution
			id = body.text(7)
			shell := &nodev1.ShellDetail{Command: body.text(2), Cwd: body.text(4)}
			if len(body[6]) != 0 {
				code := int32(body.number(6))
				shell.ExitCode = &code
			}
			item.Body = &nodev1.Item_Tool{Tool: &nodev1.ToolCall{Name: "commandExecution", Kind: nodev1.ToolKind_TOOL_KIND_SHELL, Title: shell.Command, Output: body.text(1), Status: toolStatus(body.number(12)), Detail: &nodev1.ToolCall_Shell{Shell: shell}}}
		case 8: // file changes
			id = body.text(2)
			files, err := fileChanges(body)
			if err != nil {
				return nil, err
			}
			item.Body = &nodev1.Item_Tool{Tool: &nodev1.ToolCall{Name: "fileChange", Kind: nodev1.ToolKind_TOOL_KIND_EDIT, Status: toolStatus(body.number(3)), Detail: &nodev1.ToolCall_FileChanges{FileChanges: files}}}
		}
		if id == "" {
			return nil, fmt.Errorf("Codex Cloud returned a history item without an ID")
		}
		item.Id = "cloud-" + turn + "/" + id
		return item, nil
	}
	return nil, nil
}

func userText(body message) (string, error) {
	content, err := body.child(2)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, block := range content[1] {
		input, err := decode(block.bytes)
		if err != nil {
			return "", err
		}
		if len(input[2]) != 0 || len(input[3]) != 0 {
			parts = append(parts, l10n.T("[Image attached in Codex Cloud]"))
			continue
		}
		text, err := input.child(1)
		if err != nil {
			return "", err
		}
		if text.text(1) != "" {
			parts = append(parts, text.text(1))
		}
	}
	return strings.Join(parts, "\n"), nil
}

func fileChanges(body message) (*nodev1.FileChangesDetail, error) {
	list, err := body.child(1)
	if err != nil {
		return nil, err
	}
	files := &nodev1.FileChangesDetail{}
	for _, raw := range list[1] {
		change, err := decode(raw.bytes)
		if err != nil {
			return nil, err
		}
		kind, err := change.child(2)
		if err != nil {
			return nil, err
		}
		file := &nodev1.FileChange{Path: change.text(3), UnifiedDiff: change.text(1)}
		switch {
		case len(kind[1]) != 0:
			file.Kind = nodev1.FileChangeKind_FILE_CHANGE_KIND_ADD
		case len(kind[2]) != 0:
			file.Kind = nodev1.FileChangeKind_FILE_CHANGE_KIND_DELETE
		case len(kind[3]) != 0:
			file.Kind = nodev1.FileChangeKind_FILE_CHANGE_KIND_UPDATE
		}
		files.Changes = append(files.Changes, file)
	}
	return files, nil
}

func toolStatus(status int64) nodev1.ToolStatus {
	if status >= 1 && status <= 4 {
		return nodev1.ToolStatus(status)
	}
	return nodev1.ToolStatus_TOOL_STATUS_UNSPECIFIED
}
