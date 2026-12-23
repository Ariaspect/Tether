package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver/elicitation"
	"github.com/kheesu/tether/server/node/driver/rpc"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Request handles Codex asking the client: approvals, questions and MCP
// form elicitations become prompts.
func (c *conn) Request(id json.RawMessage, method string, params json.RawMessage) error {
	if c.shared != nil {
		return c.sharedMessage(sharedCodexMessage{requestID: id, method: method, params: params})
	}
	return c.request(id, method, params)
}

func (c *conn) request(id json.RawMessage, method string, params json.RawMessage) error {
	c.dispatchMu.Lock()
	defer c.dispatchMu.Unlock()
	var prompt *nodev1.Prompt
	reply := decide
	switch method {
	case "item/commandExecution/requestApproval":
		var p commandApprovalParams
		if err := json.Unmarshal(params, &p); err != nil {
			return c.peer.ReplyError(id, -32602, err.Error())
		}
		title := l10n.T("Allow running this command?")
		detail := ""
		if p.Command != "" {
			detail = fmt.Sprintf("```sh\n%s\n```", p.Command)
		} else if p.NetworkApprovalContext != nil {
			title = l10n.T("Allow network access?")
			detail = fmt.Sprintf(l10n.T("Access `%s` (%s)"), p.NetworkApprovalContext.Host, cmpOr(p.NetworkApprovalContext.Protocol, "network"))
		}
		decisions := p.AvailableDecisions
		if decisions == nil && (len(p.ProposedExecpolicyAmendment) > 0 || len(p.ProposedNetworkPolicyAmendments) > 0) {
			decisions = append([]json.RawMessage{}, defaultDecisions[:2]...)
			if len(p.ProposedExecpolicyAmendment) > 0 {
				if raw, err := json.Marshal(map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": p.ProposedExecpolicyAmendment}}); err == nil {
					decisions = append(decisions, raw)
				}
			}
			for _, na := range p.ProposedNetworkPolicyAmendments {
				if raw, err := json.Marshal(map[string]any{"applyNetworkPolicyAmendment": map[string]any{"network_policy_amendment": na}}); err == nil {
					decisions = append(decisions, raw)
				}
			}
			decisions = append(decisions, json.RawMessage(`"decline"`), json.RawMessage(`"cancel"`))
		}
		prompt = approvalPrompt(title, p.ItemID, joinParagraphs(p.Reason, detail), decisions)
	case "item/fileChange/requestApproval":
		var p fileChangeApprovalParams
		if err := json.Unmarshal(params, &p); err != nil {
			return c.peer.ReplyError(id, -32602, err.Error())
		}
		grant := ""
		if p.GrantRoot != "" {
			grant = l10n.T("Directory access: `") + p.GrantRoot + "`"
		}
		prompt = approvalPrompt(l10n.T("Allow these file changes?"), p.ItemID, joinParagraphs(p.Reason, grant, c.changedPaths(p.ItemID)), nil)
	case "item/permissions/requestApproval":
		var p permissionsApprovalParams
		if err := json.Unmarshal(params, &p); err != nil {
			return c.peer.ReplyError(id, -32602, err.Error())
		}
		detail := ""
		if len(p.Permissions) > 0 && string(p.Permissions) != "null" {
			var pretty bytes.Buffer
			if json.Indent(&pretty, p.Permissions, "", "  ") == nil {
				detail = "```json\n" + pretty.String() + "\n```"
			}
		}
		prompt = approvalPrompt(l10n.T("Grant these permissions?"), p.ItemID, joinParagraphs(p.Reason, detail), defaultDecisions)
		granted := p.Permissions
		reply = func(_ *nodev1.Prompt, option string) (any, error) {
			switch option {
			case "accept":
				return map[string]any{"permissions": granted, "scope": "turn"}, nil
			case "acceptForSession":
				return map[string]any{"permissions": granted, "scope": "session"}, nil
			default:
				return map[string]any{"permissions": map[string]any{}}, nil
			}
		}
	case "item/tool/requestUserInput":
		var p userInputParams
		if err := json.Unmarshal(params, &p); err != nil {
			return c.peer.ReplyError(id, -32602, err.Error())
		}
		var questionIDs []string
		prompt, questionIDs = questionPrompt(&p)
		reply = answerWith(questionIDs)
	case "mcpServer/elicitation/request":
		if form, err := elicitation.Parse(params, l10n.T("Codex has a question")); err == nil {
			prompt = form.Prompt
			reply = func(p *nodev1.Prompt, option string) (any, error) {
				return form.Reply(p, option)
			}
		} else if approval := parseMcpApproval(params); approval != nil {
			prompt = approval
			reply = func(_ *nodev1.Prompt, option string) (any, error) {
				switch option {
				case "accept":
					return elicitation.Result{Action: "accept"}, nil
				case "acceptForSession":
					return elicitation.Result{Action: "accept", Meta: map[string]any{"persist": "session"}}, nil
				default:
					return elicitation.Result{Action: "decline"}, nil
				}
			}
		} else {
			// Unsupported (e.g. URL elicitation): cancel instead of decline so
			// connector/browser plugins do not persist a thread-wide site denial.
			return c.peer.Reply(id, elicitation.Cancel())
		}
	default:
		return c.peer.ReplyError(id, rpc.MethodNotFound, "Tether does not handle "+method)
	}
	it := &nodev1.Item{Id: c.promptID(id), Body: &nodev1.Item_Prompt{Prompt: prompt}}
	c.items[it.Id] = it
	c.mu.Lock()
	c.pending[it.Id] = pending{request: id, toolItem: prompt.ToolItem, reply: reply}
	c.mu.Unlock()
	c.emitItem(it)
	return nil
}

func (c *conn) promptID(requestID json.RawMessage) string {
	return "approval-" + c.connID + "-" + rpc.Key(requestID)
}

// resolved cancels a prompt Codex settled without us, e.g. at turn end.
func (c *conn) resolved(requestID json.RawMessage) {
	id := c.promptID(requestID)
	c.mu.Lock()
	_, waiting := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !waiting {
		return
	}
	it := c.items[id]
	it.GetPrompt().State = nodev1.PromptState_PROMPT_STATE_CANCELED
	c.emitItem(it)
}

// settlePendingForTool retires any still-pending approval bound to toolItem
// once Codex reports item/completed, in case serverRequest/resolved was not sent.
func (c *conn) settlePendingForTool(toolItem string, succeeded bool) {
	if toolItem == "" {
		return
	}
	var ids []string
	c.mu.Lock()
	for id, req := range c.pending {
		if req.toolItem == toolItem {
			delete(c.pending, id)
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	for _, id := range ids {
		it, ok := c.items[id]
		if !ok {
			continue
		}
		p := it.GetPrompt()
		if p == nil {
			continue
		}
		if succeeded && p.Kind == nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL {
			p.State = nodev1.PromptState_PROMPT_STATE_ANSWERED
			for _, o := range p.Options {
				if o.Kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE {
					p.AnswerOption = o.Id
					break
				}
			}
		} else {
			p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
		}
		c.emitItem(it)
	}
}

func (c *conn) changedPaths(itemID string) string {
	it, ok := c.items[itemID]
	if !ok {
		return ""
	}
	var paths []string
	for _, ch := range it.GetTool().GetFileChanges().GetChanges() {
		paths = append(paths, "- `"+ch.Path+"`")
	}
	return strings.Join(paths, "\n")
}

// decisionOptions are the plain decisions of an approval. Codex offers
// accept, acceptForSession and decline when it does not list its own.
var decisionOptions = map[string]*nodev1.PromptOption{
	"accept":           {Id: "accept", Label: l10n.T("Allow once"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE},
	"acceptForSession": {Id: "acceptForSession", Label: l10n.T("Always allow in this session"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS},
	"decline":          {Id: "decline", Label: l10n.T("Deny"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
	"cancel":           {Id: "cancel", Label: l10n.T("Deny and stop"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
}

var defaultDecisions = []json.RawMessage{
	json.RawMessage(`"accept"`), json.RawMessage(`"acceptForSession"`), json.RawMessage(`"decline"`),
}

func approvalPrompt(title, toolItem, body string, decisions []json.RawMessage) *nodev1.Prompt {
	if decisions == nil {
		decisions = defaultDecisions
	}
	prompt := &nodev1.Prompt{
		Kind:     nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL,
		State:    nodev1.PromptState_PROMPT_STATE_PENDING,
		Title:    title,
		Body:     body,
		ToolItem: toolItem,
	}
	for _, d := range decisions {
		prompt.Options = append(prompt.Options, decisionOption(d))
	}
	return prompt
}

// decisionOption renders one of availableDecisions. An amendment, which is
// an object, keeps its JSON as the option id.
func decisionOption(raw json.RawMessage) *nodev1.PromptOption {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		if o, ok := decisionOptions[name]; ok {
			return proto.Clone(o).(*nodev1.PromptOption)
		}
		return &nodev1.PromptOption{Id: name, Label: name, Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_CHOICE}
	}
	var compact bytes.Buffer
	json.Compact(&compact, raw)
	o := &nodev1.PromptOption{Id: compact.String(), Label: l10n.T("Always allow commands like this"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS}
	var execPolicy struct {
		Amendment *struct {
			Prefix []string `json:"execpolicy_amendment"`
		} `json:"acceptWithExecpolicyAmendment"`
	}
	if json.Unmarshal(raw, &execPolicy) == nil && execPolicy.Amendment != nil && len(execPolicy.Amendment.Prefix) > 0 {
		prefix := strings.Join(execPolicy.Amendment.Prefix, " ")
		if r := []rune(prefix); len(r) > 36 {
			prefix = string(r[:35]) + "…"
		}
		o.Label = l10n.T("Always allow similar commands (") + prefix + l10n.T(" …)")
	}
	var network struct {
		Amendment *struct {
			Rule struct {
				Host   string `json:"host"`
				Action string `json:"action"`
			} `json:"network_policy_amendment"`
		} `json:"applyNetworkPolicyAmendment"`
	}
	json.Unmarshal(raw, &network)
	switch {
	case network.Amendment == nil:
	case network.Amendment.Rule.Action == "deny":
		o.Label, o.Kind = l10n.T("Always deny access to ")+network.Amendment.Rule.Host, nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY
	default:
		o.Label = l10n.T("Always allow access to ") + network.Amendment.Rule.Host
	}
	return o
}

// decide answers an approval with the decision the option stands for.
func decide(_ *nodev1.Prompt, option string) (any, error) {
	if strings.HasPrefix(option, "{") {
		return approvalResult{Decision: json.RawMessage(option)}, nil
	}
	return approvalResult{Decision: option}, nil
}

const (
	optionAnswer  = "answer"
	optionDecline = "decline"
)

// questionPrompt renders request_user_input, which Codex asks in Plan mode,
// and returns the ids of its questions in order.
func questionPrompt(p *userInputParams) (*nodev1.Prompt, []string) {
	prompt := &nodev1.Prompt{
		Kind:     nodev1.PromptKind_PROMPT_KIND_QUESTION,
		State:    nodev1.PromptState_PROMPT_STATE_PENDING,
		Title:    l10n.T("Codex has a question"),
		ToolItem: p.ItemID,
		Options: []*nodev1.PromptOption{
			{Id: optionAnswer, Label: l10n.T("Submit answer"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE},
			{Id: optionDecline, Label: l10n.T("Don't answer"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
		},
	}
	var ids []string
	for _, q := range p.Questions {
		question := &nodev1.PromptQuestion{Header: q.Header, Question: q.Question}
		for _, o := range q.Options {
			question.Choices = append(question.Choices, &nodev1.PromptChoice{Label: o.Label, Description: o.Description})
		}
		prompt.Questions = append(prompt.Questions, question)
		ids = append(ids, q.ID)
	}
	return prompt, ids
}

// answerWith answers request_user_input: every question when the person
// answered, none when they declined.
func answerWith(questionIDs []string) func(*nodev1.Prompt, string) (any, error) {
	return func(prompt *nodev1.Prompt, option string) (any, error) {
		res := userInputResult{Answers: map[string]userInputAnswer{}}
		if option != optionAnswer {
			return res, nil
		}
		if prompt == nil || len(prompt.Questions) != len(questionIDs) {
			return nil, fmt.Errorf(l10n.T("Wrong number of answers (expected %d, got %d)"), len(questionIDs), len(prompt.GetQuestions()))
		}
		for i, q := range prompt.Questions {
			res.Answers[questionIDs[i]] = userInputAnswer{Answers: append([]string{}, q.Answer...)}
		}
		return res, nil
	}
}

func parseMcpApproval(params json.RawMessage) *nodev1.Prompt {
	var in struct {
		Mode       string `json:"mode"`
		Message    string `json:"message"`
		ServerName string `json:"serverName"`
		ToolCallID string `json:"toolCallId"`
		Meta       struct {
			ApprovalKind string `json:"codex_approval_kind"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &in) != nil {
		return nil
	}
	if in.Mode != "" && in.Mode != "form" && in.Mode != "openai/form" && in.Mode != "openaiForm" {
		return nil
	}
	if in.Meta.ApprovalKind != "mcp_tool_call" && strings.TrimSpace(in.Message) == "" {
		return nil
	}
	title := l10n.T("Allow calling the MCP tool?")
	if in.ServerName != "" {
		title = l10n.T("Allow calling ") + in.ServerName + l10n.T("?")
	}
	return approvalPrompt(title, in.ToolCallID, strings.TrimSpace(in.Message), defaultDecisions)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
