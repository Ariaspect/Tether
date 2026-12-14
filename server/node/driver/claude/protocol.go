package claude

import "encoding/json"

// Wire types of the stream-json protocol the claude CLI speaks with
// --input-format stream-json --output-format stream-json. Only the fields
// this driver reads are declared.

type message struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	SessionID   string `json:"session_id"`
	UUID        string `json:"uuid"`
	IsReplay    bool   `json:"isReplay"`
	IsSynthetic bool   `json:"isSynthetic"`
	State       string `json:"state"`
	BridgeEpoch *int64 `json:"bridge_epoch"`
	FailureKind string `json:"failure_kind"`
	Detail      string `json:"detail"`
	// Set on messages of a subagent, to the Task tool call that runs it.
	ParentToolUseID *string `json:"parent_tool_use_id"`

	// type "assistant" and "user" an API message, see api; system
	// "permission_denied" the rejection text.
	Message json.RawMessage `json:"message"`
	// type "assistant": the text is the CLI's report of a failed API call.
	IsAPIErrorMessage bool `json:"is_api_error_message"`

	// system "init" and "status"
	Model                  string `json:"model"`
	PermissionMode         string `json:"permissionMode"`
	FastModeState          string `json:"fast_mode_state"`
	FastModeDisabledReason string `json:"fast_mode_disabled_reason"`

	// type "stream_event" an API stream event, see streamEvent; system
	// "ui_invalidate" a string.
	Event json.RawMessage `json:"event"`

	// type "result"
	IsError       bool                  `json:"is_error"`
	Result        string                `json:"result"`
	Errors        []string              `json:"errors"`
	Usage         usage                 `json:"usage"`
	ModelUsage    map[string]modelUsage `json:"modelUsage"`
	TotalCostUSD  float64               `json:"total_cost_usd"`
	DurationAPIMs int64                 `json:"duration_api_ms"`
	Origin        *struct {
		Kind string `json:"kind"`
	} `json:"origin"`

	// type "control_request" and "control_cancel_request"
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`

	// type "control_response"
	Response *controlResponse `json:"response"`

	// type "rate_limit_event"
	RateLimitInfo *rateLimitInfo `json:"rate_limit_info"`
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	ContextWindow            int64   `json:"contextWindow"`
	CostUSD                  float64 `json:"costUSD"`
}

// api decodes Message as an API message.
func (m *message) api() *apiMessage {
	var msg apiMessage
	json.Unmarshal(m.Message, &msg)
	return &msg
}

// streamEvent decodes Event as an API stream event.
func (m *message) streamEvent() *streamEvent {
	var ev streamEvent
	json.Unmarshal(m.Event, &ev)
	return &ev
}

// usage counts the tokens of the turn a result ends.
type usage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

// Payloads of system messages whose fields would clash with message's.

type apiRetry struct {
	Attempt    int    `json:"attempt"`
	MaxRetries int    `json:"max_retries"`
	Error      string `json:"error"`
}

type informational struct {
	Content string `json:"content"`
	Level   string `json:"level"`
}

type permissionDenied struct {
	ToolUseID      string `json:"tool_use_id"`
	DecisionReason string `json:"decision_reason"`
	Message        string `json:"message"`
}

type localCommandOutput struct {
	Content string `json:"content"`
}

type commandsChanged struct {
	Commands []slashCommand `json:"commands"`
}

// taskEvent is the union of task_started, task_progress, task_updated and
// task_notification.
type taskEvent struct {
	TaskID       string `json:"task_id"`
	ToolUseID    string `json:"tool_use_id"`
	TaskType     string `json:"task_type"`
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
	Prompt       string `json:"prompt"`
	// task_started
	IsBackgrounded bool `json:"is_backgrounded"`
	Ambient        bool `json:"ambient"`
	SkipTranscript bool `json:"skip_transcript"`
	// task_progress and task_notification
	Summary      string     `json:"summary"`
	LastToolName string     `json:"last_tool_name"`
	OutputFile   string     `json:"output_file"`
	Usage        *taskUsage `json:"usage"`
	// task_notification: completed|failed|stopped
	Status string `json:"status"`
	// task_updated: what changed
	Patch struct {
		Status         string `json:"status"` // pending|running|paused|completed|failed|killed
		Description    string `json:"description"`
		Error          string `json:"error"`
		IsBackgrounded *bool  `json:"is_backgrounded"`
	} `json:"patch"`
}

type taskUsage struct {
	TotalTokens int64 `json:"total_tokens"`
	ToolUses    int32 `json:"tool_uses"`
	DurationMs  int64 `json:"duration_ms"`
}

// backgroundTasks is the set of live background tasks after a change.
type backgroundTasks struct {
	Tasks []struct {
		TaskID string `json:"task_id"`
	} `json:"tasks"`
}

type apiMessage struct {
	ID      string          `json:"id"`
	Content json.RawMessage `json:"content"`
}

// blocks decodes content, which user messages may also send as a plain string.
func (m *apiMessage) blocks() []contentBlock {
	var blocks []contentBlock
	if json.Unmarshal(m.Content, &blocks) != nil {
		return nil
	}
	return blocks
}

type contentBlock struct {
	Type string `json:"type"`

	// "text"
	Text string `json:"text"`
	// "thinking"
	Thinking string `json:"thinking"`

	// "tool_use"
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`

	// "tool_result"
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// resultText flattens a tool_result's content, a string or text blocks.
func (b *contentBlock) resultText() string {
	var s string
	if json.Unmarshal(b.Content, &s) == nil {
		return s
	}
	var parts []contentBlock
	if json.Unmarshal(b.Content, &parts) != nil {
		return string(b.Content)
	}
	var out string
	for _, p := range parts {
		if p.Type == "text" {
			out += p.Text
		}
	}
	return out
}

type streamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID string `json:"id"`
	} `json:"message"`
	ContentBlock *contentBlock `json:"content_block"`
	Delta        *struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"delta"`
}

type controlRequest struct {
	Subtype string `json:"subtype"`

	// "can_use_tool"
	ToolName    string          `json:"tool_name"`
	Input       json.RawMessage `json:"input"`
	Suggestions json.RawMessage `json:"permission_suggestions"`
	ToolUseID   string          `json:"tool_use_id"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
}

type controlResponse struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
	ErrorCode string          `json:"error_code"`
}

// initializeResponse is what the CLI offers, as initialize answers.
type initializeResponse struct {
	Commands               []slashCommand `json:"commands"`
	Models                 []modelInfo    `json:"models"`
	CurrentPermissionMode  string         `json:"current_permission_mode"`
	FastModeState          string         `json:"fast_mode_state"`           // off|cooldown|on
	FastModeDisabledReason string         `json:"fast_mode_disabled_reason"` // sdk_opt_in_required, …
	Account                *accountInfo   `json:"account"`
}

type accountInfo struct {
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
}

type rateLimitInfo struct {
	Status        string   `json:"status"`
	RateLimitType string   `json:"rateLimitType"`
	Utilization   *float64 `json:"utilization"` // 0-1
	ResetsAt      *int64   `json:"resetsAt"`    // epoch seconds
}

// usageResponse is the part of get_usage this driver reads.
type usageResponse struct {
	SubscriptionType    *string          `json:"subscription_type"`
	RateLimitsAvailable bool             `json:"rate_limits_available"`
	RateLimits          *usageRateLimits `json:"rate_limits"`
}

type usageRateLimits struct {
	FiveHour    *usageWindow        `json:"five_hour"`
	SevenDay    *usageWindow        `json:"seven_day"`
	ModelScoped []modelScopedWindow `json:"model_scoped"`
	Spend       *usageSpend         `json:"spend"`
	ExtraUsage  *usageExtra         `json:"extra_usage"`
}

type usageWindow struct {
	Utilization *float64 `json:"utilization"` // 0-100
	ResetsAt    *string  `json:"resets_at"`   // RFC3339
}

type modelScopedWindow struct {
	DisplayName string   `json:"display_name"`
	Utilization *float64 `json:"utilization"` // 0-100
	ResetsAt    *string  `json:"resets_at"`   // RFC3339
}

type usageSpend struct {
	Enabled bool        `json:"enabled"`
	Used    *spendMoney `json:"used"`
	Limit   *spendMoney `json:"limit"`
}

type spendMoney struct {
	AmountMinor *float64 `json:"amount_minor"`
	Currency    string   `json:"currency"`
	Exponent    *int     `json:"exponent"`
}

type usageExtra struct {
	IsEnabled    bool     `json:"is_enabled"`
	UsedCredits  *float64 `json:"used_credits"`
	MonthlyLimit *float64 `json:"monthly_limit"`
	Utilization  *float64 `json:"utilization"`
}

type slashCommand struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	ArgumentHint string   `json:"argumentHint"`
	Aliases      []string `json:"aliases"`
}

// contextUsage is the part of get_context_usage this driver reads.
type contextUsage struct {
	Categories []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Tokens     int64  `json:"tokens"`
		Kind       string `json:"kind"` // used|free|buffer|deferred
		IsDeferred bool   `json:"isDeferred"`
	} `json:"categories"`
	TotalTokens          int64 `json:"totalTokens"`
	MaxTokens            int64 `json:"maxTokens"`
	RawMaxTokens         int64 `json:"rawMaxTokens"`
	AutoCompactThreshold int64 `json:"autoCompactThreshold"`
	IsAutoCompactEnabled bool  `json:"isAutoCompactEnabled"`
	MemoryFiles          []struct {
		Path   string `json:"path"`
		Tokens int64  `json:"tokens"`
	} `json:"memoryFiles"`
	MCPTools []struct {
		IsLoaded *bool `json:"isLoaded"`
	} `json:"mcpTools"`
	Skills struct {
		IncludedSkills int32 `json:"includedSkills"`
	} `json:"skills"`
}

type modelInfo struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	DisplayName           string   `json:"displayName"`
	Description           string   `json:"description"`
	Disabled              bool     `json:"disabled"`
	SupportsEffort        bool     `json:"supportsEffort"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
	SupportsFastMode      bool     `json:"supportsFastMode"`
	SupportsAutoMode      bool     `json:"supportsAutoMode"`
	SupportsThinkingOff   bool     `json:"supportsThinkingOff"`
}

// settingsResponse is the part of get_settings this driver reads. The rest,
// env included, holds secrets and is never decoded.
type settingsResponse struct {
	Effective struct {
		EffortLevel   string `json:"effortLevel"`
		FastMode      bool   `json:"fastMode"`
		ModelSettings map[string]struct {
			EffortLevel string `json:"effortLevel"`
		} `json:"modelSettings"`
	} `json:"effective"`
}

// Messages this driver writes.

type userInput struct {
	Type            string      `json:"type"`
	UUID            string      `json:"uuid,omitempty"`
	Message         userMessage `json:"message"`
	ParentToolUseID *string     `json:"parent_tool_use_id"`
	SessionID       string      `json:"session_id,omitempty"`
	Priority        string      `json:"priority,omitempty"`
}

type userMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type imageContentBlock struct {
	Type   string      `json:"type"`
	Source imageSource `json:"source"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type textContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type outgoingControlRequest struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Request   any    `json:"request"`
}

type outgoingControlResponse struct {
	Type     string `json:"type"`
	Response any    `json:"response"`
}

type controlSuccess struct {
	Subtype   string `json:"subtype"`
	RequestID string `json:"request_id"`
	Response  any    `json:"response"`
}

type controlError struct {
	Subtype   string `json:"subtype"`
	RequestID string `json:"request_id"`
	Error     string `json:"error"`
}

type permissionAllow struct {
	Behavior           string          `json:"behavior"`
	UpdatedInput       json.RawMessage `json:"updatedInput"`
	UpdatedPermissions json.RawMessage `json:"updatedPermissions,omitempty"`
	ToolUseID          string          `json:"toolUseID,omitempty"`
}

type permissionDeny struct {
	Behavior  string `json:"behavior"`
	Message   string `json:"message"`
	ToolUseID string `json:"toolUseID,omitempty"`
}
