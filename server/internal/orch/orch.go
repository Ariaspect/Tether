// Package orch defines the JSON wire messages shared by the node delegation
// CLI, the node's local orchestration endpoint, and the hub control bridge.
package orch

import (
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

const (
	MethodNodesList     = "nodes.list"
	MethodDelegateStart = "delegate.start"
	MethodThreadList    = "thread.list"
	MethodThreadRead    = "thread.read"
	MethodThreadSend    = "thread.send"
	MethodThreadAnswer  = "thread.answer"
	MethodThreadCancel  = "thread.cancel"
	MethodThreadArchive = "thread.archive"
	MethodThreadWatch   = "thread.watch"
	MethodThreadUnwatch = "thread.unwatch"
	MethodThreadWatches = "thread.watches"
	MethodWatchDeliver  = "watch.deliver"
	MethodDiscussStart  = "discuss.start"
	MethodDiscussPost   = "discuss.post"
	MethodDiscussRead   = "discuss.read"
	MethodDiscussStop   = "discuss.stop"
	MethodFileList      = "file.list"
	MethodFileSearch    = "file.search"
	MethodFileRead      = "file.read"
	MethodFilePull      = "file.pull"
	MethodFilePush      = "file.push"
)

// MaxCrossNodeHops caps remote delegation depth to prevent loops.
const MaxCrossNodeHops = 1

type NodeSummary struct {
	ID         string             `json:"id"`
	Title      string             `json:"title"`
	Online     bool               `json:"online"`
	Workspaces []WorkspaceSummary `json:"workspaces,omitempty"`
	Agents     []AgentSummary     `json:"agents,omitempty"`
}

type WorkspaceSummary struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Path   string `json:"path"`
	Target string `json:"target,omitempty"`
}

type AgentSummary struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	DefaultModel string `json:"defaultModel,omitempty"`
	DefaultMode  string `json:"defaultMode,omitempty"`
}

type NodesListRequest struct {
	SkipAgents bool `json:"skipAgents,omitempty"`
}

type NodesListResponse struct {
	LocalNodeID string        `json:"localNodeId"`
	Nodes       []NodeSummary `json:"nodes"`
}

type DelegateStartRequest struct {
	TargetNode      string `json:"targetNode,omitempty"`
	TargetWorkspace string `json:"targetWorkspace,omitempty"`
	Agent           string `json:"agent"`
	Model           string `json:"model,omitempty"`
	Mode            string `json:"mode,omitempty"`
	Title           string `json:"title,omitempty"`
	Task            string `json:"task"`
	WorktreeBranch  string `json:"worktreeBranch,omitempty"`
	WorktreeBase    string `json:"worktreeBase,omitempty"`
	Watch           bool   `json:"watch,omitempty"`
	Note            string `json:"note,omitempty"`

	// Filled by the originating node before forwarding across the hub bridge.
	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
	CallerHop     int    `json:"callerHop,omitempty"`
	ParentAgent   string `json:"parentAgent,omitempty"`
	ParentMode    string `json:"parentMode,omitempty"`
}

type DelegateStartResponse struct {
	NodeID         string `json:"nodeId"`
	Session        string `json:"session"`
	Title          string `json:"title"`
	Agent          string `json:"agent"`
	Model          string `json:"model,omitempty"`
	Mode           string `json:"mode,omitempty"`
	Workspace      string `json:"workspace"`
	WorktreePath   string `json:"worktreePath,omitempty"`
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
	WatchID        string `json:"watchId,omitempty"`
	WatchState     string `json:"watchState,omitempty"`
}

type ThreadListRequest struct {
	TargetNode    string `json:"targetNode,omitempty"`
	ParentSession string `json:"parentSession,omitempty"`
}

type ThreadListItem struct {
	NodeID         string `json:"nodeId"`
	Session        string `json:"session"`
	Title          string `json:"title"`
	Agent          string `json:"agent"`
	Workspace      string `json:"workspace"`
	State          string `json:"state"`
	Attention      bool   `json:"attention,omitempty"`
	ParentNodeID   string `json:"parentNodeId,omitempty"`
	ParentSession  string `json:"parentSession,omitempty"`
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
}

type ThreadListResponse struct {
	Threads []ThreadListItem `json:"threads"`
}

type ThreadReadRequest struct {
	TargetNode      string `json:"targetNode,omitempty"`
	Session         string `json:"session"`
	IncludeMessages bool   `json:"includeMessages,omitempty"`
	FromTurn        int32  `json:"fromTurn,omitempty"`
	ToTurn          int32  `json:"toTurn,omitempty"`
}

type TurnItem struct {
	Index         int32    `json:"index"`
	TurnID        string   `json:"turnId"`
	Outcome       string   `json:"outcome"`
	UserText      string   `json:"userText,omitempty"`
	AssistantText string   `json:"assistantText,omitempty"`
	Activities    []string `json:"activities,omitempty"`
}

type PendingQuestion struct {
	ItemID    string                 `json:"itemId"`
	Title     string                 `json:"title"`
	Body      string                 `json:"body,omitempty"`
	Questions []PendingQuestionField `json:"questions,omitempty"`
	Options   []PendingOption        `json:"options,omitempty"`
}

type PendingQuestionField struct {
	Header      string   `json:"header,omitempty"`
	Question    string   `json:"question"`
	Choices     []string `json:"choices,omitempty"`
	MultiSelect bool     `json:"multiSelect,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
}

type PendingOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
}

type ThreadReadResponse struct {
	NodeID           string            `json:"nodeId"`
	Session          string            `json:"session"`
	Title            string            `json:"title"`
	Agent            string            `json:"agent"`
	State            string            `json:"state"`
	Error            string            `json:"error,omitempty"`
	TotalTurns       int32             `json:"totalTurns"`
	LatestResult     string            `json:"latestResult,omitempty"`
	Turns            []TurnItem        `json:"turns,omitempty"`
	PendingQuestions []PendingQuestion `json:"pendingQuestions,omitempty"`
}

type ThreadSendRequest struct {
	TargetNode string `json:"targetNode,omitempty"`
	Session    string `json:"session"`
	Text       string `json:"text"`
	Interrupt  bool   `json:"interrupt,omitempty"`
	Watch      bool   `json:"watch,omitempty"`
	Note       string `json:"note,omitempty"`

	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
}

type ThreadSendResponse struct {
	NodeID     string `json:"nodeId"`
	Session    string `json:"session"`
	WatchID    string `json:"watchId,omitempty"`
	WatchState string `json:"watchState,omitempty"`
}

type ThreadAnswerRequest struct {
	TargetNode string     `json:"targetNode,omitempty"`
	Session    string     `json:"session"`
	ItemID     string     `json:"itemId"`
	Option     string     `json:"option,omitempty"`
	Text       string     `json:"text,omitempty"`
	Answers    [][]string `json:"answers,omitempty"`
}

type ThreadAnswerResponse struct {
	OK bool `json:"ok"`
}

type ThreadCancelRequest struct {
	TargetNode string `json:"targetNode,omitempty"`
	Session    string `json:"session"`
}

type ThreadCancelResponse struct {
	OK bool `json:"ok"`
}

type ThreadArchiveRequest struct {
	TargetNode    string `json:"targetNode,omitempty"`
	Session       string `json:"session"`
	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
}

type ThreadArchiveResponse struct {
	NodeID   string `json:"nodeId"`
	Session  string `json:"session"`
	Archived bool   `json:"archived"`
}

type ThreadWatchRequest struct {
	TargetNode    string `json:"targetNode,omitempty"`
	Session       string `json:"session"`
	Note          string `json:"note,omitempty"`
	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
}

type ThreadWatchResponse struct {
	WatchID          string            `json:"watchId,omitempty"`
	State            string            `json:"state"`
	Outcome          string            `json:"outcome,omitempty"`
	PendingQuestions []PendingQuestion `json:"pendingQuestions,omitempty"`
}

type ThreadUnwatchRequest struct {
	TargetNode    string `json:"targetNode,omitempty"`
	Session       string `json:"session,omitempty"`
	WatchID       string `json:"watchId,omitempty"`
	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
}

type ThreadUnwatchResponse struct {
	Removed bool `json:"removed"`
}

type WatchRecord struct {
	ID               string `json:"id"`
	NodeID           string `json:"nodeId"`
	Session          string `json:"session"`
	NotifyNodeID     string `json:"notifyNodeId,omitempty"`
	NotifySession    string `json:"notifySession"`
	Status           string `json:"status"`
	Outcome          string `json:"outcome,omitempty"`
	Note             string `json:"note,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	ArmedTurn        int64  `json:"armedTurn,omitempty"`
	Delivered        string `json:"delivered,omitempty"`
	UndeliveredSince string `json:"undeliveredSince,omitempty"`
}

type ThreadWatchesRequest struct {
	CallerNodeID  string `json:"callerNodeId,omitempty"`
	CallerSession string `json:"callerSession,omitempty"`
}

type ThreadWatchesResponse struct {
	Watches []WatchRecord `json:"watches"`
}

type WatchDeliverRequest struct {
	TargetNode    string          `json:"targetNode"`
	TargetSession string          `json:"targetSession"`
	Callbacks     []WatchCallback `json:"callbacks"`
}

type WatchCallback struct {
	NodeID  string `json:"nodeId"`
	Session string `json:"session"`
	Title   string `json:"title"`
	Agent   string `json:"agent"`
	Outcome int32  `json:"outcome"`
	Note    string `json:"note,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type WatchDeliverResponse struct {
	Busy bool `json:"busy"`
}

type DiscussParticipantSpec struct {
	ID                string `json:"id,omitempty"`
	Name              string `json:"name,omitempty"`
	Agent             string `json:"agent"`
	Model             string `json:"model,omitempty"`
	Mode              string `json:"mode,omitempty"`
	Role              string `json:"role,omitempty"`
	CustomInstruction string `json:"customInstruction,omitempty"`
	Session           string `json:"session,omitempty"`
}

type DiscussStartRequest struct {
	TargetWorkspace    string                   `json:"targetWorkspace,omitempty"`
	Title              string                   `json:"title,omitempty"`
	Preset             string                   `json:"preset,omitempty"`
	Topic              string                   `json:"topic"`
	Participants       []DiscussParticipantSpec `json:"participants"`
	MaxRounds          int32                    `json:"maxRounds,omitempty"`
	MaxWallSeconds     int32                    `json:"maxWallSeconds,omitempty"`
	MaxCostUSD         float64                  `json:"maxCostUsd,omitempty"`
	ChairParticipantID string                   `json:"chairParticipantId,omitempty"`
	Watch              bool                     `json:"watch,omitempty"`
	Note               string                   `json:"note,omitempty"`
}

type DiscussStartResponse struct {
	NodeID       string                   `json:"nodeId"`
	Session      string                   `json:"session"`
	Title        string                   `json:"title"`
	Preset       string                   `json:"preset"`
	Workspace    string                   `json:"workspace"`
	Participants []DiscussParticipantSpec `json:"participants"`
	WatchID      string                   `json:"watchId,omitempty"`
	WatchState   string                   `json:"watchState,omitempty"`
}

type DiscussPostRequest struct {
	Session   string `json:"session"`
	Text      string `json:"text,omitempty"`
	Steer     bool   `json:"steer,omitempty"`
	Summarize bool   `json:"summarize,omitempty"`
	Watch     bool   `json:"watch,omitempty"`
	Note      string `json:"note,omitempty"`
}

type DiscussPostResponse struct {
	NodeID     string `json:"nodeId"`
	Session    string `json:"session"`
	WatchID    string `json:"watchId,omitempty"`
	WatchState string `json:"watchState,omitempty"`
}

type DiscussReadRequest struct {
	Session string `json:"session"`
}

type DiscussEntryItem struct {
	ParticipantID   string `json:"participantId"`
	ParticipantName string `json:"participantName"`
	Agent           string `json:"agent"`
	Model           string `json:"model,omitempty"`
	Role            string `json:"role,omitempty"`
	Session         string `json:"session,omitempty"`
	Round           int32  `json:"round"`
	Kind            string `json:"kind"`
	Text            string `json:"text"`
	Stance          string `json:"stance,omitempty"`
	Confidence      string `json:"confidence,omitempty"`
	Status          string `json:"status,omitempty"`
	DurationMs      int64  `json:"durationMs,omitempty"`
}

type DiscussReadResponse struct {
	NodeID           string                   `json:"nodeId"`
	Session          string                   `json:"session"`
	Title            string                   `json:"title"`
	Preset           string                   `json:"preset"`
	State            string                   `json:"state"`
	Error            string                   `json:"error,omitempty"`
	Participants     []DiscussParticipantSpec `json:"participants"`
	Synthesis        string                   `json:"synthesis,omitempty"`
	Entries          []DiscussEntryItem       `json:"entries,omitempty"`
	PendingQuestions []PendingQuestion        `json:"pendingQuestions,omitempty"`
}

type DiscussStopRequest struct {
	Session string `json:"session"`
}

type DiscussStopResponse struct {
	OK bool `json:"ok"`
}

func DiscussionEntryKindString(k nodev1.DiscussionEntryKind) string {
	switch k {
	case nodev1.DiscussionEntryKind_DISCUSSION_ENTRY_KIND_BLIND:
		return "blind"
	case nodev1.DiscussionEntryKind_DISCUSSION_ENTRY_KIND_CROSS_EXAMINE:
		return "cross_examine"
	case nodev1.DiscussionEntryKind_DISCUSSION_ENTRY_KIND_VOTE:
		return "vote"
	case nodev1.DiscussionEntryKind_DISCUSSION_ENTRY_KIND_SYNTHESIS:
		return "synthesis"
	default:
		return "unknown"
	}
}

func DiscussionVoteStatusString(s nodev1.DiscussionVoteStatus) string {
	switch s {
	case nodev1.DiscussionVoteStatus_DISCUSSION_VOTE_STATUS_CONTINUE:
		return "continue"
	case nodev1.DiscussionVoteStatus_DISCUSSION_VOTE_STATUS_PASS:
		return "pass"
	case nodev1.DiscussionVoteStatus_DISCUSSION_VOTE_STATUS_BLOCKED:
		return "blocked"
	default:
		return ""
	}
}

// ConvertSummary turns a node ReadSessionSummaryResponse into a JSON ThreadReadResponse.
func ConvertSummary(nodeID string, res *nodev1.ReadSessionSummaryResponse) ThreadReadResponse {
	out := ThreadReadResponse{
		NodeID:       nodeID,
		Session:      res.Session.Name,
		Title:        res.Session.Title,
		Agent:        res.Session.Agent,
		State:        SessionStateString(res.Session.State),
		Error:        res.Session.Error,
		TotalTurns:   res.TotalTurns,
		LatestResult: res.LatestResult,
	}
	for _, t := range res.Turns {
		out.Turns = append(out.Turns, TurnItem{
			Index:         t.Index,
			TurnID:        t.TurnId,
			Outcome:       TurnOutcomeString(t.Outcome),
			UserText:      t.UserText,
			AssistantText: t.AssistantText,
			Activities:    t.Activities,
		})
	}
	out.PendingQuestions = ConvertPendingQuestions(res.PendingQuestions)
	return out
}

func ConvertPendingQuestions(list []*nodev1.PendingQuestionSummary) []PendingQuestion {
	if len(list) == 0 {
		return nil
	}
	out := make([]PendingQuestion, 0, len(list))
	for _, pq := range list {
		item := PendingQuestion{
			ItemID: pq.ItemId,
			Title:  pq.Title,
			Body:   pq.Body,
		}
		for _, q := range pq.Questions {
			var choices []string
			for _, c := range q.Choices {
				choices = append(choices, c.Label)
			}
			item.Questions = append(item.Questions, PendingQuestionField{
				Header:      q.Header,
				Question:    q.Question,
				Choices:     choices,
				MultiSelect: q.MultiSelect,
				Optional:    q.Optional,
			})
		}
		for _, o := range pq.Options {
			item.Options = append(item.Options, PendingOption{
				ID:    o.Id,
				Label: o.Label,
				Kind:  o.Kind.String(),
			})
		}
		out = append(out, item)
	}
	return out
}

func SessionStateString(s nodev1.SessionState) string {
	switch s {
	case nodev1.SessionState_SESSION_STATE_IDLE:
		return "idle"
	case nodev1.SessionState_SESSION_STATE_RUNNING:
		return "running"
	case nodev1.SessionState_SESSION_STATE_FAILED:
		return "failed"
	default:
		return "unknown"
	}
}

func TurnOutcomeString(o nodev1.TurnOutcome) string {
	switch o {
	case nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED:
		return "completed"
	case nodev1.TurnOutcome_TURN_OUTCOME_FAILED:
		return "failed"
	case nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED:
		return "interrupted"
	default:
		return "running"
	}
}

func WatchStateString(s nodev1.WatchRegistrationState) string {
	switch s {
	case nodev1.WatchRegistrationState_WATCH_REGISTRATION_STATE_WATCHING:
		return "watching"
	case nodev1.WatchRegistrationState_WATCH_REGISTRATION_STATE_ALREADY_TERMINAL:
		return "already_terminal"
	case nodev1.WatchRegistrationState_WATCH_REGISTRATION_STATE_ALREADY_NEEDS_INPUT:
		return "already_needs_input"
	default:
		return "unknown"
	}
}

func WatchOutcomeString(o nodev1.WatchOutcome) string {
	switch o {
	case nodev1.WatchOutcome_WATCH_OUTCOME_COMPLETED:
		return "completed"
	case nodev1.WatchOutcome_WATCH_OUTCOME_FAILED:
		return "failed"
	case nodev1.WatchOutcome_WATCH_OUTCOME_INTERRUPTED:
		return "interrupted"
	case nodev1.WatchOutcome_WATCH_OUTCOME_NEEDS_INPUT:
		return "needs_input"
	case nodev1.WatchOutcome_WATCH_OUTCOME_TIMED_OUT:
		return "timed_out"
	case nodev1.WatchOutcome_WATCH_OUTCOME_STALLED:
		return "stalled"
	case nodev1.WatchOutcome_WATCH_OUTCOME_INPUT_CLEARED:
		return "input_cleared"
	default:
		return ""
	}
}

func ConvertWatchRecord(nodeID string, w *nodev1.SessionWatch) WatchRecord {
	rec := WatchRecord{
		ID:            w.Id,
		NodeID:        nodeID,
		Session:       w.Session,
		NotifyNodeID:  w.NotifyNodeId,
		NotifySession: w.NotifySession,
		Status:        w.Status,
		Outcome:       WatchOutcomeString(w.Outcome),
		Note:          w.Note,
		LastError:     w.LastError,
		ArmedTurn:     w.ArmedTurn,
		Delivered:     w.Delivered,
	}
	if w.UndeliveredSince != nil {
		rec.UndeliveredSince = w.UndeliveredSince.AsTime().UTC().Format(time.RFC3339)
	}
	return rec
}

type FileListRequest struct {
	TargetNode      string `json:"targetNode,omitempty"`
	TargetWorkspace string `json:"targetWorkspace,omitempty"`
	Path            string `json:"path,omitempty"`
}

type FileEntry struct {
	Path       string `json:"path"`
	Directory  bool   `json:"directory,omitempty"`
	Size       int64  `json:"size,omitempty"`
	ModifyTime string `json:"modifyTime,omitempty"`
	Symlink    bool   `json:"symlink,omitempty"`
	Ignored    bool   `json:"ignored,omitempty"`
}

type FileListResponse struct {
	NodeID    string      `json:"nodeId"`
	Workspace string      `json:"workspace"`
	Directory string      `json:"directory"`
	Entries   []FileEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

type FileSearchRequest struct {
	TargetNode      string `json:"targetNode,omitempty"`
	TargetWorkspace string `json:"targetWorkspace,omitempty"`
	Query           string `json:"query"`
	Limit           int32  `json:"limit,omitempty"`
}

type FileSearchMatch struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory,omitempty"`
}

type FileSearchResponse struct {
	NodeID    string            `json:"nodeId"`
	Workspace string            `json:"workspace"`
	Matches   []FileSearchMatch `json:"matches"`
}

type FileReadRequest struct {
	TargetNode      string `json:"targetNode,omitempty"`
	TargetWorkspace string `json:"targetWorkspace,omitempty"`
	Path            string `json:"path"`
}

type FileReadResponse struct {
	NodeID    string `json:"nodeId"`
	Workspace string `json:"workspace"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	MimeType  string `json:"mimeType,omitempty"`
	Text      string `json:"text,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

type FilePullRequest struct {
	SourceNode      string `json:"sourceNode,omitempty"`
	SourceWorkspace string `json:"sourceWorkspace,omitempty"`
	SourcePath      string `json:"sourcePath"`
	DestPath        string `json:"destPath,omitempty"`
	Force           bool   `json:"force,omitempty"`

	// Filled by the originating node before forwarding across the hub bridge.
	CallerWorkspace string `json:"callerWorkspace,omitempty"`
	CallerSession   string `json:"callerSession,omitempty"`
}

type FilePushRequest struct {
	SourcePath      string `json:"sourcePath"`
	TargetNode      string `json:"targetNode,omitempty"`
	TargetWorkspace string `json:"targetWorkspace,omitempty"`
	DestPath        string `json:"destPath,omitempty"`
	Force           bool   `json:"force,omitempty"`

	// Filled by the originating node before forwarding across the hub bridge.
	CallerWorkspace string `json:"callerWorkspace,omitempty"`
	CallerSession   string `json:"callerSession,omitempty"`
}

type FileTransferResponse struct {
	Kind            string   `json:"kind"`
	SourceNode      string   `json:"sourceNode"`
	SourceWorkspace string   `json:"sourceWorkspace"`
	SourcePath      string   `json:"sourcePath"`
	TargetNode      string   `json:"targetNode"`
	TargetWorkspace string   `json:"targetWorkspace"`
	DestPath        string   `json:"destPath"`
	FilesCopied     int      `json:"filesCopied"`
	BytesCopied     int64    `json:"bytesCopied"`
	Paths           []string `json:"paths,omitempty"`
	TruncatedPaths  bool     `json:"truncatedPaths,omitempty"`
}
