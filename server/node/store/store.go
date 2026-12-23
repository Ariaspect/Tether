// Package store persists a node's workspaces, sessions, timeline items,
// tasks, agent catalogs and settings.
// Rows hold protobuf-encoded messages so the schema does not track fields.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
)

// migrations[v] brings a database from user_version v to v+1.
var migrations = []string{`
CREATE TABLE workspaces (
	id   TEXT PRIMARY KEY,
	data BLOB NOT NULL
);
CREATE TABLE sessions (
	id     TEXT PRIMARY KEY,
	data   BLOB NOT NULL,
	handle TEXT NOT NULL
);
CREATE TABLE items (
	session_id TEXT NOT NULL,
	id         TEXT NOT NULL,
	ord        INTEGER NOT NULL,
	data       BLOB NOT NULL,
	PRIMARY KEY (session_id, id)
);
CREATE INDEX items_by_order ON items (session_id, ord);
`, `
CREATE TABLE agent_catalogs (
	agent_id TEXT PRIMARY KEY,
	version  TEXT NOT NULL,
	data     BLOB NOT NULL
);
`, `
CREATE TABLE tasks (
	session_id TEXT NOT NULL,
	id         TEXT NOT NULL,
	end_time   INTEGER NOT NULL, -- unix nanoseconds, 0 while running; for pruning
	data       BLOB NOT NULL,
	PRIMARY KEY (session_id, id)
);
CREATE TABLE settings (
	key  TEXT PRIMARY KEY,
	data BLOB NOT NULL
);
`, `
ALTER TABLE sessions ADD COLUMN pending_context TEXT NOT NULL DEFAULT '';
CREATE TABLE watches (
	id         TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	data       BLOB NOT NULL
);
CREATE INDEX watches_by_session ON watches (session_id);
`, `
CREATE TABLE usage_records (
	id          TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL,
	agent       TEXT NOT NULL,
	create_time INTEGER NOT NULL,
	data        BLOB NOT NULL
);
CREATE INDEX usage_by_time ON usage_records (create_time);
`, `
CREATE TABLE terminals (
	id           TEXT PRIMARY KEY,
	workspace    TEXT NOT NULL,
	dir          TEXT NOT NULL,
	title        TEXT NOT NULL,
	agent        TEXT NOT NULL,
	script       TEXT NOT NULL,
	tmux_session TEXT NOT NULL,
	create_time  INTEGER NOT NULL
);
`, `
ALTER TABLE sessions ADD COLUMN fork_from TEXT NOT NULL DEFAULT '';
`, `
-- The attachments of a session's messages. A fork shares its source's.
CREATE TABLE attachments (
	id         TEXT NOT NULL,
	session_id TEXT NOT NULL,
	PRIMARY KEY (id, session_id)
);
CREATE INDEX attachments_by_session ON attachments (session_id);
`, `
CREATE INDEX usage_by_session ON usage_records (session_id);
`, `
-- The roster and settings of one value each, such as its root
-- (decentralization-spec S8.6).
CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value BLOB NOT NULL
);
CREATE TABLE roster_statements (
	id        BLOB PRIMARY KEY,
	body      BLOB NOT NULL,
	signer    BLOB NOT NULL,
	signature BLOB NOT NULL
);
`, `
CREATE TABLE review_baselines (
	dir         TEXT PRIMARY KEY,
	mode        TEXT NOT NULL,
	base_commit TEXT NOT NULL
);
CREATE TABLE review_overrides (
	dir      TEXT NOT NULL,
	path     TEXT NOT NULL,
	present  INTEGER NOT NULL,
	blob_sha TEXT NOT NULL,
	PRIMARY KEY (dir, path)
);
`, `
ALTER TABLE terminals ADD COLUMN shell TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE terminals ADD COLUMN docked INTEGER NOT NULL DEFAULT 0;
`, `
CREATE TABLE knowledge_notes (
	workspace TEXT NOT NULL,
	id        TEXT NOT NULL,
	data      BLOB NOT NULL,
	PRIMARY KEY (workspace, id)
);
CREATE TABLE knowledge_todos (
	workspace TEXT NOT NULL,
	id        TEXT NOT NULL,
	ord       INTEGER NOT NULL,
	data      BLOB NOT NULL,
	PRIMARY KEY (workspace, id)
);
CREATE INDEX knowledge_todos_by_order ON knowledge_todos (workspace, ord);
CREATE TABLE knowledge_plans (
	workspace   TEXT NOT NULL,
	id          TEXT NOT NULL,
	filename    TEXT NOT NULL,
	session     TEXT NOT NULL,
	create_time INTEGER NOT NULL,
	PRIMARY KEY (workspace, id)
);
ALTER TABLE sessions ADD COLUMN pinned_state TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE terminals ADD COLUMN session TEXT NOT NULL DEFAULT '';
`}

type Store struct {
	db *sql.DB
}

// Open opens the database at path, creating it on first use. A session
// commits every item of its timeline on its own, so commits do not wait for
// the disk (synchronous=NORMAL): the log is synced at checkpoints. A power
// failure may lose the last commits, which a crash of the node cannot, and
// neither leaves the database corrupt.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	switch {
	case version == len(migrations):
		return nil
	case version > len(migrations):
		return fmt.Errorf("the database is of schema %d, newer than this node's %d", version, len(migrations))
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, step := range migrations[version:] {
		if _, err := tx.Exec(step); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Workspaces() ([]*nodev1.Workspace, error) {
	rows, err := s.db.Query(`SELECT data FROM workspaces`)
	if err != nil {
		return nil, err
	}
	return collect(rows, func() *nodev1.Workspace { return new(nodev1.Workspace) })
}

func (s *Store) PutWorkspace(id string, w *nodev1.Workspace) error {
	data, err := proto.Marshal(w)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO workspaces (id, data) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, id, data)
	return err
}

func (s *Store) DeleteWorkspace(id string) error {
	ws := "workspaces/" + id
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM knowledge_notes WHERE workspace = ?`,
		`DELETE FROM knowledge_todos WHERE workspace = ?`,
		`DELETE FROM knowledge_plans WHERE workspace = ?`,
	} {
		if _, err := tx.Exec(stmt, ws); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM workspaces WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// StoredSession is a session with the agent's own handle for resuming it.
type StoredSession struct {
	Session        *nodev1.Session
	Handle         string
	PendingContext string
	// ForkFrom is the handle of the conversation the agent forks when it
	// starts without a Handle of its own.
	ForkFrom string
	// PinnedState is the JSON-encoded last attached knowledge pin hash and items.
	PinnedState string
}

func (s *Store) Sessions() ([]StoredSession, error) {
	rows, err := s.db.Query(`SELECT data, handle, pending_context, fork_from, pinned_state FROM sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredSession
	for rows.Next() {
		var data []byte
		var handle, pending, forkFrom, pinnedState string
		if err := rows.Scan(&data, &handle, &pending, &forkFrom, &pinnedState); err != nil {
			return nil, err
		}
		sess := new(nodev1.Session)
		if err := proto.Unmarshal(data, sess); err != nil {
			return nil, err
		}
		out = append(out, StoredSession{Session: sess, Handle: handle, PendingContext: pending, ForkFrom: forkFrom, PinnedState: pinnedState})
	}
	return out, rows.Err()
}

func (s *Store) PutSession(id string, sess *nodev1.Session, handle string) error {
	data, err := proto.Marshal(sess)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO sessions (id, data, handle) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data, handle = excluded.handle`, id, data, handle)
	return err
}

// PutPendingContext saves or clears the handoff context lazily prepended to a
// session's first non-slash user message.
func (s *Store) PutPendingContext(id, text string) error {
	_, err := s.db.Exec(`UPDATE sessions SET pending_context = ? WHERE id = ?`, text, id)
	return err
}

// PutForkFrom saves or clears the handle of the conversation a session forks
// when its agent first starts.
func (s *Store) PutForkFrom(id, handle string) error {
	_, err := s.db.Exec(`UPDATE sessions SET fork_from = ? WHERE id = ?`, handle, id)
	return err
}

// PutPinnedState saves the last attached knowledge pin digest and entries for a session.
func (s *Store) PutPinnedState(id, state string) error {
	_, err := s.db.Exec(`UPDATE sessions SET pinned_state = ? WHERE id = ?`, state, id)
	return err
}

// PutAttachments notes that messages of the session carry the attachments.
func (s *Store) PutAttachments(sessionID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO attachments (id, session_id) VALUES (?, ?)`, id, sessionID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ShareAttachments gives the session to the attachments of from, as a fork
// has the messages of its source.
func (s *Store) ShareAttachments(from, to string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO attachments (id, session_id) SELECT id, ?2 FROM attachments WHERE session_id = ?1`, from, to)
	return err
}

// OwnAttachments returns the session's attachments that no other session
// has: those to remove with it.
func (s *Store) OwnAttachments(sessionID string) ([]string, error) {
	return s.strings(`SELECT id FROM attachments WHERE session_id = ?1
		AND id NOT IN (SELECT id FROM attachments WHERE session_id <> ?1)`, sessionID)
}

// Attachments returns the attachments any session has.
func (s *Store) Attachments() ([]string, error) {
	return s.strings(`SELECT DISTINCT id FROM attachments`)
}

func (s *Store) strings(query string, args ...any) ([]string, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteSession removes the session and all data owned by it.
func (s *Store) DeleteSession(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM items WHERE session_id = ?`,
		`DELETE FROM tasks WHERE session_id = ?`,
		`DELETE FROM attachments WHERE session_id = ?`,
		`DELETE FROM usage_records WHERE session_id = ?`,
		`DELETE FROM sessions WHERE id = ?`,
	} {
		if _, err := tx.Exec(stmt, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Items returns the session's items in timeline order.
func (s *Store) Items(sessionID string) ([]*nodev1.Item, error) {
	rows, err := s.db.Query(`SELECT data FROM items WHERE session_id = ? ORDER BY ord`, sessionID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func() *nodev1.Item { return new(nodev1.Item) })
}

// PutItem replaces the item where it is in the session's timeline, or puts
// a new one after the last.
func (s *Store) PutItem(sessionID string, it *nodev1.Item) error {
	data, err := proto.Marshal(it)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO items (session_id, id, ord, data)
		VALUES (?1, ?2, (SELECT COALESCE(MAX(ord), -1) + 1 FROM items WHERE session_id = ?1), ?3)
		ON CONFLICT (session_id, id) DO UPDATE SET data = excluded.data`, sessionID, it.Id, data)
	return err
}

// PutItems stores a whole slice of timeline items in one transaction.
func (s *Store) PutItems(sessionID string, items []*nodev1.Item) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO items (session_id, id, ord, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id, id) DO UPDATE SET ord = excluded.ord, data = excluded.data`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, it := range items {
		data, err := proto.Marshal(it)
		if err != nil {
			return err
		}
		if _, err := stmt.Exec(sessionID, it.Id, i, data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteItems removes specific timeline item ids belonging to sessionID.
func (s *Store) DeleteItems(sessionID string, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`DELETE FROM items WHERE session_id = ? AND id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range itemIDs {
		if _, err := stmt.Exec(sessionID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// StoredTerminal holds persistent tmux-backed terminal metadata across daemon upgrades.
type StoredTerminal struct {
	ID          string
	Workspace   string
	Dir         string
	Title       string
	Agent       string
	Session     string
	Script      string
	Shell       string
	TmuxSession string
	CreateTime  int64 // unix nanos
	Docked      bool
}

func (s *Store) Terminals() ([]StoredTerminal, error) {
	rows, err := s.db.Query(`SELECT id, workspace, dir, title, agent, script, shell, tmux_session, create_time, docked, session FROM terminals ORDER BY create_time`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredTerminal
	for rows.Next() {
		var t StoredTerminal
		var docked int
		if err := rows.Scan(&t.ID, &t.Workspace, &t.Dir, &t.Title, &t.Agent, &t.Script, &t.Shell, &t.TmuxSession, &t.CreateTime, &docked, &t.Session); err != nil {
			return nil, err
		}
		t.Docked = docked != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) PutTerminal(t StoredTerminal) error {
	docked := 0
	if t.Docked {
		docked = 1
	}
	_, err := s.db.Exec(`INSERT INTO terminals (id, workspace, dir, title, agent, script, shell, tmux_session, create_time, docked, session)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET title = excluded.title, shell = excluded.shell, tmux_session = excluded.tmux_session, docked = excluded.docked`,
		t.ID, t.Workspace, t.Dir, t.Title, t.Agent, t.Script, t.Shell, t.TmuxSession, t.CreateTime, docked, t.Session)
	return err
}

func (s *Store) DeleteTerminal(id string) error {
	_, err := s.db.Exec(`DELETE FROM terminals WHERE id = ?`, id)
	return err
}

// StoredCatalog is what an agent's CLI offered when it was probed at Version.
type StoredCatalog struct {
	Version string
	Agent   *nodev1.Agent
}

// Catalogs returns the stored catalogs by agent id.
func (s *Store) Catalogs() (map[string]StoredCatalog, error) {
	rows, err := s.db.Query(`SELECT agent_id, version, data FROM agent_catalogs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]StoredCatalog)
	for rows.Next() {
		var id, version string
		var data []byte
		if err := rows.Scan(&id, &version, &data); err != nil {
			return nil, err
		}
		a := new(nodev1.Agent)
		if err := proto.Unmarshal(data, a); err != nil {
			return nil, err
		}
		out[id] = StoredCatalog{Version: version, Agent: a}
	}
	return out, rows.Err()
}

func (s *Store) PutCatalog(agentID, version string, a *nodev1.Agent) error {
	data, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO agent_catalogs (agent_id, version, data) VALUES (?, ?, ?)
		ON CONFLICT (agent_id) DO UPDATE SET version = excluded.version, data = excluded.data`, agentID, version, data)
	return err
}

// StoredTask is a task with the id of its session.
type StoredTask struct {
	SessionID string
	Task      *nodev1.Task
}

func (s *Store) Tasks() ([]StoredTask, error) {
	rows, err := s.db.Query(`SELECT session_id, data FROM tasks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredTask
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		t := new(nodev1.Task)
		if err := proto.Unmarshal(data, t); err != nil {
			return nil, err
		}
		out = append(out, StoredTask{SessionID: id, Task: t})
	}
	return out, rows.Err()
}

// KeptTasks is how many ended tasks of a session PutTask keeps.
const KeptTasks = 200

// PutTask stores the task, named "sessions/{s}/tasks/{t}", and drops the
// session's ended tasks past the KeptTasks latest.
func (s *Store) PutTask(sessionID string, t *nodev1.Task) error {
	data, err := proto.Marshal(t)
	if err != nil {
		return err
	}
	_, id, _ := strings.Cut(t.Name, "/tasks/")
	var end int64
	if t.EndTime != nil {
		end = t.EndTime.AsTime().UnixNano()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO tasks (session_id, id, end_time, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id, id) DO UPDATE SET end_time = excluded.end_time, data = excluded.data`, sessionID, id, end, data); err != nil {
		return err
	}
	if end > 0 {
		if _, err := tx.Exec(`DELETE FROM tasks WHERE session_id = ?1 AND end_time > 0 AND id NOT IN (
			SELECT id FROM tasks WHERE session_id = ?1 AND end_time > 0 ORDER BY end_time DESC LIMIT ?2)`, sessionID, KeptTasks); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// NodeSettings returns the stored settings, empty when none are.
func (s *Store) NodeSettings() (*nodev1.NodeSettings, error) {
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM settings WHERE key = 'node'`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return new(nodev1.NodeSettings), nil
	}
	if err != nil {
		return nil, err
	}
	ns := new(nodev1.NodeSettings)
	return ns, proto.Unmarshal(data, ns)
}

func (s *Store) PutNodeSettings(ns *nodev1.NodeSettings) error {
	data, err := proto.Marshal(ns)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, data) VALUES ('node', ?)
		ON CONFLICT (key) DO UPDATE SET data = excluded.data`, data)
	return err
}

// FleetConfig returns the last hub-synced fleet config, empty when none is stored.
func (s *Store) FleetConfig() (*nodev1.FleetConfig, error) {
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM settings WHERE key = 'fleet'`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return new(nodev1.FleetConfig), nil
	}
	if err != nil {
		return nil, err
	}
	fc := new(nodev1.FleetConfig)
	return fc, proto.Unmarshal(data, fc)
}

func (s *Store) PutFleetConfig(fc *nodev1.FleetConfig) error {
	data, err := proto.Marshal(fc)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, data) VALUES ('fleet', ?)
		ON CONFLICT (key) DO UPDATE SET data = excluded.data`, data)
	return err
}

// Passes returns how many one-time passes over every stored timeline the
// node has made: what it began to keep apart from the timelines, it once
// reads out of those that older nodes stored.
func (s *Store) Passes() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT CAST(data AS INTEGER) FROM settings WHERE key = 'passes'`).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

func (s *Store) SetPasses(n int) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, data) VALUES ('passes', ?1)
		ON CONFLICT (key) DO UPDATE SET data = ?1`, n)
	return err
}

// Watches returns every persisted delegation watch on this node.
func (s *Store) Watches() ([]*nodev1.SessionWatch, error) {
	rows, err := s.db.Query(`SELECT data FROM watches`)
	if err != nil {
		return nil, err
	}
	return collect(rows, func() *nodev1.SessionWatch { return new(nodev1.SessionWatch) })
}

func (s *Store) PutWatch(id, sessionID string, w *nodev1.SessionWatch) error {
	data, err := proto.Marshal(w)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO watches (id, session_id, data) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET session_id = excluded.session_id, data = excluded.data`, id, sessionID, data)
	return err
}

func (s *Store) DeleteWatch(id string) error {
	_, err := s.db.Exec(`DELETE FROM watches WHERE id = ?`, id)
	return err
}

func (s *Store) PutUsage(id, sessionID, agent string, createTimeMs int64, rec *nodev1.UsageRecord) error {
	data, err := proto.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO usage_records (id, session_id, agent, create_time, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, id, sessionID, agent, createTimeMs, data)
	return err
}

// PutUsageIfAbsent inserts a historical backfilled usage record without
// overwriting an existing live record of the same turn.
func (s *Store) PutUsageIfAbsent(id, sessionID, agent string, createTimeMs int64, rec *nodev1.UsageRecord) error {
	data, err := proto.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO usage_records (id, session_id, agent, create_time, data) VALUES (?, ?, ?, ?, ?)`,
		id, sessionID, agent, createTimeMs, data)
	return err
}

// QueryUsage returns usage records matching optional [sinceMs, untilMs] bounds and agent id.
func (s *Store) QueryUsage(sinceMs, untilMs int64, agent string) ([]*nodev1.UsageRecord, error) {
	var conds []string
	var args []any
	if sinceMs > 0 {
		conds = append(conds, `create_time >= ?`)
		args = append(args, sinceMs)
	}
	if untilMs > 0 {
		conds = append(conds, `create_time <= ?`)
		args = append(args, untilMs)
	}
	if agent != "" {
		conds = append(conds, `agent = ?`)
		args = append(args, agent)
	}
	q := `SELECT data FROM usage_records`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += ` ORDER BY create_time ASC`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, func() *nodev1.UsageRecord { return new(nodev1.UsageRecord) })
}

func collect[M proto.Message](rows *sql.Rows, alloc func() M) ([]M, error) {
	defer rows.Close()
	var out []M
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		m := alloc()
		if err := proto.Unmarshal(data, m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Meta returns the value stored under key, or nil when there is none.
func (s *Store) Meta(key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// SetMeta stores value under key.
func (s *Store) SetMeta(key string, value []byte) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// RosterStatements returns every roster statement stored, as signed.
func (s *Store) RosterStatements() ([]*rosterv1.Signed, error) {
	rows, err := s.db.Query(`SELECT body, signer, signature FROM roster_statements`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*rosterv1.Signed
	for rows.Next() {
		st := &rosterv1.Signed{}
		if err := rows.Scan(&st.Body, &st.Signer, &st.Signature); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// AddRosterStatement stores a roster statement under its ID unless one is
// stored there already.
func (s *Store) AddRosterStatement(id []byte, st *rosterv1.Signed) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO roster_statements (id, body, signer, signature) VALUES (?, ?, ?, ?)`, id, st.Body, st.Signer, st.Signature)
	return err
}

// ReviewBaseline is the stored review baseline metadata for one directory.
type ReviewBaseline struct {
	Dir        string
	Mode       string
	BaseCommit string
}

// ReviewOverride records one path's baseline override for a directory.
type ReviewOverride struct {
	Path    string
	Present bool
	BlobSHA string
}

// ReviewBaseline returns the stored baseline for dir, if any.
func (s *Store) ReviewBaseline(dir string) (ReviewBaseline, bool, error) {
	var b ReviewBaseline
	err := s.db.QueryRow(`SELECT dir, mode, base_commit FROM review_baselines WHERE dir = ?`, dir).
		Scan(&b.Dir, &b.Mode, &b.BaseCommit)
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewBaseline{}, false, nil
	}
	return b, err == nil, err
}

// ReviewOverrides returns all stored baseline overrides for dir.
func (s *Store) ReviewOverrides(dir string) ([]ReviewOverride, error) {
	rows, err := s.db.Query(`SELECT path, present, blob_sha FROM review_overrides WHERE dir = ?`, dir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewOverride
	for rows.Next() {
		var o ReviewOverride
		var present int
		if err := rows.Scan(&o.Path, &present, &o.BlobSHA); err != nil {
			return nil, err
		}
		o.Present = present != 0
		out = append(out, o)
	}
	return out, rows.Err()
}

// PutReviewBaseline replaces the baseline and all overrides of b.Dir in one
// transaction.
func (s *Store) PutReviewBaseline(b ReviewBaseline, overrides []ReviewOverride) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO review_baselines (dir, mode, base_commit) VALUES (?, ?, ?)
		ON CONFLICT (dir) DO UPDATE SET mode = excluded.mode, base_commit = excluded.base_commit`,
		b.Dir, b.Mode, b.BaseCommit); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM review_overrides WHERE dir = ?`, b.Dir); err != nil {
		return err
	}
	if len(overrides) > 0 {
		stmt, err := tx.Prepare(`INSERT INTO review_overrides (dir, path, present, blob_sha) VALUES (?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, o := range overrides {
			p := 0
			if o.Present {
				p = 1
			}
			if _, err := stmt.Exec(b.Dir, o.Path, p, o.BlobSHA); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// UpdateReviewOverrides upserts override entries for dir in one transaction.
func (s *Store) UpdateReviewOverrides(dir string, upserts []ReviewOverride) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range upserts {
		p := 0
		if o.Present {
			p = 1
		}
		if _, err := tx.Exec(`INSERT INTO review_overrides (dir, path, present, blob_sha) VALUES (?, ?, ?, ?)
			ON CONFLICT (dir, path) DO UPDATE SET present = excluded.present, blob_sha = excluded.blob_sha`,
			dir, o.Path, p, o.BlobSHA); err != nil {
			return err
		}
	}
	return tx.Commit()
}
