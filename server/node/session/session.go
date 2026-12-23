package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/pricing"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/session/discussion"

	"github.com/kheesu/tether/server/internal/l10n"
)

var errStopped = connect.NewError(connect.CodeNotFound, "session was deleted")

type pendingSteerMsg struct {
	turnID   string
	text     string
	resolved []driver.Attachment
}

// command is what another goroutine has the session's own run: f, with the
// timeline in memory unless it does without (light).
type command struct {
	f     func() error
	light bool
	done  chan error
}

// timelineIdle is how long a session without an agent process keeps its
// timeline in memory after it was last asked for anything.
var timelineIdle = 5 * time.Minute

// agentIdle is how long a session out of a turn, with no task running, keeps
// its agent process after the agent last reported or the session was last
// asked for anything. The next message starts the agent again from its handle.
var agentIdle = 30 * time.Minute

// Session is one conversation. Its fields after mgr are owned by the run
// goroutine; every other goroutine goes through do.
type Session struct {
	mgr      *Manager
	id       string
	cmds     chan command
	quit     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once

	data           *nodev1.Session
	handle         string
	pendingContext string
	// forkFrom is the handle of the conversation this one branches off: until
	// the agent told a handle of its own, every start forks that one.
	forkFrom     string
	pinnedState  sessionPinState
	pendingSteer *pendingSteerMsg
	// items is the timeline and index where each of its items is in it. The
	// store holds the timeline too, so a session holds it only while it is
	// in use: both are nil while the session sleeps, see wake and sleep.
	items []*nodev1.Item
	index map[string]int
	// unsaved are the items streamed into since they were stored.
	unsaved map[string]bool
	// idle fires once the session was left alone for timelineIdle.
	idle *time.Timer
	// agentIdle fires once the agent process was left alone for agentIdle.
	agentIdle        *time.Timer
	driverToSession  map[string]string
	sessionToDriver  map[string]string
	conn             driver.Conn
	terminalClients  int
	nativeHandle     string
	lastLinkedHandle string // exact handle of the last successfully launched local terminal
	nativeMode       driver.NativeMode
	nativeExclusive  bool
	nativeHistory    *nativeHistoryState
	onDemandServer   bool
	reservedServer   bool // started solely for pending terminal launches
	turn             string
	turnIDBySeq      map[int64]string
	autoDeniedByTurn map[string]int
	turnStart        time.Time
	lastProgress     time.Time
	genStart         time.Time
	genElapsed       time.Duration
	interrupting     bool
	// restart tells Send to start the agent again before the next turn, as
	// settings it took need.
	restart bool
	// tasks are by the agent's own id.
	tasks    map[string]*nodev1.Task
	commands []*nodev1.SlashCommand
	// streamed holds the text streamed into items and not yet applied, in
	// the order the items were first streamed into; flushDue fires when it
	// is to be. See delta.
	streamed []*streamedText
	flushDue *time.Timer

	codexLookupDone  bool
	codexRolloutStat os.FileInfo

	// T3code-style automatic title generation state (owned by run goroutine).
	titleLocked      bool
	titleAutoRan     bool
	titleNeedsRefine bool
	titleGenSeq      uint64

	// internalPrompts holds Tether-hosted approval prompts (e.g. cross-machine
	// file writes) keyed by item id, owned by the run goroutine.
	internalPrompts map[string]chan string
}

// newSession makes the session of a stored conversation. It sleeps: its
// timeline stays in the store until something asks for it.
func newSession(m *Manager, data *nodev1.Session, handle, pendingContext string, tasks []*nodev1.Task) *Session {
	// A Claude bridge belongs to the old process and cannot survive a node restart.
	data.ClaudeRemoteControl = nil
	data.LocalCodexLive = false
	s := &Session{
		mgr:            m,
		id:             idOf(data.Name),
		cmds:           make(chan command),
		quit:           make(chan struct{}),
		stopped:        make(chan struct{}),
		data:           data,
		handle:         handle,
		pendingContext: pendingContext,
		tasks:          make(map[string]*nodev1.Task, len(tasks)),
		idle:           time.NewTimer(timelineIdle),
		agentIdle:      time.NewTimer(agentIdle),
	}
	for _, t := range tasks {
		s.tasks[taskID(t.Name)] = t
	}
	return s
}

// wake reads the timeline from the store unless the session holds it, and
// puts off forgetting it.
func (s *Session) wake() error {
	if s.index == nil {
		items, err := s.mgr.store.Items(s.id)
		if err != nil {
			return err
		}
		s.items, s.index = items, make(map[string]int, len(items))
		for i, it := range items {
			s.index[it.Id] = i
		}
		s.recoverCodexRollout()
	}
	s.idle.Reset(timelineIdle)
	s.agentIdle.Reset(agentIdle)
	return nil
}

// save stores the items streamed into since they were stored: text streams
// into the timeline in memory, and an item is stored when its agent reports
// it whole, which it does not for one it was interrupted in.
func (s *Session) save() {
	for id := range s.unsaved {
		// A rewind may have dropped the item since.
		if i, ok := s.index[id]; ok {
			s.mgr.persistItem(s.id, s.items[i])
		}
	}
	s.unsaved = nil
}

// sleep forgets the timeline, which the store holds.
func (s *Session) sleep() {
	s.save()
	s.items, s.index = nil, nil
}

// recover settles what a previous node process left running. It runs
// before the session's goroutine starts. Only a session that was in a turn
// or waited for an answer has anything in its timeline to settle; the
// others stay asleep.
func (s *Session) recover() error {
	s.endTasks()
	if s.data.TitleGenerating {
		s.data.TitleGenerating = false
		s.mgr.persistSession(s.id, s.data, s.handle)
	}
	running := s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING
	if s.data.CodexCloudThreadId != "" {
		if running || s.data.CodexCloudWaiting {
			s.data.CodexCloudWaiting = false
			s.setState(nodev1.SessionState_SESSION_STATE_IDLE, "")
		}
		return nil
	}
	if !running && !s.data.Attention {
		return nil
	}
	if err := s.wake(); err != nil {
		return err
	}
	s.cancelPrompts()
	if running {
		if s.data.Agent == DiscussionAgentID {
			s.settleDiscussionProgress()
		}
		if tid := s.lastUnclosedTurn(); tid != "" {
			s.turn = tid
			s.settleRunningTools(nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED)
			s.upsert(&nodev1.Item{
				Id: "end-" + tid,
				Body: &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{
					Outcome: nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED,
				}},
			})
			s.turn = ""
		}
		s.upsert(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, l10n.T("The node restarted; the previous turn was interrupted")))
		s.data.LastTurnOutcome = nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED
		s.setState(nodev1.SessionState_SESSION_STATE_IDLE, "")
	}
	return nil
}

// settleDiscussionProgress marks any non-terminal participant progress states
// left over from a crash/restart as skipped so UI progress cards never hang.
func (s *Session) settleDiscussionProgress() {
	for _, it := range s.items {
		prog := it.GetDiscussionProgress()
		if prog == nil {
			continue
		}
		dirty := false
		for _, pp := range prog.Participants {
			if pp.State == "running" || pp.State == "needs_input" || pp.State == "stalled" || pp.State == "waiting" {
				dirty = true
				break
			}
		}
		if !dirty {
			continue
		}
		cp := proto.Clone(it).(*nodev1.Item)
		for _, pp := range cp.GetDiscussionProgress().Participants {
			if pp.State == "running" || pp.State == "needs_input" || pp.State == "stalled" || pp.State == "waiting" {
				pp.State = "skipped"
			}
		}
		s.upsert(cp)
	}
}

// lastUnclosedTurn returns the turn id of the latest turn in s.items that has
// no TurnEnd item yet, or "" if every turn is already closed.
func (s *Session) lastUnclosedTurn() string {
	for i := len(s.items) - 1; i >= 0; i-- {
		tid, ok := turnOf(s.items[i])
		if !ok {
			continue
		}
		if _, closed := s.index["end-"+tid]; closed {
			return ""
		}
		return tid
	}
	return ""
}

func (s *Session) run() {
	defer close(s.stopped)
	var codexObserver *codexLocalObserver
	var codexPoll *time.Ticker
	var codexSync *time.Timer
	defer func() {
		if codexObserver != nil {
			codexObserver.cancel()
		}
		if codexPoll != nil {
			codexPoll.Stop()
		}
		if codexSync != nil {
			codexSync.Stop()
		}
	}()
	scheduleCodexSync := func() {
		if codexSync == nil {
			codexSync = time.NewTimer(codexLocalEventDelay)
		}
	}
	for {
		var nativeUpdates <-chan struct{}
		var nativeFallback, nativeSync <-chan time.Time
		watchCodex := s.data.LocalCodexRollout != "" && s.data.ArchiveTime == nil
		if watchCodex && codexObserver == nil {
			if watcher, ok := s.mgr.driver(s.data.Agent).(driver.LocalThreadWatcher); ok {
				codexObserver = startCodexLocalObserver(watcher, s.handle)
			}
		} else if !watchCodex && codexObserver != nil {
			codexObserver.cancel()
			codexObserver = nil
		}
		live := codexObserver != nil && codexObserver.live.Load()
		if s.data.LocalCodexLive != live {
			s.data.LocalCodexLive = live
			s.publish()
		}
		if codexObserver != nil {
			nativeUpdates = codexObserver.updates
		}
		if watchCodex && !live {
			if codexPoll == nil {
				codexPoll = time.NewTicker(codexLocalFallbackInterval)
			}
			nativeFallback = codexPoll.C
		} else if codexPoll != nil {
			codexPoll.Stop()
			codexPoll = nil
		}
		if codexSync != nil {
			if watchCodex {
				nativeSync = codexSync.C
			} else {
				codexSync.Stop()
				codexSync = nil
			}
		}
		var events <-chan driver.Event
		if s.conn != nil {
			events = s.conn.Events()
		}
		var due <-chan time.Time
		if s.flushDue != nil {
			due = s.flushDue.C
		}
		// An agent process reports into the timeline whenever it likes, so
		// only a session without one sleeps.
		var idle, agentIdled <-chan time.Time
		if s.index != nil && s.conn == nil && s.terminalClients == 0 && len(s.internalPrompts) == 0 {
			idle = s.idle.C
		}
		if s.conn != nil && s.terminalClients == 0 && s.data.CodexCloudThreadId == "" && !s.data.ClaudeRemoteControl.GetEnabled() && !s.data.ClaudeRemoteControl.GetPending() {
			agentIdled = s.agentIdle.C
		}
		select {
		case <-nativeUpdates:
			scheduleCodexSync()
		case <-nativeSync:
			codexSync = nil
			s.pollCodexRollout()
		case <-nativeFallback:
			s.pollCodexRollout()
		case c := <-s.cmds:
			s.flushStreamed()
			if !c.light {
				if err := s.wake(); err != nil {
					c.done <- err
					continue
				}
			}
			c.done <- c.f()
		case ev, ok := <-events:
			s.idle.Reset(timelineIdle)
			s.agentIdle.Reset(agentIdle)
			if !ok {
				s.flushStreamed()
				s.connExited()
				continue
			}
			if _, ok := ev.(driver.Delta); !ok {
				s.flushStreamed()
			}
			s.apply(ev)
			if _, ended := ev.(driver.TurnEnded); ended && watchCodex {
				scheduleCodexSync()
			}
		case <-due:
			s.flushStreamed()
		case <-idle:
			s.sleep()
		case <-agentIdled:
			if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING && !s.taskRunning() && len(s.internalPrompts) == 0 {
				s.closeConn()
				s.sleep()
			}
		case <-s.quit:
			s.cancelPrompts()
			if s.conn != nil {
				s.closeConn()
			}
			// What an agent streamed into a turn that ends here is stored
			// like that of a turn that ended.
			s.flushStreamed()
			s.save()
			return
		}
	}
}

func (s *Session) stop() {
	s.stopOnce.Do(func() { close(s.quit) })
	<-s.stopped
}

// do runs f on the session's goroutine, with the timeline in memory, and
// returns its error.
func (s *Session) do(ctx context.Context, f func() error) error {
	return s.ask(ctx, command{f: f})
}

// look is do without the timeline, for what concerns the session alone:
// listing the sessions or archiving one must not read its timeline.
func (s *Session) look(ctx context.Context, f func() error) error {
	return s.ask(ctx, command{f: f, light: true})
}

func (s *Session) ask(ctx context.Context, c command) error {
	c.done = make(chan error, 1)
	select {
	case s.cmds <- c:
	case <-s.stopped:
		return errStopped
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-c.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) snapshot() *nodev1.Session {
	out, _ := s.Snapshot(context.Background())
	return out
}

// Snapshot reads a light clone of Session metadata without waking a sleeping
// timeline, respecting ctx cancellation.
func (s *Session) Snapshot(ctx context.Context) (*nodev1.Session, error) {
	var out *nodev1.Session
	err := s.look(ctx, func() error {
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

type watchSnapshot struct {
	Title           string
	Agent           string
	State           nodev1.SessionState
	TurnSeq         int64
	LastTurnOutcome nodev1.TurnOutcome
	Attention       bool
	PendingPrompts  []*nodev1.PendingQuestionSummary
	LastProgress    time.Time
}

// watchView reads the fields needed by watch reconciliation without waking a
// sleeping session or cloning the full Session proto.
func (s *Session) watchView(ctx context.Context) (*watchSnapshot, error) {
	var out *watchSnapshot
	err := s.look(ctx, func() error {
		snap := &watchSnapshot{
			Title:           s.data.Title,
			Agent:           s.data.Agent,
			State:           s.data.State,
			TurnSeq:         s.data.TurnSeq,
			LastTurnOutcome: s.data.LastTurnOutcome,
			Attention:       s.data.Attention,
			LastProgress:    s.lastProgress,
		}
		if s.data.Attention && len(s.items) > 0 {
			snap.PendingPrompts = s.pendingQuestionSummariesLocked()
		}
		out = snap
		return nil
	})
	return out, err
}

func (s *Session) pendingQuestionSummariesLocked() []*nodev1.PendingQuestionSummary {
	var out []*nodev1.PendingQuestionSummary
	for _, it := range s.items {
		p := it.GetPrompt()
		if p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
			cp := proto.Clone(p).(*nodev1.Prompt)
			out = append(out, &nodev1.PendingQuestionSummary{
				ItemId:    it.Id,
				Kind:      cp.Kind,
				Title:     cp.Title,
				Body:      cp.Body,
				Questions: cp.Questions,
				Options:   cp.Options,
			})
		}
	}
	return out
}

// View returns the session and its whole timeline at one revision.
// View is the session's timeline: all of it, or with lastTurns > 0 the last
// that many turns, from the first item of the earliest on, without the
// items of earlier turns that came later (their subagents' steps).
func (s *Session) View(ctx context.Context, lastTurns int) (*nodev1.GetSessionViewResponse, error) {
	var view *nodev1.GetSessionViewResponse
	err := s.do(ctx, func() error {
		if s.data.CodexCloudThreadId != "" && s.conn == nil && s.data.ArchiveTime == nil {
			if err := s.startConn(ctx); err != nil {
				s.data.CodexCloudError = err.Error()
			}
		}
		view = &nodev1.GetSessionViewResponse{
			Session:  proto.Clone(s.data).(*nodev1.Session),
			Commands: cloneCommands(s.commands),
		}
		// The view leaves out the items of earlier turns: those before the
		// first of the last turns, and their subagents' later steps.
		items, earlier, left := s.items, map[string]bool{}, []*nodev1.Item(nil)
		if lastTurns > 0 {
			var turns []string
			first := map[string]int{}
			for i, it := range s.items {
				if t, ok := turnOf(it); ok {
					if _, seen := first[t]; !seen {
						first[t] = i
						turns = append(turns, t)
					}
				}
			}
			if cut := len(turns) - lastTurns; cut > 0 {
				for _, t := range turns[:cut] {
					earlier[t] = true
				}
				left = slices.Clone(s.items[:first[turns[cut]]])
				items = s.items[first[turns[cut]]:]
				view.EarlierTurns = int32(cut)
			}
		}
		for _, it := range items {
			if earlier[it.Turn] {
				left = append(left, it)
			} else {
				view.Items = append(view.Items, proto.Clone(it).(*nodev1.Item))
			}
		}
		if view.EarlierTurns > 0 {
			view.EarlierChanges = changeTotals(left)
		}
		return nil
	})
	return view, err
}

// changeTotals sums the file changes of the items' tool calls.
func changeTotals(items []*nodev1.Item) *nodev1.FileChangeTotals {
	t := &nodev1.FileChangeTotals{}
	for _, it := range items {
		for _, c := range it.GetTool().GetFileChanges().GetChanges() {
			t.Paths = append(slices.DeleteFunc(t.Paths, func(p string) bool { return p == c.Path }), c.Path)
			for line := range strings.SplitSeq(c.UnifiedDiff, "\n") {
				switch {
				case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
					t.Additions++
				case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
					t.Deletions++
				}
			}
		}
	}
	return t
}

func (s *Session) Send(ctx context.Context, text string, attachmentIDs []string) error {
	_, err := s.SendWithMode(ctx, text, attachmentIDs, nodev1.SendMode_SEND_MODE_UNSPECIFIED)
	return err
}

func (s *Session) SendWithMode(ctx context.Context, text string, attachmentIDs []string, mode nodev1.SendMode) (int64, error) {
	if text == "" && len(attachmentIDs) == 0 {
		return 0, connect.NewError(connect.CodeInvalidArgument, l10n.T("The message can't be empty"))
	}
	resolved, err := s.mgr.resolveAttachments(attachmentIDs)
	if err != nil {
		return 0, err
	}
	// The session has them from here on, sent or queued, and they go with it.
	if err := s.mgr.store.PutAttachments(s.id, attachmentIDs); err != nil {
		return 0, err
	}
	return s.sendTurnWithMode(ctx, text, resolved, nil, mode)
}

func (s *Session) sendResolved(ctx context.Context, text string, resolved []driver.Attachment) error {
	_, err := s.sendTurnWithMode(ctx, text, resolved, nil, nodev1.SendMode_SEND_MODE_UNSPECIFIED)
	return err
}

// SendWatchNotice starts a new turn carrying coalesced watch callbacks when
// the session is idle, or returns busy=true so the watcher retries later.
// Sessions whose conn implements driver.WatchReceiver (discussion rooms)
// consume callbacks directly while RUNNING without opening a new user turn.
func (s *Session) SendWatchNotice(ctx context.Context, callbacks []*nodev1.WatchCallback) (bool, error) {
	if len(callbacks) == 0 {
		return false, nil
	}
	var busy bool
	err := s.do(ctx, func() error {
		if s.data.Agent == DiscussionAgentID {
			if wr, ok := s.conn.(driver.WatchReceiver); ok {
				busy = wr.DeliverWatch(callbacks)
			}
			return nil
		}
		// WATCH_OUTCOME_INPUT_CLEARED is only meaningful to WatchReceiver
		// consumers; ordinary LLM sessions ignore it without starting a turn.
		var filtered []*nodev1.WatchCallback
		for _, cb := range callbacks {
			if cb.Outcome != nodev1.WatchOutcome_WATCH_OUTCOME_INPUT_CLEARED {
				filtered = append(filtered, cb)
			}
		}
		if len(filtered) == 0 {
			return nil
		}
		if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.pendingPrompt() || len(s.data.QueuedMessages) > 0 || s.pendingSteer != nil {
			busy = true
			return nil
		}
		return s.beginTurnLocked(ctx, FormatWatchNotice(filtered), nil, filtered, false)
	})
	return busy, err
}

// sendExclusiveTurn starts a brand-new turn and returns its newly incremented
// turn_seq, failing with CodeFailedPrecondition if the session is currently busy
// instead of queuing onto an existing turn.
func (s *Session) sendExclusiveTurn(ctx context.Context, text string, resolved []driver.Attachment, skipMentionRewrite bool) (int64, error) {
	var turnSeq int64
	err := s.do(ctx, func() error {
		if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.pendingPrompt() || len(s.data.QueuedMessages) > 0 || s.pendingSteer != nil {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The participant session is busy and can't take a new round"))
		}
		if err := s.beginTurnLocked(ctx, text, resolved, nil, skipMentionRewrite); err != nil {
			return err
		}
		turnSeq = s.data.TurnSeq
		return nil
	})
	if err != nil {
		return 0, err
	}
	return turnSeq, nil
}

func (s *Session) sendTurnWithMode(ctx context.Context, text string, resolved []driver.Attachment, callbacks []*nodev1.WatchCallback, mode nodev1.SendMode) (int64, error) {
	var turnSeq int64
	err := s.do(ctx, func() error {
		if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING {
			if err := s.beginTurnLocked(ctx, text, resolved, callbacks, false); err != nil {
				return err
			}
			turnSeq = s.data.TurnSeq
			return nil
		}
		if mode == nodev1.SendMode_SEND_MODE_STEER {
			err := s.steerLocked(text, resolved)
			if err == nil {
				turnSeq = s.data.TurnSeq
				return nil
			}
			if !errors.Is(err, driver.ErrSteerQueue) {
				return err
			}
			// Fall through to server-side queuing when mid-turn steer cannot be consumed.
		}
		// Enqueue on the server so all connected Web & Android clients stay synced.
		s.data.QueuedMessages = append(s.data.QueuedMessages, &nodev1.QueuedMessage{
			Id:          ids.New(),
			Text:        text,
			Attachments: protoAttachments(resolved),
			Mode:        nodev1.SendMode_SEND_MODE_QUEUE,
			CreateTime:  timestamppb.Now(),
		})
		s.publish()
		turnSeq = s.data.TurnSeq
		return nil
	})
	if err != nil {
		return 0, err
	}
	return turnSeq, nil
}

// UpdateQueued edits a queued message's text or promotes it to SEND_MODE_STEER.
func (s *Session) UpdateQueued(ctx context.Context, id string, text *string, mode nodev1.SendMode) (*nodev1.Session, error) {
	if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The queued message ID can't be empty"))
	}
	var out *nodev1.Session
	err := s.do(ctx, func() error {
		idx := slices.IndexFunc(s.data.QueuedMessages, func(q *nodev1.QueuedMessage) bool { return q.Id == id })
		if idx < 0 {
			return connect.Errorf(connect.CodeNotFound, "queued message %s not found", id)
		}
		q := s.data.QueuedMessages[idx]
		if text != nil {
			if strings.TrimSpace(*text) == "" && len(q.Attachments) == 0 {
				return connect.NewError(connect.CodeInvalidArgument, l10n.T("The message can't be empty"))
			}
			q.Text = *text
		}
		if mode == nodev1.SendMode_SEND_MODE_STEER {
			var attIDs []string
			for _, a := range q.Attachments {
				attIDs = append(attIDs, a.Id)
			}
			resolved, rerr := s.mgr.resolveAttachments(attIDs)
			if rerr != nil {
				return rerr
			}
			s.data.QueuedMessages = slices.Delete(s.data.QueuedMessages, idx, idx+1)
			s.publish()
			var serr error
			if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING {
				serr = s.steerLocked(q.Text, resolved)
				if errors.Is(serr, driver.ErrSteerQueue) {
					serr = connect.NewError(connect.CodeFailedPrecondition, l10n.T("This discussion stage doesn't take interjections yet; the message stays in the queue"))
				}
			} else {
				serr = s.beginTurnLocked(ctx, q.Text, resolved, nil, false)
			}
			if serr != nil {
				s.data.QueuedMessages = slices.Insert(s.data.QueuedMessages, idx, q)
				s.publish()
				return serr
			}
		} else {
			s.publish()
		}
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

// DeleteQueued removes a pending server-side queued message.
func (s *Session) DeleteQueued(ctx context.Context, id string) (*nodev1.Session, error) {
	if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The queued message ID can't be empty"))
	}
	var out *nodev1.Session
	err := s.do(ctx, func() error {
		idx := slices.IndexFunc(s.data.QueuedMessages, func(q *nodev1.QueuedMessage) bool { return q.Id == id })
		if idx < 0 {
			return connect.Errorf(connect.CodeNotFound, "queued message %s not found", id)
		}
		s.data.QueuedMessages = slices.Delete(s.data.QueuedMessages, idx, idx+1)
		s.publish()
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

// steerLocked performs 2-level mid-turn steering:
// 1. Native driver steering (Codex turn/steer, Claude priority="now") when supported.
// 2. Strict turnID-validated interrupt-and-resend fallback for drivers without native steering.
func (s *Session) steerLocked(text string, resolved []driver.Attachment) error {
	if s.data.CodexCloudThreadId != "" {
		if steerer, ok := s.conn.(driver.Steerer); ok {
			return steerer.Steer(driver.Input{Text: text, Attachments: resolved})
		}
		return driver.ErrSteerQueue
	}
	var (
		pinBlock    string
		pinnedItems []*nodev1.PinnedKnowledge
		nextPins    *sessionPinState
	)
	if s.data.Agent != DiscussionAgentID && !strings.HasPrefix(strings.TrimSpace(text), "/") {
		var err error
		pinBlock, pinnedItems, nextPins, err = s.preparePinsLocked()
		if err != nil {
			return err
		}
	}
	promptText := text
	if s.data.Agent != DiscussionAgentID {
		promptText = RewriteDelegationMentions(text, s.mgr.KnownAgents())
	}
	if pinBlock != "" {
		if promptText != "" {
			promptText = pinBlock + "\n\n" + promptText
		} else {
			promptText = pinBlock
		}
	}
	if steerer, ok := s.conn.(driver.Steerer); ok {
		if err := steerer.Steer(driver.Input{Text: promptText, Attachments: resolved}); err == nil {
			s.commitPinsLocked(nextPins)
			s.lastProgress = s.mgr.now()
			s.upsert(&nodev1.Item{Id: "user-" + ids.New(), Body: &nodev1.Item_User{User: &nodev1.UserMessage{
				Text:        text,
				Attachments: protoAttachments(resolved),
				Pinned:      pinnedItems,
			}}})
			s.data.ArchiveTime = nil
			s.changed()
			return nil
		} else if errors.Is(err, driver.ErrSteerQueue) || s.data.Agent == DiscussionAgentID {
			return err
		} else {
			slog.Warn("native steer unavailable, falling back to interrupt-and-resend", "session", s.id, "err", err)
		}
	}
	if s.conn == nil {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The agent process isn't running"))
	}
	s.lastProgress = s.mgr.now()
	s.pendingSteer = &pendingSteerMsg{
		turnID:   s.turn,
		text:     text,
		resolved: resolved,
	}
	s.interrupting = true
	return s.conn.Interrupt()
}

func protoAttachments(resolved []driver.Attachment) []*nodev1.Attachment {
	if len(resolved) == 0 {
		return nil
	}
	out := make([]*nodev1.Attachment, 0, len(resolved))
	for _, a := range resolved {
		out = append(out, &nodev1.Attachment{
			Id:       a.ID,
			Name:     a.Name,
			MimeType: a.MimeType,
			Size:     a.Size,
		})
	}
	return out
}

func (s *Session) beginTurnLocked(ctx context.Context, text string, resolved []driver.Attachment, callbacks []*nodev1.WatchCallback, skipMentionRewrite bool) error {
	if s.data.CodexCloudThreadId != "" {
		return s.sendCloud(ctx, driver.Input{Text: text, Attachments: resolved})
	}
	var (
		pinBlock    string
		pinnedItems []*nodev1.PinnedKnowledge
		nextPins    *sessionPinState
	)
	if len(callbacks) == 0 && s.data.Agent != DiscussionAgentID && !strings.HasPrefix(strings.TrimSpace(text), "/") {
		var err error
		pinBlock, pinnedItems, nextPins, err = s.preparePinsLocked()
		if err != nil {
			return err
		}
	}
	if s.nativeExclusive || (s.terminalClients > 0 && s.nativeHandle != s.handle) || (s.nativeMode == driver.NativeLive && s.conn == nil) {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Close the linked terminal before sending a message to this session"))
	}
	if err := s.beforeNativeSend(ctx); err != nil {
		return err
	}
	// Defer transport changes until the final client and any tasks have left.
	if s.conn != nil && (s.restart || s.onDemandServer) && s.nativeMode != driver.NativeLive && !s.nativeBusy() {
		s.closeConn()
	}
	if s.conn == nil {
		if err := s.startConn(ctx); err != nil {
			s.data.LastTurnOutcome = nodev1.TurnOutcome_TURN_OUTCOME_FAILED
			s.setState(nodev1.SessionState_SESSION_STATE_FAILED, err.Error())
			return connect.NewError(connect.CodeFailedPrecondition, err.Error())
		}
		s.restart = false
	}
	s.data.TurnSeq++
	s.turn, s.turnStart, s.lastProgress, s.genStart, s.genElapsed = ids.New(), time.Now(), s.mgr.now(), time.Time{}, 0
	if s.turnIDBySeq == nil {
		s.turnIDBySeq = make(map[int64]string)
	}
	s.turnIDBySeq[s.data.TurnSeq] = s.turn
	s.interrupting = false
	var pbAttachments []*nodev1.Attachment
	for _, a := range resolved {
		pbAttachments = append(pbAttachments, &nodev1.Attachment{
			Id:       a.ID,
			Name:     a.Name,
			MimeType: a.MimeType,
			Size:     a.Size,
		})
	}
	s.upsert(&nodev1.Item{Id: "user-" + ids.New(), Body: &nodev1.Item_User{User: &nodev1.UserMessage{
		Text:           text,
		Attachments:    pbAttachments,
		WatchCallbacks: callbacks,
		Pinned:         pinnedItems,
	}}})
	// Talking on brings an archived session back.
	s.data.ArchiveTime = nil

	promptText := text
	if len(callbacks) == 0 && s.data.Agent != DiscussionAgentID && !skipMentionRewrite {
		promptText = RewriteDelegationMentions(promptText, s.mgr.KnownAgents())
	}
	// Lazily prepend handoff context on the first non-slash user message;
	// UserMessage above keeps only the clean user text for UI replay.
	// Only clear pendingContext after Send succeeds so a failed turn never loses it.
	consumePending := s.pendingContext != "" && !strings.HasPrefix(strings.TrimSpace(text), "/")
	if consumePending {
		if promptText != "" {
			promptText = s.pendingContext + "\n\n" + promptText
		} else {
			promptText = s.pendingContext
		}
	}
	if pinBlock != "" {
		if promptText != "" {
			promptText = pinBlock + "\n\n" + promptText
		} else {
			promptText = pinBlock
		}
	}

	if r, dir := s.reviewTarget(); r != nil {
		r.OnTurnStart(ctx, s.data.Workspace, dir)
	}
	if err := s.conn.Send(driver.Input{Text: promptText, Attachments: resolved}); err != nil {
		s.data.LastTurnOutcome = nodev1.TurnOutcome_TURN_OUTCOME_FAILED
		s.setState(nodev1.SessionState_SESSION_STATE_FAILED, err.Error())
		return err
	}
	if consumePending {
		s.pendingContext = ""
		if err := s.mgr.store.PutPendingContext(s.id, ""); err != nil {
			slog.Error("clear pending handoff context", "session", s.id, "err", err)
		}
	}
	s.commitPinsLocked(nextPins)
	if !s.titleLocked && !s.titleAutoRan && len(callbacks) == 0 && !isSlashOnlyMessage(text) {
		s.titleAutoRan = true
		if strings.TrimSpace(s.data.Title) == "" || s.data.Title == "新会话" || s.data.Title == "New session" { // i18n-ignore: either language's default
			s.data.Title = titleFrom(text, resolved)
		}
		s.scheduleAutoTitleLocked(false, text, resolved, false)
	}
	s.setState(nodev1.SessionState_SESSION_STATE_RUNNING, "")
	return nil
}

// Summary returns structured turn summaries, latest result, and pending questions.
func (s *Session) Summary(ctx context.Context, req *nodev1.ReadSessionSummaryRequest) (*nodev1.ReadSessionSummaryResponse, error) {
	var out *nodev1.ReadSessionSummaryResponse
	err := s.do(ctx, func() error {
		turns := ExtractTurns(s.items)
		out = &nodev1.ReadSessionSummaryResponse{
			Session:    proto.Clone(s.data).(*nodev1.Session),
			TotalTurns: int32(len(turns)),
		}
		for i := len(turns) - 1; i >= 0; i-- {
			if strings.TrimSpace(turns[i].AssistantText) != "" {
				out.LatestResult = turns[i].AssistantText
				break
			}
		}
		out.PendingQuestions = s.pendingQuestionSummariesLocked()
		if req.IncludeMessages && len(turns) > 0 {
			from := int(req.FromTurn)
			to := int(req.ToTurn)
			if to <= 0 || to > len(turns) {
				to = len(turns)
			}
			if from <= 0 {
				from = max(1, to-9)
			}
			if from > to {
				from = to
			}
			if to-from+1 > 50 {
				from = to - 49
			}
			for _, t := range turns[from-1 : to] {
				out.Turns = append(out.Turns, &nodev1.TurnSummary{
					Index:         int32(t.Index),
					TurnId:        t.TurnID,
					Outcome:       t.Outcome,
					UserText:      t.UserText,
					AssistantText: t.AssistantText,
					Activities:    t.Activities,
				})
			}
		}
		return nil
	})
	return out, err
}

// readUsage returns a light clone of the session's current ContextUsage without
// waking a sleeping timeline.
func (s *Session) readUsage(ctx context.Context) (*nodev1.ContextUsage, error) {
	var out *nodev1.ContextUsage
	err := s.look(ctx, func() error {
		if s.data.Context != nil {
			out = proto.Clone(s.data.Context).(*nodev1.ContextUsage)
		}
		return nil
	})
	return out, err
}

// readTurnResult returns the exact AssistantText produced by the given turnSeq
// (never falling back to an earlier turn), plus session error and context usage.
func (s *Session) readTurnResult(ctx context.Context, turnSeq int64) (discussion.TurnResult, error) {
	var out discussion.TurnResult
	err := s.do(ctx, func() error {
		out.SessionError = s.data.Error
		if s.data.Context != nil {
			out.Context = proto.Clone(s.data.Context).(*nodev1.ContextUsage)
		}
		turns := ExtractTurns(s.items)
		if turnID := s.turnIDBySeq[turnSeq]; turnID != "" {
			out.AutoDenied = s.autoDeniedByTurn[turnID]
			for i := len(turns) - 1; i >= 0; i-- {
				if turns[i].TurnID == turnID {
					out.Text = turns[i].AssistantText
					return nil
				}
			}
			return nil
		}
		// After a restart where turnIDBySeq is empty, match only if turnSeq is the
		// latest recorded turn_seq on the session.
		if turnSeq > 0 && turnSeq == s.data.TurnSeq && len(turns) > 0 {
			last := turns[len(turns)-1]
			out.Text = last.AssistantText
			out.AutoDenied = s.autoDeniedByTurn[last.TurnID]
		}
		return nil
	})
	if err != nil {
		return discussion.TurnResult{}, err
	}
	return out, nil
}

func (s *Session) startConn(ctx context.Context) error {
	return s.startConnFor(ctx, false)
}

func (s *Session) startConnFor(ctx context.Context, terminal bool) error {
	// A new process cannot replace the endpoint still used by linked clients.
	if s.nativeMode == driver.NativeLive {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The agent could not provide a live terminal connection"))
	}
	if s.data.CodexCloudThreadId != "" {
		connector, err := s.mgr.cloudConnector()
		if err != nil {
			return err
		}
		conn, err := connector.ConnectCloud(s.handle)
		if err == nil {
			s.conn = conn
		}
		return err
	}
	if s.data.Agent == DiscussionAgentID {
		var existing []*nodev1.DiscussionEntry
		for _, it := range s.items {
			if e := it.GetDiscussion(); e != nil {
				existing = append(existing, e)
			}
		}
		conn, err := discussion.NewConn(discussion.Options{
			RoomSession:     s.data.Name,
			RoomTitle:       s.data.Title,
			Workspace:       s.data.Workspace,
			ParentHopCount:  s.data.GetParent().GetHopCount(),
			Config:          s.data.Discussion,
			ExistingEntries: existing,
			Backend:         &localDiscussionBackend{mgr: s.mgr},
			Clock:           s.mgr.now,
		})
		if err != nil {
			return err
		}
		s.driverToSession = nil
		s.sessionToDriver = nil
		s.conn = conn
		return nil
	}
	agent, err := s.mgr.agent(s.data.Agent)
	if err != nil {
		return err
	}
	remote, err := s.mgr.remote(s.data)
	if err != nil {
		return err
	}
	cwd := s.data.WorktreePath

	if remote != nil {
		cwd, err = s.mgr.scratchDir(s.data.Name)
		if err != nil {
			return err
		}
		if !agent.RemoteWorkspaces {
			return driver.ErrRemoteUnsupported
		}
		remote.Tools = append(remote.Tools, "--owner", s.data.Name)
		if s.data.ReadOnly {
			remote.Tools = append(remote.Tools, "--read-only")
		}
	} else if cwd == "" {
		cwd, err = s.mgr.workspaces.Path(s.data.Workspace)
		if err != nil {
			return err
		}
	}
	d := s.mgr.driver(s.data.Agent)
	policy := driver.NativePolicyFor(d, agent.Version)
	server := remote == nil && policy.Mode == driver.NativeLive && (terminal || policy.StartServer)
	conn, err := d.Start(ctx, driver.Spec{
		InteractiveServer: server,
		Cwd:               cwd,
		Resume:            cmp.Or(s.handle, s.forkFrom),
		StrictResume:      remote == nil && s.handle != "" && (terminal || s.handle == s.nativeHandle || s.handle == s.lastLinkedHandle),
		Fork:              s.handle == "" && s.forkFrom != "",
		ReadOnly:          s.data.ReadOnly,
		Settings:          effective(agent, settings(s.data)),
		Env:               s.mgr.sessionEnv(s.data.Name, int(s.data.GetParent().GetHopCount())),
		ExtraMCPServers:   s.mgr.extraMCP(),
		TrackNativeTurns:  s.data.LocalCodexRollout != "",
		UseSharedCodex:    s.data.LocalCodexLive,
		Remote:            remote,
	})
	if err != nil {
		return err
	}
	s.driverToSession = nil
	s.sessionToDriver = nil
	s.conn = conn
	s.onDemandServer = server && !policy.StartServer
	return nil
}

// closeConn stops the agent process and drops what it still reports.
func (s *Session) closeConn() {
	s.conn.Close()
	for range s.conn.Events() {
	}
	s.conn = nil
	s.reservedServer = false
	s.data.ClaudeRemoteControl = nil
	s.endTasks()
}

func settings(d *nodev1.Session) driver.Settings {
	return driver.Settings{Model: d.Model, Mode: d.Mode, Plan: d.Plan, Options: d.Options}
}

func sameSettings(a, b *nodev1.Session) bool {
	return a.Model == b.Model && a.Mode == b.Mode && a.Plan == b.Plan && maps.Equal(a.Options, b.Options)
}

func (s *Session) Interrupt(ctx context.Context) error {
	return s.do(ctx, func() error {
		if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("No conversation in progress"))
		}
		s.pendingSteer = nil
		s.interrupting = true
		return s.conn.Interrupt()
	})
}

// Answer settles a pending prompt. Questions are answered together, one
// answer each, with the prompt's ALLOW_ONCE option.
func (s *Session) Answer(ctx context.Context, itemID, option, text string, answers []*nodev1.QuestionAnswer) error {
	return s.do(ctx, func() error {
		i, ok := s.index[itemID]
		if !ok {
			return connect.Errorf(connect.CodeNotFound, "item %s not found", itemID)
		}
		prompt := s.items[i].GetPrompt()
		switch {
		case prompt == nil:
			return connect.Errorf(connect.CodeInvalidArgument, "item %s is not a prompt", itemID)
		case prompt.State != nodev1.PromptState_PROMPT_STATE_PENDING:
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This request was already handled"))
		}
		if option == "" {
			option = defaultAllowOption(prompt)
		}
		if !hasID(prompt.Options, option, (*nodev1.PromptOption).GetId) {
			return connect.Errorf(connect.CodeInvalidArgument, "prompt has no option %q", option)
		}
		answered := proto.Clone(s.items[i]).(*nodev1.Item)
		p := answered.GetPrompt()
		if answering(p, option) {
			if len(answers) != len(p.Questions) {
				return connect.Errorf(connect.CodeInvalidArgument, "%d questions need %d answers", len(p.Questions), len(answers))
			}
			for i, q := range p.Questions {
				q.Answer = answers[i].Answer
			}
		}
		if ch, ok := s.internalPrompts[itemID]; ok {
			delete(s.internalPrompts, itemID)
			s.lastProgress = s.mgr.now()
			p.State, p.AnswerOption, p.AnswerText = nodev1.PromptState_PROMPT_STATE_ANSWERED, option, text
			s.upsert(answered)
			if s.mgr.watches != nil {
				s.mgr.watches.trigger()
			}
			ch <- option
			return nil
		}
		forDriver := proto.Clone(answered).(*nodev1.Item)
		if origID, ok := s.sessionToDriver[itemID]; ok {
			forDriver.Id = origID
		}
		if s.conn == nil {
			p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
			s.upsert(answered)
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This request was already handled"))
		}
		if err := s.conn.Answer(forDriver, option, text); err != nil {
			if errors.Is(err, driver.ErrPromptNotPending) {
				p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
				s.upsert(answered)
				return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This request was already handled"))
			}
			return err
		}
		s.lastProgress = s.mgr.now()
		p.State, p.AnswerOption, p.AnswerText = nodev1.PromptState_PROMPT_STATE_ANSWERED, option, text
		s.upsert(answered)
		if s.mgr.watches != nil {
			s.mgr.watches.trigger()
		}
		return nil
	})
}

// defaultAllowOption resolves the prompt's primary ALLOW_ONCE option id (e.g.
// "allow" on Claude, "answer"/"accept" on Codex, agent-specific IDs on ACP).
func defaultAllowOption(p *nodev1.Prompt) string {
	for _, o := range p.Options {
		if o.Kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE {
			return o.Id
		}
	}
	if len(p.Options) > 0 {
		return p.Options[0].Id
	}
	return ""
}

// answering tells whether option answers the prompt's questions.
func answering(p *nodev1.Prompt, option string) bool {
	for _, o := range p.Options {
		if o.Id == option {
			return len(p.Questions) > 0 && o.Kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE
		}
	}
	return false
}

// replyTimeout bounds how long the session waits for the agent to answer a
// request: to take settings, to stop a task, to tell its output.
const replyTimeout = 15 * time.Second

// Update changes the fields that are set; an empty option value clears the
// option. A running agent must take the new settings first, which Update
// waits for off the session's goroutine so that the agent's events keep
// flowing meanwhile. Pinning and archiving are the node's alone and leave
// the conversation's update time.
func (s *Session) Update(ctx context.Context, req *nodev1.UpdateSessionRequest) (*nodev1.Session, error) {
	if s.data.CodexCloudThreadId != "" {
		return s.updateCloud(ctx, req)
	}
	var nextPins []string
	if req.KnowledgePins != nil {
		nextPins = dedupPinNames(req.KnowledgePins.Names)
		if k := s.mgr.getKnowledge(); k != nil {
			if err := k.ValidatePins(s.data.Workspace, nextPins); err != nil {
				return nil, err
			}
		}
	}
	if s.data.Agent == DiscussionAgentID {
		if req.Model != nil || req.Mode != nil || req.Plan != nil || len(req.Options) > 0 {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Discussion rooms can't change model or mode"))
		}
		var out *nodev1.Session
		err := s.look(ctx, func() error {
			if req.Title != nil {
				s.data.Title = *req.Title
				s.titleLocked = true
				s.titleNeedsRefine = false
				s.titleGenSeq++
				s.data.TitleGenerating = false
			}
			if req.Pinned != nil {
				s.data.Pinned = *req.Pinned
			}
			if req.KnowledgePins != nil {
				s.data.KnowledgePins = nextPins
			}
			if req.Archived != nil {
				s.data.ArchiveTime = nil
				if *req.Archived {
					s.data.ArchiveTime = timestamppb.Now()
					if s.terminalClients == 0 && !s.nativeBusy() {
						if s.conn != nil {
							s.closeConn()
						}
						s.sleep()
					}
				}
			}
			if req.Title != nil {
				s.changed()
			} else {
				s.publish()
			}
			out = proto.Clone(s.data).(*nodev1.Session)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if req.Archived != nil && *req.Archived && out.State != nodev1.SessionState_SESSION_STATE_RUNNING {
			if err := s.mgr.archiveDiscussionParticipants(ctx, out.Name, out.Discussion); err != nil {
				return out, err
			}
		}
		return out, nil
	}
	agent, err := s.mgr.agent(s.data.Agent)
	if err != nil {
		return nil, err
	}
	var from string // the model the change starts from
	var next *nodev1.Session
	var applied <-chan error
	err = s.look(ctx, func() error {
		from = s.data.Model
		next = withChanges(s.data, agent, from, req)
		if s.data.ReadOnly && req.Mode != nil && isWriteOrAutoMode(agent, next.Mode) {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Read-only sessions can't switch to a writable or auto-approve mode"))
		}
		if err := validate(agent, settings(s.data), settings(next)); err != nil {
			return err
		}
		if s.conn != nil && !sameSettings(s.data, next) {
			applied = s.conn.Apply(effective(agent, settings(next)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var restart bool
	if applied != nil {
		refused, err := await(ctx, applied, l10n.T("The agent didn't confirm the new settings"))
		if err != nil {
			return nil, err
		}
		if restart = errors.Is(refused, driver.ErrRestart); refused != nil && !restart {
			return nil, refused
		}
	}
	var out *nodev1.Session
	err = s.look(ctx, func() error {
		s.restart = s.restart || restart
		// Applied again on top of what the agent reported while it applied,
		// which may already be the new model.
		next = withChanges(s.data, agent, from, req)
		if req.Archived != nil && *req.Archived && (s.data.ClaudeRemoteControl.GetEnabled() || s.data.ClaudeRemoteControl.GetPending()) && s.conn != nil {
			if err := s.conn.(driver.ClaudeRemoteController).SetRemoteControl(false, ""); err != nil {
				return err
			}
		}
		s.data.Title, s.data.Model, s.data.Mode = next.Title, next.Model, next.Mode
		s.data.Plan, s.data.Options = next.Plan, next.Options
		s.data.Pinned, s.data.ArchiveTime, s.data.KnowledgePins = next.Pinned, next.ArchiveTime, next.KnowledgePins
		if req.Title != nil {
			// Manual rename always takes precedence over in-flight or future auto-naming.
			s.titleLocked = true
			s.titleNeedsRefine = false
			s.titleGenSeq++
			s.data.TitleGenerating = false
		}
		if req.Archived != nil && *req.Archived && s.terminalClients == 0 && !s.nativeBusy() {
			if s.conn != nil {
				s.closeConn()
			}
			s.sleep()
		}
		if talks(req) {
			s.changed()
		} else {
			s.publish()
		}
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

// talks tells whether the request changes the conversation, not only where
// clients list it.
func talks(req *nodev1.UpdateSessionRequest) bool {
	return req.Title != nil || req.Model != nil || req.Mode != nil || req.Plan != nil || len(req.Options) > 0
}

// withChanges returns a copy of data with the fields that are set. A model
// other than from keeps only the options it has too.
func withChanges(data *nodev1.Session, agent *nodev1.Agent, from string, req *nodev1.UpdateSessionRequest) *nodev1.Session {
	next := proto.Clone(data).(*nodev1.Session)
	if req.Title != nil {
		next.Title = *req.Title
	}
	if req.Model != nil && *req.Model != from {
		next.Model = *req.Model
		next.Options = prune(agent, next.Model, next.Options)
	}
	if req.Mode != nil {
		next.Mode = *req.Mode
	}
	if req.Plan != nil {
		next.Plan = *req.Plan
	}
	if req.Pinned != nil {
		next.Pinned = *req.Pinned
	}
	if req.KnowledgePins != nil {
		next.KnowledgePins = dedupPinNames(req.KnowledgePins.Names)
	}
	if req.Archived != nil {
		next.ArchiveTime = nil
		if *req.Archived {
			next.ArchiveTime = timestamppb.Now()
		}
	}
	for id, v := range req.Options {
		if v == "" {
			delete(next.Options, id)
			continue
		}
		if next.Options == nil {
			next.Options = make(map[string]string)
		}
		next.Options[id] = v
	}
	return next
}

// await waits for the agent's reply, at most replyTimeout; what says what
// is missing when it does not come.
func await[T any](ctx context.Context, reply <-chan T, what string) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, replyTimeout)
	defer cancel()
	select {
	case v := <-reply:
		return v, nil
	case <-ctx.Done():
		var none T
		return none, fmt.Errorf(l10n.T("%s: %w"), what, ctx.Err())
	}
}

func (s *Session) flushGenBurst() {
	if !s.genStart.IsZero() {
		s.genElapsed += time.Since(s.genStart)
		s.genStart = time.Time{}
	}
}

func (s *Session) apply(ev driver.Event) {
	switch ev := ev.(type) {
	case driver.NativeTurnStarted:
		// A CLI turn (including /compact) may start without a Tether Send.
		if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING {
			s.beginExternalTurn()
		} else if s.data.LocalCodexRollout != "" {
			s.noteNativeCodexTurn(ev.ID)
		}
	case driver.ExternalUserMessage:
		s.recordExternalUser(ev)
	case driver.ClaudeRemoteControl:
		s.data.ClaudeRemoteControl = ev.State
		s.changed()
	case driver.CloudHistory:
		s.syncCloud(ev)
	case driver.CloudStatus:
		if s.data.CodexCloudError != ev.Error {
			s.data.CodexCloudError = ev.Error
			s.publish()
		}
	case driver.Upsert:
		if ev.Item.ParentToolId == "" {
			switch {
			case ev.Item.GetText().GetStreaming() || ev.Item.GetReasoning().GetStreaming():
				if s.genStart.IsZero() {
					s.genStart = time.Now()
				}
			case ev.Item.GetText() != nil || ev.Item.GetReasoning() != nil || ev.Item.GetTool() != nil || ev.Item.GetPrompt() != nil:
				s.flushGenBurst()
			}
		}
		s.upsertFromDriver(ev.Item)
	case driver.Delta:
		itemID := ev.Item
		if mapped, ok := s.driverToSession[itemID]; ok {
			itemID = mapped
		}
		if i, ok := s.index[itemID]; ok && s.items[i].ParentToolId == "" && (s.items[i].GetText() != nil || s.items[i].GetReasoning() != nil) {
			if s.genStart.IsZero() {
				s.genStart = time.Now()
			}
		}
		s.delta(itemID, ev.Text)
	case driver.Handle:
		s.handle = ev.Value
		s.mgr.persistSession(s.id, s.data, s.handle)
	case driver.TurnEnded:
		s.turnEnded(ev.Err, ev.Usage, ev.UnconsumedSteers)
	case driver.Catalog:
		s.mgr.learn(s.data.Agent, ev)
	case driver.Selection:
		if s.selected(ev) {
			s.changed()
		}
	case driver.Context:
		usage := s.usage()
		usage.UsedTokens, usage.WindowTokens = ev.UsedTokens, ev.WindowTokens
		usage.Categories, usage.CompactThreshold = ev.Categories, ev.CompactThreshold
		s.changed()
	case driver.TaskUpdate:
		s.taskUpdated(ev.Task)
	case driver.Commands:
		s.commandsChanged(ev.List)
	case driver.DiscussionConfigUpdate:
		s.data.Discussion = proto.Clone(ev.Config).(*nodev1.DiscussionConfig)
		s.changed()
	case driver.RateLimits:
		if rl := s.mgr.getRateLimits(); rl != nil {
			rl.Observe(s.data.Agent, ev.Limits)
		}
	}
}

// selected takes what the agent says the conversation runs with and tells
// whether that changed anything.
func (s *Session) selected(sel driver.Selection) bool {
	before := proto.Clone(s.data)
	d := s.data
	d.Model = firstNonEmpty(sel.Model, d.Model)
	d.ResolvedModel = firstNonEmpty(sel.ResolvedModel, d.ResolvedModel)
	d.Mode = firstNonEmpty(sel.Mode, d.Mode)
	if sel.Plan != nil {
		d.Plan = *sel.Plan
	}
	if len(sel.Options) > 0 {
		if d.Options == nil {
			d.Options = make(map[string]string)
		}
		maps.Copy(d.Options, sel.Options)
	}
	return !proto.Equal(before, d)
}

// usage returns the session's context usage, which older sessions lack.
func (s *Session) usage() *nodev1.ContextUsage {
	if s.data.Context == nil {
		s.data.Context = new(nodev1.ContextUsage)
	}
	return s.data.Context
}

// turnEnded closes the turn with a TurnEnd item. A failed turn also gets a
// notice that carries the error.
func (s *Session) turnEnded(err error, usage driver.Usage, unconsumedSteers []string) {
	s.save()
	s.cancelPrompts()
	s.driverToSession = nil
	s.sessionToDriver = nil
	elapsed := time.Since(s.turnStart)
	model := firstNonEmpty(s.data.ResolvedModel, s.data.Model)
	cost := usage.CostUSD
	if cost == 0 && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
		cost = pricing.EstimateUSD(model, usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens, nil)
	}
	s.flushGenBurst()
	genDur := usage.GenerationDuration
	if genDur <= 0 && s.genElapsed > 0 {
		genDur = s.genElapsed
	}
	if genDur <= 0 {
		genDur = elapsed
	}
	var tps float64
	if usage.OutputTokens > 0 && genDur >= 50*time.Millisecond {
		tps = float64(usage.OutputTokens) / genDur.Seconds()
	}

	end := &nodev1.TurnEnd{
		Outcome:            nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED,
		Duration:           durationpb.New(elapsed),
		InputTokens:        usage.InputTokens,
		OutputTokens:       usage.OutputTokens,
		CostUsd:            cost,
		CacheReadTokens:    usage.CacheReadTokens,
		CacheWriteTokens:   usage.CacheWriteTokens,
		OutputTokensPerSec: tps,
	}
	state, errMsg := nodev1.SessionState_SESSION_STATE_IDLE, ""
	switch {
	case s.interrupting:
		end.Outcome = nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED
	case err != nil:
		end.Outcome = nodev1.TurnOutcome_TURN_OUTCOME_FAILED
		state, errMsg = nodev1.SessionState_SESSION_STATE_FAILED, err.Error()
		s.upsert(notice(nodev1.NoticeLevel_NOTICE_LEVEL_ERROR, errMsg))
	}
	s.settleRunningTools(end.Outcome)
	s.upsert(&nodev1.Item{Id: "end-" + s.turn, Body: &nodev1.Item_TurnEnd{TurnEnd: end}})
	ctxUsage := s.usage()
	ctxUsage.CostUsd += cost
	ctxUsage.CacheReadTokens += usage.CacheReadTokens
	ctxUsage.CacheWriteTokens += usage.CacheWriteTokens
	ctxUsage.TotalInputTokens += usage.InputTokens
	ctxUsage.TotalOutputTokens += usage.OutputTokens
	if tps > 0 {
		ctxUsage.LastTokensPerSec = tps
	}
	if s.data.Agent != DiscussionAgentID && (usage.InputTokens > 0 || usage.OutputTokens > 0 || cost > 0) {
		now := time.Now()
		rec := &nodev1.UsageRecord{
			Id:                 s.id + "-" + s.turn,
			Session:            s.data.Name,
			Agent:              s.data.Agent,
			Model:              model,
			InputTokens:        usage.InputTokens,
			OutputTokens:       usage.OutputTokens,
			CacheReadTokens:    usage.CacheReadTokens,
			CacheWriteTokens:   usage.CacheWriteTokens,
			CostUsd:            cost,
			DurationMs:         elapsed.Milliseconds(),
			OutputTokensPerSec: tps,
			CreateTime:         timestamppb.New(now),
		}
		if perr := s.mgr.store.PutUsage(rec.Id, s.id, rec.Agent, now.UnixMilli(), rec); perr != nil {
			slog.Error("persist usage record", "session", s.id, "err", perr)
		}
	}
	endedTurn := s.turn
	s.data.LastTurnOutcome = end.Outcome
	if r, dir := s.reviewTarget(); r != nil {
		r.OnTurnEnd(s.data.Workspace, dir)
	}
	if rl := s.mgr.getRateLimits(); rl != nil && s.data.Agent != DiscussionAgentID {
		rl.OnTurnEnd(s.data.Agent)
	}
	var limit *nodev1.UsageLimit
	if lim, ok := errors.AsType[*driver.UsageLimitError](err); ok && state == nodev1.SessionState_SESSION_STATE_FAILED {
		limit = &nodev1.UsageLimit{}
		if !lim.Reset.IsZero() {
			limit.ResetTime = timestamppb.New(lim.Reset)
		}
	}
	s.setStateLimited(state, errMsg, limit)
	s.interrupting = false
	s.genStart = time.Time{}
	s.genElapsed = 0

	// T3code-style Turn-1 refinement pass when the opening message was too vague.
	if end.Outcome == nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED && s.titleNeedsRefine && !s.titleLocked {
		s.titleNeedsRefine = false
		if transcript := FormatConversationForTitle(ExtractTurns(s.items), titleInitialContextCap); transcript != "" {
			s.scheduleAutoTitleLocked(true, transcript, nil, true)
		}
	}

	// Priority 1: strict turnID-checked fallback steer queued by Interrupt-and-Resend.
	if ps := s.pendingSteer; ps != nil && ps.turnID == endedTurn {
		s.pendingSteer = nil
		if serr := s.beginTurnLocked(context.Background(), ps.text, ps.resolved, nil, false); serr != nil {
			slog.Warn("launch steered turn after interrupt", "session", s.id, "err", serr)
		} else {
			return
		}
	} else if s.pendingSteer != nil {
		s.pendingSteer = nil
	}

	if len(unconsumedSteers) > 0 {
		requeued := make([]*nodev1.QueuedMessage, len(unconsumedSteers))
		for i, text := range unconsumedSteers {
			requeued[i] = &nodev1.QueuedMessage{
				Id:         ids.New(),
				Text:       text,
				Mode:       nodev1.SendMode_SEND_MODE_QUEUE,
				CreateTime: timestamppb.Now(),
			}
		}
		s.data.QueuedMessages = append(requeued, s.data.QueuedMessages...)
		s.publish()
	}

	// Priority 2: auto-drain server-side queue after a clean COMPLETED turn.
	if end.Outcome == nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED && s.drainQueued() {
		return
	}

	if s.mgr.watches != nil {
		s.mgr.watches.OnTurnEnded()
	}
	if s.data.Agent == DiscussionAgentID && s.conn != nil {
		s.closeConn()
	}
}

func (s *Session) drainQueued() bool {
	if len(s.data.QueuedMessages) == 0 {
		return false
	}
	q := s.data.QueuedMessages[0]
	s.data.QueuedMessages = s.data.QueuedMessages[1:]
	s.publish()
	var attIDs []string
	for _, a := range q.Attachments {
		attIDs = append(attIDs, a.Id)
	}
	resolved, err := s.mgr.resolveAttachments(attIDs)
	if err == nil {
		err = s.beginTurnLocked(context.Background(), q.Text, resolved, nil, false)
	}
	if err == nil {
		return true
	}
	s.data.QueuedMessages = append([]*nodev1.QueuedMessage{q}, s.data.QueuedMessages...)
	s.publish()
	slog.Warn("send queued message", "session", s.id, "err", err)
	return false
}

// connExited handles the agent process ending. It is started again on the
// next message, resuming the conversation by its handle.
func (s *Session) taskRunning() bool {
	for _, t := range s.tasks {
		if t.State == nodev1.TaskState_TASK_STATE_RUNNING {
			return true
		}
	}
	return false
}

func (s *Session) connExited() {
	err := s.conn.Err()
	s.conn = nil
	s.reservedServer = false
	if s.data.ClaudeRemoteControl != nil {
		s.data.ClaudeRemoteControl = nil
		s.changed()
	}
	s.endTasks()
	if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING {
		if err != nil {
			slog.Warn("agent exited", "session", s.id, "err", err)
		}
		return
	}
	msg := l10n.T("The agent process exited")
	if err != nil {
		msg += l10n.T(": ") + err.Error()
	}
	s.turnEnded(errors.New(msg), driver.Usage{}, nil)
}

// RequestApproval posts a Tether-hosted approval prompt in the session
// timeline and blocks until the user answers it, the turn/session is canceled,
// or ctx ends. It returns true when the user chose "allow".
func (s *Session) RequestApproval(ctx context.Context, title, body string) (bool, error) {
	itemID := "tether-prompt-" + ids.New()
	ch := make(chan string, 1)
	err := s.do(ctx, func() error {
		if s.internalPrompts == nil {
			s.internalPrompts = make(map[string]chan string)
		}
		s.internalPrompts[itemID] = ch
		s.lastProgress = s.mgr.now()
		s.upsert(&nodev1.Item{
			Id:         itemID,
			Turn:       s.turn,
			CreateTime: timestamppb.New(s.mgr.now()),
			Body: &nodev1.Item_Prompt{Prompt: &nodev1.Prompt{
				Kind:  nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL,
				State: nodev1.PromptState_PROMPT_STATE_PENDING,
				Title: title,
				Body:  body,
				Options: []*nodev1.PromptOption{
					{Id: "allow", Label: l10n.T("Allow"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE},
					{Id: "deny", Label: l10n.T("Deny"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
				},
			}},
		})
		return nil
	})
	if err != nil {
		return false, err
	}
	select {
	case opt, ok := <-ch:
		if !ok {
			return false, connect.NewError(connect.CodeCanceled, l10n.T("Approval request was canceled"))
		}
		return opt == "allow", nil
	case <-ctx.Done():
		_ = s.cancelInternalPrompt(itemID)
		return false, ctx.Err()
	}
}

func (s *Session) cancelInternalPrompt(itemID string) error {
	return s.do(context.Background(), func() error {
		ch, ok := s.internalPrompts[itemID]
		if !ok {
			return nil
		}
		delete(s.internalPrompts, itemID)
		close(ch)
		if i, exists := s.index[itemID]; exists {
			if p := s.items[i].GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
				canceled := proto.Clone(s.items[i]).(*nodev1.Item)
				canceled.GetPrompt().State = nodev1.PromptState_PROMPT_STATE_CANCELED
				s.upsert(canceled)
			}
		}
		return nil
	})
}

func (s *Session) cancelPrompts() {
	for id, ch := range s.internalPrompts {
		close(ch)
		delete(s.internalPrompts, id)
	}
	for _, it := range s.items {
		if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
			canceled := proto.Clone(it).(*nodev1.Item)
			canceled.GetPrompt().State = nodev1.PromptState_PROMPT_STATE_CANCELED
			s.upsert(canceled)
		}
	}
}

// settleRunningTools closes tool items left RUNNING in the ending turn when it
// was interrupted or failed, leaving tools bound to still-running Tasks alone.
func (s *Session) settleRunningTools(outcome nodev1.TurnOutcome) {
	var settled nodev1.ToolStatus
	switch outcome {
	case nodev1.TurnOutcome_TURN_OUTCOME_INTERRUPTED:
		settled = nodev1.ToolStatus_TOOL_STATUS_CANCELED
	case nodev1.TurnOutcome_TURN_OUTCOME_FAILED:
		settled = nodev1.ToolStatus_TOOL_STATUS_FAILED
	default:
		return
	}
	// Tasks without a tool item (workflows) hold no item open.
	runningTaskTools := make(map[string]bool)
	for _, t := range s.tasks {
		if t.State == nodev1.TaskState_TASK_STATE_RUNNING && t.ToolItem != "" {
			runningTaskTools[t.ToolItem] = true
		}
	}
	for _, it := range s.items {
		if it.Turn != s.turn || it.GetTool().GetStatus() != nodev1.ToolStatus_TOOL_STATUS_RUNNING ||
			runningTaskTools[it.Id] || runningTaskTools[it.ParentToolId] {
			continue
		}
		cp := proto.Clone(it).(*nodev1.Item)
		cp.GetTool().Status = settled
		s.upsert(cp)
	}
}

// upsertFromDriver guards against a driver subprocess reusing an item ID from
// an earlier turn (e.g. JSON-RPC request id "perm-1" after a restart). Without
// remapping, upsert would overwrite the old turn's item in place and bury a
// live pending approval inside an old collapsed turn.
func (s *Session) upsertFromDriver(it *nodev1.Item) {
	s.lastProgress = s.mgr.now()
	slashPaths(it)
	origID := it.Id
	if it.ParentToolId != "" {
		if mappedParent, ok := s.driverToSession[it.ParentToolId]; ok {
			cp := proto.Clone(it).(*nodev1.Item)
			cp.ParentToolId = mappedParent
			it = cp
		}
	}
	if mapped, ok := s.driverToSession[it.Id]; ok {
		cp := proto.Clone(it).(*nodev1.Item)
		cp.Id = mapped
		it = cp
	} else if i, exists := s.index[it.Id]; exists && s.turn != "" && s.items[i].Turn != s.turn {
		// Background subagent tasks and their child trace items legitimately keep
		// updating after the spawning turn has completed, so update them in place.
		sameSubagentChild := it.ParentToolId != "" && s.items[i].ParentToolId == it.ParentToolId
		sameTaskTool := it.GetTool().GetKind() == nodev1.ToolKind_TOOL_KIND_TASK && s.items[i].GetTool().GetKind() == nodev1.ToolKind_TOOL_KIND_TASK
		if !sameSubagentChild && !sameTaskTool {
			freshID := origID + "-" + ids.New()[:8]
			if s.driverToSession == nil {
				s.driverToSession = make(map[string]string)
				s.sessionToDriver = make(map[string]string)
			}
			s.driverToSession[origID] = freshID
			s.sessionToDriver[freshID] = origID
			cp := proto.Clone(it).(*nodev1.Item)
			cp.Id = freshID
			it = cp
		}
	}
	if s.data.ReadOnly && s.conn != nil {
		if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
			it = s.handleReadOnlyPromptLocked(it, origID)
		}
	}
	s.upsert(it)
	if t := it.GetTool(); t != nil && t.Status == nodev1.ToolStatus_TOOL_STATUS_COMPLETED && len(t.GetFileChanges().GetChanges()) > 0 {
		if r, dir := s.reviewTarget(); r != nil {
			r.NotifyFileChange(s.data.Workspace, dir)
		}
	}
}

// reviewTarget returns the node's reviewer and the workspace directory when
// this session participates in workspace review (v1 skips sessions with their
// own worktree and discussion rooms).
func (s *Session) reviewTarget() (Reviewer, string) {
	if s.data.WorktreePath != "" || s.data.Agent == DiscussionAgentID {
		return nil, ""
	}
	r := s.mgr.getReviewer()
	if r == nil {
		return nil, ""
	}
	dir, err := s.mgr.workspaces.Path(s.data.Workspace)
	if loc, ok := s.mgr.workspaces.(Locator); ok {
		// The reviewer reaches a workspace on another machine too.
		_, dir, err = loc.Location(s.data.Workspace)
	}
	if err != nil {
		return nil, ""
	}
	return r, dir
}

func (s *Session) handleReadOnlyPromptLocked(it *nodev1.Item, driverID string) *nodev1.Item {
	p := it.GetPrompt()
	var linkedTool *nodev1.ToolCall
	if p.ToolItem != "" {
		toolID := p.ToolItem
		if mapped, ok := s.driverToSession[toolID]; ok {
			toolID = mapped
		}
		if idx, ok := s.index[toolID]; ok {
			linkedTool = s.items[idx].GetTool()
		}
	}
	decision := evaluateReadOnlyPrompt(p, linkedTool)
	if decision.action == readOnlyPassThrough {
		return it
	}
	forDriver := proto.Clone(it).(*nodev1.Item)
	forDriver.Id = driverID
	err := s.conn.Answer(forDriver, decision.optionID, decision.reason)
	answered := proto.Clone(it).(*nodev1.Item)
	ap := answered.GetPrompt()
	if err != nil {
		if errors.Is(err, driver.ErrPromptNotPending) {
			ap.State = nodev1.PromptState_PROMPT_STATE_CANCELED
			return answered
		}
		slog.Warn("read-only auto-answer failed", "session", s.id, "item", it.Id, "err", err)
		return it
	}
	ap.State = nodev1.PromptState_PROMPT_STATE_ANSWERED
	ap.AnswerOption = decision.optionID
	ap.AnswerText = decision.reason
	if decision.action == readOnlyDeny && s.turn != "" {
		if s.autoDeniedByTurn == nil {
			s.autoDeniedByTurn = make(map[string]int)
		}
		s.autoDeniedByTurn[s.turn]++
	}
	return answered
}

// RecordDelegation appends a completed TASK tool item pointing at a delegated
// child session to the session's current turn.
func (s *Session) RecordDelegation(ctx context.Context, childNodeID, childSession, title, agent, model, prompt string) error {
	return s.do(ctx, func() error {
		s.upsert(&nodev1.Item{
			Id: "del-" + ids.New(),
			Body: &nodev1.Item_Tool{Tool: &nodev1.ToolCall{
				Name:   "delegate",
				Kind:   nodev1.ToolKind_TOOL_KIND_TASK,
				Title:  title,
				Status: nodev1.ToolStatus_TOOL_STATUS_COMPLETED,
				Detail: &nodev1.ToolCall_Subagent{Subagent: &nodev1.SubagentDetail{
					NodeId:       childNodeID,
					Session:      childSession,
					SubagentType: agent,
					Model:        model,
					Prompt:       prompt,
					Background:   true,
				}},
			}},
		})
		return nil
	})
}

// upsert puts the item into the timeline, keeping its place and creation
// time when it replaces one, and publishes the change.
func (s *Session) upsert(it *nodev1.Item) {
	i, exists := s.index[it.Id]
	if exists {
		if prev, cur := s.items[i].GetReasoning(), it.GetReasoning(); prev != nil && prev.Streaming && cur != nil && !cur.Streaming && cur.Duration == nil {
			cur.Duration = durationpb.New(s.mgr.now().Sub(s.items[i].CreateTime.AsTime()))
		}
		it.Turn, it.CreateTime = s.items[i].Turn, s.items[i].CreateTime
		s.items[i] = it
	} else {
		if s.data.CodexCloudThreadId == "" || it.Turn == "" {
			turn := s.turn
			if it.ParentToolId != "" {
				if pi, ok := s.index[it.ParentToolId]; ok && s.items[pi].Turn != "" {
					turn = s.items[pi].Turn
				}
			}
			it.Turn, it.CreateTime = turn, timestamppb.New(s.mgr.now())
		}
		i = len(s.items)
		s.index[it.Id] = i
		s.items = append(s.items, it)
	}
	s.mgr.persistItem(s.id, it)
	delete(s.unsaved, it.Id)
	s.data.Rev++
	s.mgr.publish(&nodev1.Event{Kind: &nodev1.Event_Items{Items: &nodev1.ItemsChanged{
		Session: s.data.Name,
		Rev:     s.data.Rev,
		Upsert:  []*nodev1.Item{proto.Clone(it).(*nodev1.Item)},
	}}})
	if attention := s.pendingPrompt(); attention != s.data.Attention {
		s.data.Attention = attention
		s.changed()
	}
	if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING && s.mgr.watches != nil {
		s.mgr.watches.OnQuestionPending()
	}
}

// streamWindow is how long text streamed into items gathers before it goes
// out: agents print a few characters at a time, often dozens at once, and
// each event costs every client a pass over the timeline.
const streamWindow = 50 * time.Millisecond

type streamedText struct {
	item, text string
}

// delta streams text into an item. The text gathers for streamWindow, or
// until anything else happens to the session, and then goes out as one
// event per item; until then neither the item nor the rev shows it, so a
// view taken meanwhile and the events after it agree.
func (s *Session) delta(itemID, text string) {
	if _, ok := s.index[itemID]; !ok {
		slog.Error("driver streamed into an unknown item", "session", s.id, "item", itemID)
		return
	}
	s.lastProgress = s.mgr.now()
	if s.flushDue == nil {
		s.flushDue = time.NewTimer(streamWindow)
	}
	for _, st := range s.streamed {
		if st.item == itemID {
			st.text += text
			return
		}
	}
	s.streamed = append(s.streamed, &streamedText{item: itemID, text: text})
}

// flushStreamed applies the text streamed since the last flush and
// publishes it.
func (s *Session) flushStreamed() {
	if s.flushDue == nil {
		return
	}
	s.flushDue.Stop()
	s.flushDue = nil
	if s.unsaved == nil {
		s.unsaved = make(map[string]bool)
	}
	for _, st := range s.streamed {
		s.unsaved[st.item] = true
		switch body := s.items[s.index[st.item]].Body.(type) {
		case *nodev1.Item_Text:
			body.Text.Text += st.text
		case *nodev1.Item_Reasoning:
			body.Reasoning.Text += st.text
		case *nodev1.Item_Tool:
			body.Tool.Output += st.text
		}
		s.data.Rev++
		s.mgr.publish(&nodev1.Event{Kind: &nodev1.Event_Delta{Delta: &nodev1.ItemDelta{
			Session: s.data.Name,
			Rev:     s.data.Rev,
			Item:    st.item,
			Text:    st.text,
		}}})
	}
	s.streamed = nil
}

func (s *Session) pendingPrompt() bool {
	for _, it := range s.items {
		if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
			return true
		}
	}
	return false
}

func (s *Session) setState(state nodev1.SessionState, errMsg string) {
	s.setStateLimited(state, errMsg, nil)
}

// setStateLimited is setState for a turn that failed on the account's usage
// limit, when limit is set.
func (s *Session) setStateLimited(state nodev1.SessionState, errMsg string, limit *nodev1.UsageLimit) {
	s.data.State, s.data.Error, s.data.UsageLimit = state, errMsg, limit
	if state == nodev1.SessionState_SESSION_STATE_RUNNING {
		s.data.TurnStartTime = timestamppb.New(s.turnStart)
	} else {
		s.data.TurnStartTime = nil
	}
	s.changed()
}

// changed records activity in the conversation, then persists and
// publishes the session.
func (s *Session) changed() {
	s.data.UpdateTime = timestamppb.Now()
	s.publish()
}

// publish persists the session and publishes it.
func (s *Session) publish() {
	s.mgr.persistSession(s.id, s.data, s.handle)
	s.mgr.publish(&nodev1.Event{Kind: &nodev1.Event_Session{Session: &nodev1.SessionChanged{
		Session: proto.Clone(s.data).(*nodev1.Session),
	}}})
}

func notice(level nodev1.NoticeLevel, text string) *nodev1.Item {
	return &nodev1.Item{
		Id:   "notice-" + ids.New(),
		Body: &nodev1.Item_Notice{Notice: &nodev1.Notice{Level: level, Text: text}},
	}
}

func (s *Session) sessionCwdLocked() string {
	if s.data.WorktreePath != "" {
		return s.data.WorktreePath
	}
	cwd, _ := s.mgr.workspaces.Path(s.data.Workspace)
	return cwd
}

// scheduleAutoTitleLocked launches asynchronous title generation (initial or
// Turn-1 refinement) off the session goroutine, guarded by titleGenSeq and
// titleLocked so manual renames are never overwritten.
func (s *Session) scheduleAutoTitleLocked(refinement bool, message string, attachments []driver.Attachment, publishNow bool) {
	disabled, instructions, gen := s.mgr.titleConfig()
	if disabled || gen == nil || !gen.Available() {
		return
	}
	s.titleGenSeq++
	seq := s.titleGenSeq
	cwd := s.sessionCwdLocked()
	projectTitle := ""
	if cwd != "" {
		projectTitle = filepath.Base(cwd)
	}
	req := TitleGenRequest{
		Cwd:           cwd,
		ProjectTitle:  projectTitle,
		AgentID:       s.data.Agent,
		Message:       message,
		PreviousTitle: s.data.Title,
		Instructions:  instructions,
		Attachments:   slices.Clone(attachments),
		Refinement:    refinement,
	}
	s.data.TitleGenerating = true
	if publishNow {
		s.publish()
	}

	s.mgr.probes.Go(func() {
		genCtx, cancel := context.WithCancel(s.mgr.probeCtx)
		defer cancel()
		stopWatch := make(chan struct{})
		defer close(stopWatch)
		go func() {
			select {
			case <-s.quit:
				cancel()
			case <-stopWatch:
			}
		}()

		res, err := gen.GenerateTitle(genCtx, req)
		if err != nil && genCtx.Err() == nil && !refinement && !errors.Is(err, errNoTitleProvider) && !isProviderRefusal(err.Error()) {
			// Single transient retry for initial auto-naming (matching t3code).
			res, err = gen.GenerateTitle(genCtx, req)
		}
		if err != nil {
			slog.Debug("auto session title skipped", "session", s.id, "refinement", refinement, "err", err)
		}

		applyCtx, applyCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer applyCancel()
		_ = s.do(applyCtx, func() error {
			if s.titleGenSeq != seq || s.titleLocked {
				return nil
			}
			s.data.TitleGenerating = false
			triggerImmediateRefine := false
			if err == nil {
				if res.Title != "" {
					s.data.Title = res.Title
				}
				if !refinement && res.NeedsRefinement {
					if s.data.State == nodev1.SessionState_SESSION_STATE_IDLE && len(ExtractTurns(s.items)) > 0 {
						triggerImmediateRefine = true
					} else {
						s.titleNeedsRefine = true
					}
				}
			}
			s.publish()
			if triggerImmediateRefine {
				if transcript := FormatConversationForTitle(ExtractTurns(s.items), titleInitialContextCap); transcript != "" {
					s.scheduleAutoTitleLocked(true, transcript, nil, true)
				}
			}
			return nil
		})
	})
}

// RegenerateTitle generates a fresh concise title from the session's
// conversation transcript and applies it unless manually superseded.
func (s *Session) RegenerateTitle(ctx context.Context) (*nodev1.Session, error) {
	_, instructions, gen := s.mgr.titleConfig()
	if gen == nil || !gen.Available() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoTitleProvider.Error())
	}

	var (
		seq uint64
		req TitleGenRequest
	)
	err := s.do(ctx, func() error {
		transcript := FormatConversationForTitle(ExtractTurns(s.items), titleRegenContextCap)
		if transcript == "" {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The session has no conversation to summarize yet"))
		}
		cwd := s.sessionCwdLocked()
		projectTitle := ""
		if cwd != "" {
			projectTitle = filepath.Base(cwd)
		}
		s.titleGenSeq++
		seq = s.titleGenSeq
		s.titleNeedsRefine = false
		s.data.TitleGenerating = true
		req = TitleGenRequest{
			Cwd:           cwd,
			ProjectTitle:  projectTitle,
			AgentID:       s.data.Agent,
			Message:       transcript,
			PreviousTitle: s.data.Title,
			Instructions:  instructions,
			Regenerate:    true,
		}
		s.publish()
		return nil
	})
	if err != nil {
		return nil, err
	}

	genCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-s.mgr.probeCtx.Done():
			cancel()
		case <-stopWatch:
		}
	}()

	res, genErr := gen.GenerateTitle(genCtx, req)

	var out *nodev1.Session
	applyCtx, applyCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer applyCancel()
	doErr := s.do(applyCtx, func() error {
		if s.titleGenSeq == seq {
			s.data.TitleGenerating = false
			if genErr == nil && res.Title != "" {
				s.data.Title = res.Title
				s.titleLocked = true
			}
			s.publish()
		}
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	if genErr != nil {
		if errors.Is(genErr, errNoTitleProvider) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, genErr.Error())
		}
		return nil, connect.Errorf(connect.CodeInternal, l10n.T("Couldn't generate a title: %v"), genErr)
	}
	if doErr != nil {
		return nil, doErr
	}
	return out, nil
}

// slashPaths writes the paths an agent gave a tool call with forward slashes,
// as the node gives every path: on Windows an agent says C:\Users\me\a.go.
func slashPaths(it *nodev1.Item) {
	tool := it.GetTool()
	if shell := tool.GetShell(); shell != nil {
		shell.Cwd = filepath.ToSlash(shell.Cwd)
	}
	for _, change := range tool.GetFileChanges().GetChanges() {
		change.Path = filepath.ToSlash(change.Path)
	}
}
