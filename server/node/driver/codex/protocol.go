package codex

import "encoding/json"

// Message types of `codex app-server`, which speaks JSON-RPC 2.0 without the
// "jsonrpc" member, one message per line. Declared from the JSON schema `codex app-server
// generate-json-schema --experimental` prints (codex-cli 0.172.0); only fields this driver
// uses are present.

type clientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Version string `json:"version"`
}

type initializeParams struct {
	ClientInfo   clientInfo   `json:"clientInfo"`
	Capabilities capabilities `json:"capabilities"`
}

type capabilities struct {
	ExperimentalAPI           bool     `json:"experimentalApi"`
	OptOutNotificationMethods []string `json:"optOutNotificationMethods,omitempty"`
}

type modelListParams struct {
	IncludeHidden bool    `json:"includeHidden"`
	Cursor        *string `json:"cursor,omitempty"`
}

type modelListResponse struct {
	Data       []model `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

type model struct {
	ID                        string  `json:"id"`
	Model                     string  `json:"model"`
	DisplayName               string  `json:"displayName"`
	Description               string  `json:"description"`
	Hidden                    bool    `json:"hidden"`
	IsDefault                 bool    `json:"isDefault"`
	Upgrade                   *string `json:"upgrade"`
	DefaultReasoningEffort    string  `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
		Description     string `json:"description"`
	} `json:"supportedReasoningEfforts"`
	ServiceTiers []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"serviceTiers"`
	AdditionalSpeedTiers []string `json:"additionalSpeedTiers"`
	DefaultServiceTier   *string  `json:"defaultServiceTier"`
}

type configReadParams struct {
	Cwd           string `json:"cwd,omitempty"`
	IncludeLayers bool   `json:"includeLayers"`
}

type configReadResponse struct {
	Config config `json:"config"`
}

// config is the part of the user's config.toml that sets defaults.
type config struct {
	MCPServers            map[string]json.RawMessage `json:"mcp_servers"`
	Model                 *string                    `json:"model"`
	ModelReasoningEffort  *string                    `json:"model_reasoning_effort"`
	ModelReasoningSummary *string                    `json:"model_reasoning_summary"`
	ServiceTier           *string                    `json:"service_tier"`
}

type accountResponse struct {
	Account            json.RawMessage `json:"account"`
	RequiresOpenaiAuth bool            `json:"requiresOpenaiAuth"`
}

type accountInfo struct {
	Type     string `json:"type"`
	Email    string `json:"email"`
	PlanType string `json:"planType"`
}

type rateLimitsReadResponse struct {
	RateLimits          *rateLimitSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID map[string]*rateLimitSnapshot `json:"rateLimitsByLimitId"`
}

type rateLimitsNotification struct {
	RateLimits rateLimitSnapshot `json:"rateLimits"`
}

type rateLimitSnapshot struct {
	LimitID         string             `json:"limitId"`
	LimitName       string             `json:"limitName"`
	PlanType        string             `json:"planType"`
	Primary         *rateLimitWindow   `json:"primary"`
	Secondary       *rateLimitWindow   `json:"secondary"`
	Credits         *creditsSnapshot   `json:"credits"`
	IndividualLimit *spendControlLimit `json:"individualLimit"`
}

type rateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int32   `json:"windowDurationMins"`
	ResetsAt           int64   `json:"resetsAt"`
}

type creditsSnapshot struct {
	HasCredits bool   `json:"hasCredits"`
	Unlimited  bool   `json:"unlimited"`
	Balance    string `json:"balance"`
}

type spendControlLimit struct {
	RemainingPercent float64 `json:"remainingPercent"`
	ResetsAt         int64   `json:"resetsAt"`
}

type collaborationModeListResponse struct {
	Data []struct {
		Name string `json:"name"`
		Mode string `json:"mode"`
	} `json:"data"`
}

// threadStartParams also serves thread/resume, which adds ThreadID.
type threadStartParams struct {
	Environments          []string       `json:"environments,omitzero"`
	Config                map[string]any `json:"config,omitempty"`
	DeveloperInstructions string         `json:"developerInstructions,omitempty"`
	ThreadID              string         `json:"threadId,omitempty"`
	Cwd                   string         `json:"cwd"`
	Model                 string         `json:"model,omitempty"`
	ApprovalPolicy        any            `json:"approvalPolicy,omitempty"` // a string or {granular:{…}}
	ApprovalsReviewer     string         `json:"approvalsReviewer,omitempty"`
	Sandbox               string         `json:"sandbox,omitempty"`
	ServiceTier           string         `json:"serviceTier,omitempty"`
	ExcludeTurns          bool           `json:"excludeTurns,omitempty"`
}

type threadResponse struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
	ServiceTier     string `json:"serviceTier"`
}

type turnSteerParams struct {
	ThreadID       string      `json:"threadId"`
	ExpectedTurnID string      `json:"expectedTurnId"`
	Input          []userInput `json:"input"`
}

type threadForkParams struct {
	ThreadID string `json:"threadId"`
}

// threadTurnsListParams asks for a page of the thread's turns, without their items.
type threadTurnsListParams struct {
	ThreadID      string  `json:"threadId"`
	Cursor        *string `json:"cursor"`
	Limit         int     `json:"limit"`
	SortDirection string  `json:"sortDirection"`
	ItemsView     string  `json:"itemsView"`
}

type threadTurnsListResponse struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

// threadRevertParams drops the turn and every later one from the thread.
type threadRevertParams struct {
	ThreadID     string `json:"threadId"`
	BeforeTurnID string `json:"beforeTurnId"`
}

// userInput is a text or, for a skill the user invokes, its name and path.
type userInput struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Name string `json:"name,omitempty"`
	Path string `json:"path,omitempty"`
}

type turnStartParams struct {
	Environments       []string           `json:"environments,omitzero"`
	ThreadID           string             `json:"threadId"`
	Input              []userInput        `json:"input"`
	Model              string             `json:"model,omitempty"`
	Effort             string             `json:"effort,omitempty"`
	Summary            string             `json:"summary"`
	ServiceTier        string             `json:"serviceTier,omitempty"`
	ServiceTierForTurn string             `json:"serviceTierForTurn,omitempty"`
	ApprovalPolicy     any                `json:"approvalPolicy"`
	ApprovalsReviewer  string             `json:"approvalsReviewer"`
	SandboxPolicy      map[string]any     `json:"sandboxPolicy"`
	CollaborationMode  *collaborationMode `json:"collaborationMode"`
}

type threadSettingsUpdateParams struct {
	ThreadID          string             `json:"threadId"`
	Model             string             `json:"model,omitempty"`
	Effort            string             `json:"effort,omitempty"`
	ServiceTier       any                `json:"serviceTier,omitempty"` // string, or json.RawMessage("null") to clear
	ApprovalPolicy    any                `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer string             `json:"approvalsReviewer,omitempty"`
	SandboxPolicy     map[string]any     `json:"sandboxPolicy,omitempty"`
	CollaborationMode *collaborationMode `json:"collaborationMode"`
}

// collaborationMode goes with every turn: only sending "default" ends Plan.
type collaborationMode struct {
	Mode     string                    `json:"mode"`
	Settings collaborationModeSettings `json:"settings"`
}

type collaborationModeSettings struct {
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type turnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

type turn struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Error  *turnError `json:"error"`
}

// turnError is the error of a failed turn, or of an error notification.
type turnError struct {
	Message string `json:"message"`
	// A string such as "usageLimitExceeded", or an object for the kinds
	// that carry details.
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

// usageLimit tells whether the account's usage limit caused the error.
func (e *turnError) usageLimit() bool {
	return e != nil && string(e.CodexErrorInfo) == `"usageLimitExceeded"`
}

type turnNotification struct {
	Turn turn `json:"turn"`
}

type itemNotification struct {
	Item   threadItem `json:"item"`
	TurnID string     `json:"turnId"`
}

type deltaNotification struct {
	ItemID       string `json:"itemId"`
	Delta        string `json:"delta"`
	SummaryIndex int    `json:"summaryIndex"`
}

type planNotification struct {
	TurnID string `json:"turnId"`
	Plan   []struct {
		Step   string `json:"step"`
		Status string `json:"status"`
	} `json:"plan"`
}

type errorNotification struct {
	Error     turnError `json:"error"`
	WillRetry bool      `json:"willRetry"`
}

type resolvedNotification struct {
	RequestID json.RawMessage `json:"requestId"`
}

type tokenUsageNotification struct {
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		Last               tokenUsage `json:"last"`
		Total              tokenUsage `json:"total"`
		ModelContextWindow int64      `json:"modelContextWindow"`
	} `json:"tokenUsage"`
}

type tokenUsage struct {
	TotalTokens           int64 `json:"totalTokens"`
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
}

type threadSettingsNotification struct {
	ThreadSettings struct {
		Model             string  `json:"model"`
		Effort            *string `json:"effort"`
		ServiceTier       *string `json:"serviceTier"`
		ApprovalsReviewer string  `json:"approvalsReviewer"`
		SandboxPolicy     struct {
			Type string `json:"type"`
		} `json:"sandboxPolicy"`
		CollaborationMode struct {
			Mode string `json:"mode"`
		} `json:"collaborationMode"`
	} `json:"threadSettings"`
}

// warningNotification is the union of model/rerouted, warning, configWarning
// and deprecationNotice.
type warningNotification struct {
	Message   string `json:"message"`
	Summary   string `json:"summary"`
	Details   string `json:"details"`
	FromModel string `json:"fromModel"`
	ToModel   string `json:"toModel"`
}

// threadItem is the union of the ThreadItem variants this driver renders.
type threadItem struct {
	ClientID string `json:"clientId"`
	Type     string `json:"type"`
	ID       string `json:"id"`

	// agentMessage, plan
	Text string `json:"text"`

	// reasoning
	Summary []string        `json:"summary"`
	Content json.RawMessage `json:"content"`

	// commandExecution
	Command          string          `json:"command"`
	Cwd              string          `json:"cwd"`
	CommandActions   []commandAction `json:"commandActions"`
	AggregatedOutput *string         `json:"aggregatedOutput"`
	ExitCode         *int32          `json:"exitCode"`

	// commandExecution, fileChange, mcpToolCall, collabAgentToolCall
	Status string `json:"status"`

	// fileChange
	Changes []struct {
		Path string `json:"path"`
		Diff string `json:"diff"`
		Kind struct {
			Type     string `json:"type"`
			MovePath string `json:"move_path"`
		} `json:"kind"`
	} `json:"changes"`

	// mcpToolCall, collabAgentToolCall
	Tool string `json:"tool"`

	// mcpToolCall
	Server    string          `json:"server"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`

	// subAgentActivity (Codex multi-agent v2)
	ActivityKind  string `json:"kind"`
	AgentThreadID string `json:"agentThreadId"`
	AgentPath     string `json:"agentPath"`

	// collabAgentToolCall
	Prompt            string                `json:"prompt"`
	ReceiverThreadIDs []string              `json:"receiverThreadIds"`
	AgentsStates      map[string]agentState `json:"agentsStates"`
	Model             string                `json:"model"`
	ReasoningEffort   string                `json:"reasoningEffort"`

	// enteredReviewMode, exitedReviewMode
	Review string `json:"review"`

	// webSearch
	Query string `json:"query"`
}

type commandAction struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Query   string `json:"query"`
}

type agentState struct {
	Status  string  `json:"status"`
	Message *string `json:"message"`
}

// threadRef names the thread of thread/compact/start, and of any
// notification.
type threadRef struct {
	ThreadID string `json:"threadId"`
}

type reviewStartParams struct {
	ThreadID string       `json:"threadId"`
	Target   reviewTarget `json:"target"`
}

type reviewTarget struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions,omitempty"`
}

type skillsListParams struct {
	Cwds []string `json:"cwds"`
}

type skillsListResponse struct {
	Data []struct {
		Skills []skill `json:"skills"`
	} `json:"data"`
}

type skill struct {
	Name             string  `json:"name"`
	Description      string  `json:"description"`
	ShortDescription *string `json:"shortDescription"`
	Interface        *struct {
		ShortDescription *string `json:"shortDescription"`
	} `json:"interface"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
}

type backgroundTerminalsParams struct {
	ThreadID string  `json:"threadId"`
	Cursor   *string `json:"cursor,omitempty"`
}

type backgroundTerminalsResponse struct {
	Data       []backgroundTerminal `json:"data"`
	NextCursor *string              `json:"nextCursor"`
}

type backgroundTerminal struct {
	ProcessID string `json:"processId"`
	ItemID    string `json:"itemId"`
	Command   string `json:"command"`
}

type terminateParams struct {
	ThreadID  string `json:"threadId"`
	ProcessID string `json:"processId"`
}

type terminateResponse struct {
	Terminated bool `json:"terminated"`
}

type commandApprovalParams struct {
	ItemID                 string            `json:"itemId"`
	Command                string            `json:"command"`
	Kind                   string            `json:"kind"`
	Cwd                    string            `json:"cwd"`
	Reason                 string            `json:"reason"`
	AvailableDecisions     []json.RawMessage `json:"availableDecisions"`
	NetworkApprovalContext *struct {
		Host     string `json:"host"`
		Protocol string `json:"protocol"`
	} `json:"networkApprovalContext"`
	ProposedExecpolicyAmendment     []string `json:"proposedExecpolicyAmendment"`
	ProposedNetworkPolicyAmendments []struct {
		Host   string `json:"host"`
		Action string `json:"action"`
	} `json:"proposedNetworkPolicyAmendments"`
}

type fileChangeApprovalParams struct {
	ItemID    string `json:"itemId"`
	Reason    string `json:"reason"`
	GrantRoot string `json:"grantRoot"`
}

type permissionsApprovalParams struct {
	ItemID      string          `json:"itemId"`
	Reason      string          `json:"reason"`
	Permissions json.RawMessage `json:"permissions"`
}

type approvalResult struct {
	Decision any `json:"decision"`
}

type userInputParams struct {
	ItemID    string `json:"itemId"`
	Questions []struct {
		ID       string `json:"id"`
		Header   string `json:"header"`
		Question string `json:"question"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

type userInputResult struct {
	Answers map[string]userInputAnswer `json:"answers"`
}

type userInputAnswer struct {
	Answers []string `json:"answers"`
}
