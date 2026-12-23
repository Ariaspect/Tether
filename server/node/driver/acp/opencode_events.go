package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

type openCodeEvent struct {
	Type string
	Data struct {
		SessionID, InboxID, AssistantMessageID, ID, RequestID string
		Item                                                  struct {
			Type    string
			Payload struct {
				Text  string
				Files []struct{ Name string }
			}
		}
		Ordinal                                          int
		Delta, Text, Name, Action, Message, Reply, Agent string
		Model                                            struct{ ProviderID, ID, Variant string }
		Resources                                        []string
		Source                                           struct{ ID string }
		Input                                            json.RawMessage
		Content                                          []struct{ Type, Text string }
		Error                                            struct{ Message string }
		Cost                                             float64
		Tokens                                           struct {
			Input, Output int64
			Cache         struct{ Read, Write int64 }
		}
	}
}

func (c *openCodeConn) event(e *openCodeEvent) {
	d := &e.Data
	r := c.render
	switch e.Type {
	case "session.inbox.enqueued":
		if d.Item.Type == "user" && !strings.HasPrefix(d.InboxID, c.prefix) {
			text := d.Item.Payload.Text
			for _, f := range d.Item.Payload.Files {
				text = strings.TrimSpace(text + "\n" + f.Name)
			}
			c.inbox[d.InboxID] = text
		}
	case "session.inbox.cancelled":
		delete(c.inbox, d.InboxID)
	case "session.inbox.delivered":
		if text, ok := c.inbox[d.InboxID]; ok {
			delete(c.inbox, d.InboxID)
			r.emit(driver.ExternalUserMessage{ID: d.InboxID, Text: text})
		}
	case "session.execution.started":
		c.running = true
		c.usage = driver.Usage{}
		r.emit(driver.NativeTurnStarted{})
	case "session.text.delta", "session.reasoning.delta":
		kind := "message"
		if e.Type == "session.reasoning.delta" {
			kind = "thought"
		}
		r.appendStream(kind, fmt.Sprintf("%s-%d", d.AssistantMessageID, d.Ordinal), d.Delta)
	case "session.text.ended", "session.reasoning.ended":
		// The final event contains the authoritative text, including parts
		// that did not produce any incremental deltas.
		kind := "message"
		if e.Type == "session.reasoning.ended" {
			kind = "thought"
		}
		id := fmt.Sprintf("%s-%d", d.AssistantMessageID, d.Ordinal)
		if d.Text != "" {
			if r.stream == nil || r.stream.messageID != id || r.stream.kind != kind {
				r.appendStream(kind, id, d.Text)
			} else if r.stream.text.String() != d.Text {
				r.stream.text.Reset()
				r.stream.text.WriteString(d.Text)
			}
		}
		r.endStream()
	case "session.step.ended", "session.step.failed":
		c.usage.InputTokens += d.Tokens.Input
		c.usage.OutputTokens += d.Tokens.Output
		c.usage.CacheReadTokens += d.Tokens.Cache.Read
		c.usage.CacheWriteTokens += d.Tokens.Cache.Write
		c.usage.CostUSD += d.Cost
	case "session.execution.succeeded", "session.execution.interrupted", "session.execution.failed":
		if !c.running {
			return
		}
		c.running = false
		r.endStream()
		var err error
		if e.Type == "session.execution.failed" {
			err = errors.New(firstNonEmpty(d.Error.Message, l10n.T("OpenCode turn failed")))
		}
		clear(c.permissions)
		r.emit(driver.TurnEnded{Usage: c.usage, Err: err})
	case "session.agent.selected":
		r.emit(driver.Selection{Mode: d.Agent})
	case "session.model.selected":
		r.emit(driver.Selection{Model: d.Model.ProviderID + "/" + d.Model.ID, Options: map[string]string{"effort": firstNonEmpty(d.Model.Variant, "default")}})
	case "session.tool.input.started", "session.tool.called", "session.tool.success", "session.tool.failed":
		r.endStream()
		u := toolCallUpdate{ToolCallID: d.ID, RawInput: d.Input}
		if d.Name != "" {
			kind := d.Name
			if kind == "bash" {
				kind = "execute"
			}
			u.Name, u.Title, u.Kind = &d.Name, &d.Name, &kind
		}
		// updateTool also publishes the subagent's state and summary. Supply
		// both before dispatch so completed tasks cannot stay running.
		if e.Type == "session.tool.success" || e.Type == "session.tool.failed" {
			status := "completed"
			var content []toolContent
			addText := func(text string) {
				content = append(content, toolContent{Type: "content", Content: &textBlock{Type: "text", Text: text}})
			}
			for _, part := range d.Content {
				if part.Type == "text" {
					addText(part.Text)
				}
			}
			if e.Type == "session.tool.failed" {
				status = "failed"
				addText(d.Error.Message)
			}
			u.Status, u.Content = &status, &content
		}
		r.updateTool(&u)
		r.emitItem(r.tools[d.ID])
	case "permission.asked":
		p := &nodev1.Prompt{Kind: nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL, State: nodev1.PromptState_PROMPT_STATE_PENDING, ToolItem: d.Source.ID,
			Title: firstNonEmpty(d.Message, d.Action), Body: strings.Join(d.Resources, "\n")}
		for _, o := range []permissionOption{{OptionID: "once", Kind: "allow_once"}, {OptionID: "always", Kind: "allow_always"}, {OptionID: "reject", Kind: "reject_once"}} {
			kind := optionKind(o.Kind)
			p.Options = append(p.Options, &nodev1.PromptOption{Id: o.OptionID, Kind: kind, Label: optionLabel(o, kind)})
		}
		it := &nodev1.Item{Id: "oc-permission-" + d.ID, Body: &nodev1.Item_Prompt{Prompt: p}}
		c.permissions[d.ID] = it
		r.emitItem(it)
	case "permission.replied":
		if it := c.permissions[d.RequestID]; it != nil {
			delete(c.permissions, d.RequestID)
			it.GetPrompt().State = nodev1.PromptState_PROMPT_STATE_ANSWERED
			it.GetPrompt().AnswerOption = d.Reply
			r.emitItem(it)
		}
	}
}
