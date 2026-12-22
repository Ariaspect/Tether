package session

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/driver"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	// activeWriteWindow flags a native transcript as actively written when
	// modified within the last few seconds so callers know a CLI may still run.
	activeWriteWindow = 3 * time.Second
	maxNativeLineSize = 16 << 20 // 16 MiB scanner cap for large JSONL entries
)

// DiscoverNative finds the conversations agent CLIs keep for the workspace:
// Claude Code's and Codex's transcripts, read from disk without starting
// anything, and the conversations of agents whose drivers tell them
// (driver.Importer), which runs those agents.
func (m *Manager) DiscoverNative(ctx context.Context, workspace string, allLocalCodex bool) ([]*nodev1.NativeSession, error) {
	var wsDir string
	if workspace != "" || !allLocalCodex {
		var err error
		wsDir, err = m.workspaces.Path(workspace)
		if err != nil && (!allLocalCodex || connect.CodeOf(err) != connect.CodeFailedPrecondition) {
			return nil, err
		}
	}
	imported := m.importedHandles()
	// The agents take a second or so to start; the transcripts are read meanwhile.
	var out []*nodev1.NativeSession
	read := make(chan struct{})
	go func() {
		defer close(read)
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			codexDir := wsDir
			if allLocalCodex {
				codexDir = ""
			}
			out = discoverCodexNative(ctx, codexHome(home), codexDir, imported)
			if wsDir != "" && ctx.Err() == nil {
				out = append(out, discoverClaudeNative(filepath.Join(home, ".claude", "projects"), canonicalDir(wsDir), imported)...)
			}
		}
	}()
	var kept []*nodev1.NativeSession
	var err error
	if wsDir != "" {
		kept, err = m.discoverKept(ctx, wsDir, imported)
	}
	<-read
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out = append(out, kept...)
	sortNative(out)
	return out, nil
}

// ImportNative imports (or refreshes when req.Refresh is true) a discovered
// native conversation into a resumable Tether session.
func (m *Manager) ImportNative(ctx context.Context, req *nodev1.ImportNativeSessionRequest) (*nodev1.Session, int32, error) {
	if req.CodexCloud {
		sess, err := m.importCloud(ctx, req)
		return sess, 0, err
	}
	agent := strings.TrimSpace(req.Agent)
	nativeID := strings.TrimSpace(req.NativeId)
	if nativeID == "" {
		return nil, 0, connect.NewError(connect.CodeInvalidArgument, l10n.T("No native session given to import"))
	}
	autoWorkspace := req.AutoWorkspace && agent == "codex"
	workspace := req.Workspace
	var wsDir string
	var err error
	if !autoWorkspace {
		wsDir, err = m.workspaces.Path(workspace)
		if err != nil {
			return nil, 0, err
		}
	}

	// Serialize imports so two clients selecting the same native conversation
	// can only register one Tether session for it.
	m.nativeImportMu.Lock()
	defer m.nativeImportMu.Unlock()
	imported := m.importedHandles()
	var (
		items   []*nodev1.Item
		native  *nodev1.NativeSession
		turns   codexRolloutTurns
		title   string
		updated *timestamppb.Timestamp
	)
	switch agent {
	case "claude", "codex":
		items, native, err = readTranscript(ctx, agent, wsDir, nativeID, imported, &turns)
		if err == nil {
			title, updated = native.Title, native.UpdateTime
		}
	default:
		items, title, updated, err = m.readKept(ctx, agent, wsDir, nativeID)
	}
	if err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if title == "" {
		title = agent + l10n.T(" native session")
	}

	// If already imported, either return existing or refresh its timeline when idle.
	if existingName, ok := imported[agent+":"+nativeID]; ok {
		sess, gerr := m.Get(existingName)
		if gerr != nil {
			return nil, 0, gerr
		}
		if !req.Refresh {
			return sess.snapshot(), int32(len(items)), nil
		}
		var added int32
		var snap *nodev1.Session
		if err := sess.do(ctx, func() error {
			if sess.data.State == nodev1.SessionState_SESSION_STATE_RUNNING {
				return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The session is running, so its native record can't be refreshed"))
			}
			if agent == "codex" {
				if sess.data.LocalCodexRollout != native.FilePath {
					sess.data.LocalCodexRollout = native.FilePath
					sess.publish()
				}
				added = sess.syncCodexRollout(items, turns)
			} else {
				added = sess.appendNativeItems(items)
			}
			snap = proto.Clone(sess.data).(*nodev1.Session)
			return nil
		}); err != nil {
			return nil, 0, err
		}
		return snap, added, nil
	}

	// Create a new resumable session bound to nativeID.
	a, err := m.agent(agent)
	if err != nil {
		return nil, 0, err
	}
	if autoWorkspace {
		registrar, ok := m.workspaces.(interface {
			EnsureLocalWorkspace(dir string) (string, error)
		})
		if !ok {
			return nil, 0, connect.NewError(connect.CodeUnimplemented, l10n.T("Automatic workspace registration is unavailable"))
		}
		workspace, err = registrar.EnsureLocalWorkspace(native.WorkspacePath)
		if err != nil {
			return nil, 0, err
		}
	}
	if agent != "codex" {
		title = trimTitle(title)
	}
	now := timestamppb.Now()
	if updated != nil {
		now = updated
	}
	newID := ids.New()
	data := &nodev1.Session{
		Name:       "sessions/" + newID,
		Workspace:  workspace,
		Agent:      agent,
		Model:      a.DefaultModel,
		Mode:       a.DefaultMode,
		Title:      title,
		State:      nodev1.SessionState_SESSION_STATE_IDLE,
		Rev:        uint64(len(items)),
		CreateTime: now,
		UpdateTime: now,
	}
	if agent == "codex" {
		data.LocalCodexRollout = native.FilePath
	}
	if err := m.store.PutSession(newID, data, nativeID); err != nil {
		return nil, 0, err
	}
	if err := m.store.PutItems(newID, items); err != nil {
		_ = m.store.DeleteSession(newID)
		return nil, 0, err
	}
	sess := newSession(m, data, nativeID, "", nil)
	sess.titleLocked = true
	m.mu.Lock()
	m.sessions[newID] = sess
	m.mu.Unlock()
	go sess.run()

	snap := proto.Clone(data).(*nodev1.Session)
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Session{Session: &nodev1.SessionChanged{Session: snap}}})
	return snap, int32(len(items)), nil
}

// readTranscript reads the selected native transcript and its discovery metadata.
func readTranscript(ctx context.Context, agent, wsDir, nativeID string, imported map[string]string, turns *codexRolloutTurns) ([]*nodev1.Item, *nodev1.NativeSession, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Can't find the home directory"))
	}
	var choices []*nodev1.NativeSession
	if agent == "codex" {
		choices = discoverCodexNative(ctx, codexHome(home), wsDir, imported)
	} else {
		choices = discoverClaudeNative(filepath.Join(home, ".claude", "projects"), canonicalDir(wsDir), imported)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var target *nodev1.NativeSession
	for _, c := range choices {
		if c.NativeId == nativeID {
			target = c
			break
		}
	}
	if target == nil {
		if wsDir == "" {
			return nil, nil, connect.Errorf(connect.CodeNotFound, l10n.T("Native Codex session %s not found on this node"), nativeID)
		}
		return nil, nil, connect.Errorf(connect.CodeNotFound, l10n.T("Native %s session %s not found in this workspace"), agent, nativeID)
	}
	var items []*nodev1.Item
	var title string
	if agent == "codex" {
		items, title, err = parseCodexTranscript(target.FilePath, turns)
		items = liveCodexItems(items, *turns)
	} else {
		items, title, err = parseClaudeTranscript(target.FilePath)
	}
	if err != nil {
		return nil, nil, connect.Errorf(connect.CodeInternal, l10n.T("Couldn't parse the native session record: %v"), err)
	}
	if agent == "codex" {
		target.Title = cmp.Or(target.Title, trimTitle(title))
	} else {
		target.Title = cmp.Or(title, target.Title)
	}
	return items, target, nil
}

// importer is the driver of an agent that tells the conversations it keeps.
type importer struct {
	id, title string
	driver.Importer
}

// importers are those of the agents a session can start now: installed
// and not turned off.
func (m *Manager) importers() []importer {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []importer
	for _, id := range m.order {
		imp, ok := m.drivers[id].(driver.Importer)
		if a, known := m.agents[id]; ok && known && a.UnavailableReason == "" {
			out = append(out, importer{id: id, title: a.Title, Importer: imp})
		}
	}
	return out
}

// conversations lists what imp keeps for dir. Agents may list those of
// other directories too, such as dir's parents.
func (imp importer) conversations(ctx context.Context, dir string) ([]driver.Conversation, error) {
	all, err := imp.Conversations(ctx, dir)
	if err != nil {
		return nil, connect.Errorf(connect.CodeUnavailable, l10n.T("Couldn't list %s's sessions: %v"), imp.title, err)
	}
	return slices.DeleteFunc(all, func(c driver.Conversation) bool { return !sameWorkspace(c.Cwd, dir) }), nil
}

// discoverKept asks all importers at once for the conversations of dir.
func (m *Manager) discoverKept(ctx context.Context, dir string, imported map[string]string) ([]*nodev1.NativeSession, error) {
	importers := m.importers()
	found := make([][]driver.Conversation, len(importers))
	errs := make([]error, len(importers))
	var wg sync.WaitGroup
	for i, imp := range importers {
		wg.Go(func() { found[i], errs[i] = imp.conversations(ctx, dir) })
	}
	wg.Wait()
	var out []*nodev1.NativeSession
	for i, imp := range importers {
		if errs[i] != nil {
			return nil, errs[i]
		}
		for _, c := range found[i] {
			name, already := imported[imp.id+":"+c.Handle]
			ns := &nodev1.NativeSession{
				Agent:           imp.id,
				NativeId:        c.Handle,
				WorkspacePath:   filepath.ToSlash(c.Cwd),
				Title:           trimTitle(c.Title),
				AlreadyImported: already,
				ImportedSession: name,
			}
			if !c.UpdateTime.IsZero() {
				ns.UpdateTime = timestamppb.New(c.UpdateTime)
			}
			out = append(out, ns)
		}
	}
	return out, nil
}

// readKept reads back a conversation an agent keeps for dir, as a timeline.
func (m *Manager) readKept(ctx context.Context, agent, dir, handle string) ([]*nodev1.Item, string, *timestamppb.Timestamp, error) {
	importers := m.importers()
	i := slices.IndexFunc(importers, func(imp importer) bool { return imp.id == agent })
	if i < 0 {
		return nil, "", nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Can't import %s's sessions"), agent)
	}
	imp := importers[i]
	convs, err := imp.conversations(ctx, dir)
	if err != nil {
		return nil, "", nil, err
	}
	j := slices.IndexFunc(convs, func(c driver.Conversation) bool { return c.Handle == handle })
	if j < 0 {
		return nil, "", nil, connect.Errorf(connect.CodeNotFound, l10n.T("%s session %s not found in this workspace"), imp.title, handle)
	}
	told, err := imp.Read(ctx, dir, handle)
	if err != nil {
		return nil, "", nil, connect.Errorf(connect.CodeUnavailable, l10n.T("Couldn't read %s's session: %v"), imp.title, err)
	}
	at := timestamppb.Now()
	if t := convs[j].UpdateTime; !t.IsZero() {
		at = timestamppb.New(t)
	}
	items := conversation(told, at)
	title := convs[j].Title
	if title == "" {
		if k := slices.IndexFunc(items, func(it *nodev1.Item) bool { return it.GetUser() != nil }); k >= 0 {
			title = items[k].GetUser().Text
		}
	}
	return items, title, at, nil
}

// conversation makes a timeline of the items an agent told of a
// conversation, all at one time: each user message opens a turn, which ends
// where the next one opens. The steps of a subagent go with its tool's turn.
func conversation(items []*nodev1.Item, at *timestamppb.Timestamp) []*nodev1.Item {
	var out []*nodev1.Item
	turnOf := make(map[string]string, len(items))
	turn := ""
	end := func() {
		if turn != "" {
			out = append(out, &nodev1.Item{
				Id:         "end-" + turn,
				Turn:       turn,
				CreateTime: at,
				Body:       &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{Outcome: nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED}},
			})
		}
	}
	for _, it := range items {
		if it.GetUser() != nil {
			end()
			turn = "imp-" + it.Id
		}
		it.Turn, it.CreateTime = turn, at
		if t, ok := turnOf[it.ParentToolId]; ok && it.ParentToolId != "" {
			it.Turn = t
		}
		turnOf[it.Id] = it.Turn
		out = append(out, it)
	}
	end()
	return out
}

func (m *Manager) importedHandles() map[string]string {
	m.mu.Lock()
	list := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.Unlock()
	out := make(map[string]string)
	for _, s := range list {
		var agent, handle, name string
		_ = s.look(context.Background(), func() error {
			agent, handle, name = s.data.Agent, s.handle, s.data.Name
			return nil
		})
		if handle != "" {
			out[agent+":"+handle] = name
		}
	}
	return out
}

// sortNative puts the conversations updated last first.
func sortNative(out []*nodev1.NativeSession) {
	slices.SortFunc(out, func(a, b *nodev1.NativeSession) int {
		at := a.GetUpdateTime().AsTime()
		bt := b.GetUpdateTime().AsTime()
		if bt.After(at) {
			return 1
		}
		if at.After(bt) {
			return -1
		}
		return strings.Compare(a.NativeId, b.NativeId)
	})
}

func canonicalDir(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}

func sameWorkspace(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return canonicalDir(a) == canonicalDir(b)
}

func discoverClaudeNative(projectsRoot, wantDir string, imported map[string]string) []*nodev1.NativeSession {
	dirs, err := os.ReadDir(projectsRoot)
	if err != nil {
		return nil
	}
	now := time.Now()
	var out []*nodev1.NativeSession
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		sub := filepath.Join(projectsRoot, d.Name())
		files, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			full := filepath.Join(sub, f.Name())
			info, err := f.Info()
			if err != nil || info.Size() == 0 {
				continue
			}
			meta := peekClaudeJSONL(full, wantDir)
			if meta.nativeID == "" {
				meta.nativeID = strings.TrimSuffix(f.Name(), ".jsonl")
			}
			if !sameWorkspace(meta.cwd, wantDir) {
				continue
			}
			if meta.turns == 0 {
				continue
			}
			impName, already := imported["claude:"+meta.nativeID]
			out = append(out, &nodev1.NativeSession{
				Agent:           "claude",
				NativeId:        meta.nativeID,
				WorkspacePath:   filepath.ToSlash(meta.cwd),
				Title:           trimTitle(meta.title),
				TurnCount:       int32(meta.turns),
				SizeBytes:       info.Size(),
				UpdateTime:      timestamppb.New(info.ModTime()),
				AlreadyImported: already,
				ImportedSession: impName,
				ActiveWrite:     now.Sub(info.ModTime()) < activeWriteWindow,
				FilePath:        filepath.ToSlash(full),
			})
		}
	}
	return out
}

func codexHome(home string) string {
	return cmp.Or(os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex"))
}

// Codex stores its Desktop display names separately from the rollout text.
func codexNativeTitles(home string) map[string]string {
	titles := make(map[string]string)
	_ = scanCompleteLines(filepath.Join(home, "session_index.jsonl"), every(func(line []byte) {
		var entry struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.ID != "" {
			titles[entry.ID] = strings.TrimSpace(entry.Name)
		}
	}))
	return titles
}

func discoverCodexNative(ctx context.Context, home, wantDir string, imported map[string]string) []*nodev1.NativeSession {
	now := time.Now()
	titles := codexNativeTitles(home)
	byID := make(map[string]*nodev1.NativeSession)
	_ = filepath.WalkDir(filepath.Join(home, "sessions"), func(path string, d os.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() == 0 {
			return nil
		}
		meta := peekCodexJSONL(path)
		if meta.nativeID == "" || meta.turns == 0 || !filepath.IsAbs(meta.cwd) || (wantDir != "" && !sameWorkspace(meta.cwd, wantDir)) {
			return nil
		}
		if existing := byID[meta.nativeID]; existing != nil && !info.ModTime().After(existing.UpdateTime.AsTime()) {
			return nil
		}
		impName, already := imported["codex:"+meta.nativeID]
		byID[meta.nativeID] = &nodev1.NativeSession{
			Agent:           "codex",
			NativeId:        meta.nativeID,
			WorkspacePath:   filepath.ToSlash(meta.cwd),
			Title:           cmp.Or(titles[meta.nativeID], trimTitle(meta.title)),
			TurnCount:       int32(meta.turns),
			SizeBytes:       info.Size(),
			UpdateTime:      timestamppb.New(info.ModTime()),
			AlreadyImported: already,
			ImportedSession: impName,
			ActiveWrite:     now.Sub(info.ModTime()) < activeWriteWindow,
			FilePath:        filepath.ToSlash(path),
		}
		return nil
	})
	out := make([]*nodev1.NativeSession, 0, len(byID))
	for _, found := range byID {
		out = append(out, found)
	}
	return out
}

type nativePeek struct {
	nativeID string
	cwd      string
	title    string
	turns    int
}

// scanCompleteLines calls fn with each line of the file until fn returns
// false. A line is fn's only during the call.
func scanCompleteLines(path string, fn func([]byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	var long []byte // a line longer than r's buffer
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			long = append(long[:0], line...)
			for err == bufio.ErrBufferFull {
				line, err = r.ReadSlice('\n')
				if len(long) <= maxNativeLineSize {
					long = append(long, line...)
				}
			}
			line = long
		}
		// Only parse lines terminated by '\n' or cleanly ending at EOF.
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && (err == nil || err == io.EOF) && len(trimmed) <= maxNativeLineSize && !fn(trimmed) {
			return nil
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// every makes fn, which reads all lines, a scanCompleteLines callback.
func every(fn func([]byte)) func([]byte) bool {
	return func(line []byte) bool {
		fn(line)
		return true
	}
}

// Lines of the user's in a Claude Code transcript: also those of tool
// results, which are most of a transcript and tell no turn.
var (
	claudeUserLine   = []byte(`"type":"user"`)
	claudeToolResult = []byte(`"type":"tool_result"`)
)

// peekClaudeJSONL reads what a list shows of a transcript: its id, cwd,
// title and turns. It stops at the cwd of a transcript of another directory
// than wantDir, and once it has the id and cwd it decodes only the lines
// that may be what the user said.
func peekClaudeJSONL(path, wantDir string) nativePeek {
	var out nativePeek
	_ = scanCompleteLines(path, func(line []byte) bool {
		if out.nativeID != "" && out.cwd != "" &&
			(!bytes.Contains(line, claudeUserLine) || bytes.Contains(line, claudeToolResult)) {
			return true
		}
		var rec struct {
			Type        string          `json:"type"`
			SessionID   string          `json:"sessionId"`
			Cwd         string          `json:"cwd"`
			IsMeta      bool            `json:"isMeta"`
			IsSidechain bool            `json:"isSidechain"`
			Message     json.RawMessage `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			return true
		}
		if out.nativeID == "" && rec.SessionID != "" {
			out.nativeID = rec.SessionID
		}
		if out.cwd == "" && rec.Cwd != "" {
			out.cwd = rec.Cwd
			if !sameWorkspace(out.cwd, wantDir) {
				return false
			}
		}
		if rec.Type == "user" && !rec.IsMeta {
			if txt := extractClaudeMessageText(rec.Message); txt != "" {
				out.turns++
				if out.title == "" {
					out.title = txt
				}
			}
		}
		return true
	})
	return out
}

// The lines of a Codex rollout a list reads: those with its id and cwd, and
// those that may be what the user said.
var codexListedLines = [][]byte{[]byte(`"type":"session_meta"`), []byte(`"type":"user_message"`), []byte(`"role":"user"`)}

// peekCodexJSONL reads what a list shows of a rollout: its id, cwd, title
// and turns. It decodes only the lines that tell them.
func peekCodexJSONL(path string) nativePeek {
	var out nativePeek
	_ = scanCompleteLines(path, func(line []byte) bool {
		if !slices.ContainsFunc(codexListedLines, func(token []byte) bool { return bytes.Contains(line, token) }) {
			return true
		}
		var rec struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		switch rec.Type {
		case "session_meta":
			var p struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(rec.Payload, &p) == nil {
				if p.ID != "" {
					out.nativeID = p.ID
				}
				if p.Cwd != "" {
					out.cwd = p.Cwd
				}
			}
		case "event_msg":
			var p struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(rec.Payload, &p) == nil && p.Type == "user_message" && strings.TrimSpace(p.Message) != "" {
				out.turns++
				if out.title == "" {
					out.title = p.Message
				}
			}
		case "response_item":
			if out.turns == 0 {
				var p struct {
					Type    string `json:"type"`
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				}
				if json.Unmarshal(rec.Payload, &p) == nil && p.Type == "message" && p.Role == "user" {
					for _, c := range p.Content {
						if txt := strings.TrimSpace(c.Text); txt != "" && !strings.HasPrefix(txt, "<environment_context>") {
							out.turns++
							if out.title == "" {
								out.title = txt
							}
							break
						}
					}
				}
			}
		}
		return true
	})
	return out
}

func parseClaudeTranscript(path string) ([]*nodev1.Item, string, error) {
	var (
		items []*nodev1.Item
		title string
		turn  string
		idx   int
	)
	closeTurn := func(ts *timestamppb.Timestamp) {
		if turn == "" {
			return
		}
		items = append(items, &nodev1.Item{
			Id:         "end-" + turn,
			Turn:       turn,
			CreateTime: ts,
			Body: &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{
				Outcome: nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED,
			}},
		})
		turn = ""
	}

	err := scanCompleteLines(path, every(func(line []byte) {
		var rec struct {
			Type        string          `json:"type"`
			UUID        string          `json:"uuid"`
			Timestamp   string          `json:"timestamp"`
			IsMeta      bool            `json:"isMeta"`
			IsSidechain bool            `json:"isSidechain"`
			Message     json.RawMessage `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			return
		}
		ts := parseRFC3339OrNow(rec.Timestamp)
		switch rec.Type {
		case "user":
			if rec.IsMeta {
				return
			}
			txt := extractClaudeMessageText(rec.Message)
			if txt == "" {
				return
			}
			closeTurn(ts)
			idx++
			turn = rec.UUID
			if turn == "" {
				turn = "imp-t" + string(rune('0'+idx%10)) + "-" + ids.New()
			}
			if title == "" {
				title = txt
			}
			items = append(items, &nodev1.Item{
				Id:         "imp-u-" + turn,
				Turn:       turn,
				CreateTime: ts,
				Body:       &nodev1.Item_User{User: &nodev1.UserMessage{Text: txt}},
			})
		case "assistant":
			if turn == "" {
				turn = "imp-a-" + rec.UUID
			}
			var msg struct {
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(rec.Message, &msg) != nil {
				return
			}
			var blocks []struct {
				Type     string          `json:"type"`
				ID       string          `json:"id"`
				Text     string          `json:"text"`
				Thinking string          `json:"thinking"`
				Name     string          `json:"name"`
				Input    json.RawMessage `json:"input"`
			}
			if json.Unmarshal(msg.Content, &blocks) == nil {
				for bi, b := range blocks {
					itemID := "imp-" + rec.UUID + "-" + b.Type + "-" + string(rune('0'+bi%10))
					if b.ID != "" {
						itemID = "imp-tool-" + b.ID
					}
					switch b.Type {
					case "text":
						if strings.TrimSpace(b.Text) != "" {
							items = append(items, &nodev1.Item{
								Id:         itemID,
								Turn:       turn,
								CreateTime: ts,
								Body:       &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: b.Text}},
							})
						}
					case "thinking":
						if strings.TrimSpace(b.Thinking) != "" {
							items = append(items, &nodev1.Item{
								Id:         itemID,
								Turn:       turn,
								CreateTime: ts,
								Body:       &nodev1.Item_Reasoning{Reasoning: &nodev1.Reasoning{Text: b.Thinking}},
							})
						}
					case "tool_use":
						items = append(items, &nodev1.Item{
							Id:         itemID,
							Turn:       turn,
							CreateTime: ts,
							Body: &nodev1.Item_Tool{Tool: &nodev1.ToolCall{
								Name:   b.Name,
								Title:  b.Name,
								Status: nodev1.ToolStatus_TOOL_STATUS_COMPLETED,
							}},
						})
					}
				}
			}
		}
	}))
	if err != nil {
		return nil, "", err
	}
	closeTurn(timestamppb.Now())
	return items, title, nil
}

type codexRolloutTurns struct {
	nativeIDs map[string]string // imported turn ID → Codex turn ID
	finished  map[string]bool   // Codex turn ID → terminal event exists
}

func parseCodexTranscript(path string, turns *codexRolloutTurns) ([]*nodev1.Item, string, error) {
	var (
		items      []*nodev1.Item
		title      string
		turn       string
		seq        int
		sawEvt     bool
		nativeTurn string
	)
	*turns = codexRolloutTurns{nativeIDs: make(map[string]string), finished: make(map[string]bool)}
	openTurn := func() {
		seq++
		turn = "imp-cx-" + itoa(seq)
		if nativeTurn != "" {
			turns.nativeIDs[turn] = nativeTurn
		}
	}
	closeTurn := func(ts *timestamppb.Timestamp) {
		if turn == "" {
			return
		}
		items = append(items, &nodev1.Item{
			Id:         "end-" + turn,
			Turn:       turn,
			CreateTime: ts,
			Body: &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{
				Outcome: nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED,
			}},
		})
		turn = ""
	}

	err := scanCompleteLines(path, every(func(line []byte) {
		var rec struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		ts := parseRFC3339OrNow(rec.Timestamp)
		switch rec.Type {
		case "event_msg":
			var p struct {
				Type    string `json:"type"`
				TurnID  string `json:"turn_id"`
				Message string `json:"message"`
				Text    string `json:"text"`
			}
			if json.Unmarshal(rec.Payload, &p) != nil {
				return
			}
			switch p.Type {
			case "task_started":
				nativeTurn = p.TurnID
			case "task_complete", "turn_aborted":
				turns.finished[p.TurnID] = true
			case "user_message":
				txt := strings.TrimSpace(p.Message)
				if txt == "" {
					return
				}
				sawEvt = true
				closeTurn(ts)
				openTurn()
				if title == "" {
					title = txt
				}
				items = append(items, &nodev1.Item{
					Id:         "imp-u-" + turn,
					Turn:       turn,
					CreateTime: ts,
					Body:       &nodev1.Item_User{User: &nodev1.UserMessage{Text: txt}},
				})
			case "agent_message":
				txt := strings.TrimSpace(p.Message)
				if txt == "" {
					txt = strings.TrimSpace(p.Text)
				}
				if txt == "" {
					return
				}
				sawEvt = true
				if turn == "" {
					openTurn()
				}
				seq++
				items = append(items, &nodev1.Item{
					Id:         "imp-a-" + itoa(seq),
					Turn:       turn,
					CreateTime: ts,
					Body:       &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: txt}},
				})
			case "agent_reasoning":
				txt := strings.TrimSpace(p.Text)
				if txt == "" {
					return
				}
				if turn == "" {
					openTurn()
				}
				seq++
				items = append(items, &nodev1.Item{
					Id:         "imp-r-" + itoa(seq),
					Turn:       turn,
					CreateTime: ts,
					Body:       &nodev1.Item_Reasoning{Reasoning: &nodev1.Reasoning{Text: txt}},
				})
			}
		case "response_item":
			var p struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Name    string `json:"name"`
				CallID  string `json:"call_id"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(rec.Payload, &p) != nil {
				return
			}
			switch p.Type {
			case "message":
				if sawEvt {
					return
				}
				var parts []string
				for _, c := range p.Content {
					if t := strings.TrimSpace(c.Text); t != "" && !strings.HasPrefix(t, "<environment_context>") {
						parts = append(parts, t)
					}
				}
				txt := strings.Join(parts, "\n")
				if txt == "" {
					return
				}
				if p.Role == "user" {
					closeTurn(ts)
					openTurn()
					if title == "" {
						title = txt
					}
					items = append(items, &nodev1.Item{
						Id:         "imp-u-" + turn,
						Turn:       turn,
						CreateTime: ts,
						Body:       &nodev1.Item_User{User: &nodev1.UserMessage{Text: txt}},
					})
				} else if p.Role == "assistant" {
					if turn == "" {
						openTurn()
					}
					seq++
					items = append(items, &nodev1.Item{
						Id:         "imp-a-" + itoa(seq),
						Turn:       turn,
						CreateTime: ts,
						Body:       &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: txt}},
					})
				}
			case "function_call", "custom_tool_call":
				if turn == "" {
					openTurn()
				}
				seq++
				id := "imp-tool-" + itoa(seq)
				if p.CallID != "" {
					id = "imp-tool-" + p.CallID
				}
				items = append(items, &nodev1.Item{
					Id:         id,
					Turn:       turn,
					CreateTime: ts,
					Body: &nodev1.Item_Tool{Tool: &nodev1.ToolCall{
						Name:   p.Name,
						Title:  p.Name,
						Status: nodev1.ToolStatus_TOOL_STATUS_COMPLETED,
					}},
				})
			}
		}
	}))
	if err != nil {
		return nil, "", err
	}
	closeTurn(timestamppb.Now())
	return items, title, nil
}

func extractClaudeMessageText(raw json.RawMessage) string {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return ""
	}
	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(msg.Content, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				parts = append(parts, strings.TrimSpace(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func parseRFC3339OrNow(raw string) *timestamppb.Timestamp {
	if raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return timestamppb.New(t)
		}
	}
	return timestamppb.Now()
}

func trimTitle(s string) string {
	s = strings.TrimSpace(strings.Split(s, "\n")[0])
	if utf8.RuneCountInString(s) > 64 {
		runes := []rune(s)
		return string(runes[:63]) + "…"
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
