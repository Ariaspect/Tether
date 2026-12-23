package codex

import (
	"cmp"
	"encoding/json"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Option ids, as A.4 names them.
const (
	optEffort      = "reasoningEffort"
	optServiceTier = "serviceTier"
	// standardTier is the serviceTier choice that asks for no tier.
	standardTier = "default"
)

// policy is what a mode lets Codex do without asking.
type policy struct {
	approval    any
	reviewer    string
	sandbox     string         // thread/start
	sandboxTurn map[string]any // turn/start, thread/settings/update
}

var policies = map[string]policy{
	"read-only": {"untrusted", "user", "read-only", map[string]any{"type": "readOnly"}},
	"default":   {"on-request", "user", "workspace-write", map[string]any{"type": "workspaceWrite"}},
	"auto":      {"on-request", "auto_review", "workspace-write", map[string]any{"type": "workspaceWrite"}},
	// "never" would also reject browser and app access prompts before the
	// client sees them (t3code).
	"full-access": {
		map[string]any{"granular": map[string]bool{
			"mcp_elicitations":    true,
			"request_permissions": false,
			"rules":               false,
			"sandbox_approval":    false,
			"skill_approval":      false,
		}},
		"user", "danger-full-access", map[string]any{"type": "dangerFullAccess"},
	},
}

var modes = []*nodev1.AgentMode{
	{Id: "read-only", Title: l10n.T("Ask each time (read-only sandbox)"), Description: l10n.T("Read-only sandbox; asks before anything else"), Level: nodev1.ModeLevel_MODE_LEVEL_ASK},
	{Id: "default", Title: l10n.T("Automatic in the workspace"), Description: l10n.T("Runs in the workspace sandbox; asks when going outside it"), Level: nodev1.ModeLevel_MODE_LEVEL_ACCEPT_EDITS},
	{Id: "auto", Title: l10n.T("Auto-approve"), Description: l10n.T("Codex's reviewer judges actions outside the sandbox"), Level: nodev1.ModeLevel_MODE_LEVEL_AUTO},
	{Id: "full-access", Title: l10n.T("Full access"), Description: l10n.T("No sandbox, never asks"), Level: nodev1.ModeLevel_MODE_LEVEL_FULL_ACCESS},
}

// sandbox is policy as the conn's spec wants it: a workspace-write sandbox
// that lets commands reach the network when spec.Network is set.
func (c *conn) sandbox(policy map[string]any) map[string]any {
	if c.spec.Remote != nil {
		return map[string]any{"type": "readOnly"}
	}
	if !c.spec.Network || policy["type"] != "workspaceWrite" {
		return policy
	}
	return map[string]any{"type": "workspaceWrite", "networkAccess": true}
}

func policyOf(mode string) policy {
	if p, ok := policies[mode]; ok {
		return p
	}
	return policies["default"]
}

// modeOf is the mode whose policy Codex reports, or "" for none of ours.
func modeOf(sandbox, reviewer string) string {
	switch {
	case sandbox == "readOnly":
		return "read-only"
	case sandbox == "dangerFullAccess":
		return "full-access"
	case sandbox == "workspaceWrite" && (reviewer == "auto_review" || reviewer == "guardian_subagent"):
		return "auto"
	case sandbox == "workspaceWrite":
		return "default"
	}
	return ""
}

func threadParams(cwd, resume string, s driver.Settings) threadStartParams {
	pol := policyOf(s.Mode)
	return threadStartParams{
		ThreadID:          resume,
		Cwd:               cwd,
		Model:             s.Model,
		ApprovalPolicy:    pol.approval,
		ApprovalsReviewer: pol.reviewer,
		Sandbox:           pol.sandbox,
		ServiceTier:       fastTier(s),
		ExcludeTurns:      resume != "",
	}
}

// turnParams carries all of s, as Codex keeps a turn's overrides for the
// turns after it. threadModel stands in when s names no model.
func turnParams(threadID string, input []userInput, s driver.Settings, threadModel, summary string) turnStartParams {
	pol := policyOf(s.Mode)
	p := turnStartParams{
		ThreadID:          threadID,
		Input:             input,
		Model:             s.Model,
		Effort:            s.Options[optEffort],
		Summary:           summary,
		ServiceTier:       fastTier(s),
		ApprovalPolicy:    pol.approval,
		ApprovalsReviewer: pol.reviewer,
		SandboxPolicy:     pol.sandboxTurn,
		CollaborationMode: collaboration(s, threadModel),
	}
	if s.Options[optServiceTier] == standardTier {
		p.ServiceTierForTurn = standardTier
	}
	return p
}

func settingsParams(threadID string, s driver.Settings, threadModel string) threadSettingsUpdateParams {
	pol := policyOf(s.Mode)
	p := threadSettingsUpdateParams{
		ThreadID:          threadID,
		Model:             s.Model,
		Effort:            s.Options[optEffort],
		ApprovalPolicy:    pol.approval,
		ApprovalsReviewer: pol.reviewer,
		SandboxPolicy:     pol.sandboxTurn,
		CollaborationMode: collaboration(s, threadModel),
	}
	if rawTier, set := s.Options[optServiceTier]; set {
		if rawTier == standardTier {
			p.ServiceTier = json.RawMessage("null")
		} else if rawTier != "" {
			p.ServiceTier = rawTier
		}
	}
	return p
}

func collaboration(s driver.Settings, threadModel string) *collaborationMode {
	mode := "default"
	if s.Plan {
		mode = "plan"
	}
	return &collaborationMode{
		Mode:     mode,
		Settings: collaborationModeSettings{Model: cmp.Or(s.Model, threadModel), ReasoningEffort: s.Options[optEffort]},
	}
}

// fastTier is the service tier s asks for, or "" for the standard one.
func fastTier(s driver.Settings) string {
	if tier := s.Options[optServiceTier]; tier != standardTier {
		return tier
	}
	return ""
}
