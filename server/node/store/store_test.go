package store

import (
	"cmp"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

// TestMigrateV1 opens a database a node of schema version 1 left: its
// sessions and items survive, and catalogs can be stored.
func TestMigrateV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	sess := &nodev1.Session{Name: "sessions/s1", Agent: "claude", Model: "opus", Title: "old"}
	item := &nodev1.Item{Id: "user-1", Body: &nodev1.Item_User{User: &nodev1.UserMessage{Text: "hi"}}}
	sessData, _ := proto.Marshal(sess)
	itemData, _ := proto.Marshal(item)
	for _, stmt := range []string{migrations[0], `PRAGMA user_version = 1`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, data, handle) VALUES ('s1', ?, 'h1')`, sessData); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO items (session_id, id, ord, data) VALUES ('s1', 'user-1', 0, ?)`, itemData); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var version int
	st.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if version != len(migrations) {
		t.Errorf("user_version %d, want %d", version, len(migrations))
	}
	sessions, err := st.Sessions()
	if err != nil || len(sessions) != 1 || !proto.Equal(sessions[0].Session, sess) || sessions[0].Handle != "h1" {
		t.Errorf("sessions %v, %v", sessions, err)
	}
	items, err := st.Items("s1")
	if err != nil || len(items) != 1 || !proto.Equal(items[0], item) {
		t.Errorf("items %v, %v", items, err)
	}

	catalog := &nodev1.Agent{Models: []*nodev1.AgentModel{{Id: "default"}}, DefaultModel: "default"}
	if err := st.PutCatalog("claude", "2.1.0", catalog); err != nil {
		t.Fatal(err)
	}
	catalogs, err := st.Catalogs()
	if err != nil || catalogs["claude"].Version != "2.1.0" || !proto.Equal(catalogs["claude"].Agent, catalog) {
		t.Errorf("catalogs %v, %v", catalogs, err)
	}
}

// TestMigrateV2 opens a database a node of schema version 2 left: its
// sessions and catalogs survive, and tasks and settings can be stored.
func TestMigrateV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	sess := &nodev1.Session{Name: "sessions/s1", Agent: "claude", Title: "old"}
	sessData, _ := proto.Marshal(sess)
	catalog := &nodev1.Agent{DefaultModel: "default"}
	catalogData, _ := proto.Marshal(catalog)
	for _, stmt := range []string{migrations[0], migrations[1], `PRAGMA user_version = 2`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, data, handle) VALUES ('s1', ?, 'h1')`, sessData); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_catalogs (agent_id, version, data) VALUES ('claude', '2.1', ?)`, catalogData); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sessions, err := st.Sessions()
	if err != nil || len(sessions) != 1 || !proto.Equal(sessions[0].Session, sess) {
		t.Errorf("sessions %v, %v", sessions, err)
	}
	catalogs, err := st.Catalogs()
	if err != nil || !proto.Equal(catalogs["claude"].Agent, catalog) {
		t.Errorf("catalogs %v, %v", catalogs, err)
	}
	task := &nodev1.Task{Name: "sessions/s1/tasks/b1", Title: "dev server"}
	if err := st.PutTask("s1", task); err != nil {
		t.Fatal(err)
	}
	tasks, err := st.Tasks()
	if err != nil || len(tasks) != 1 || tasks[0].SessionID != "s1" || !proto.Equal(tasks[0].Task, task) {
		t.Errorf("tasks %v, %v", tasks, err)
	}
}

// PutTask keeps the KeptTasks latest ended tasks of a session, every
// running one and the other sessions' tasks; DeleteSession drops them all.
func TestTasks(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	put := func(session, id string, end int64) {
		t.Helper()
		task := &nodev1.Task{Name: "sessions/" + session + "/tasks/" + id}
		if end > 0 {
			task.EndTime = timestamppb.New(time.Unix(end, 0))
		}
		if err := st.PutTask(session, task); err != nil {
			t.Fatal(err)
		}
	}
	put("s1", "running", 0)
	put("s2", "other", 1)
	for i := range KeptTasks + 2 {
		put("s1", fmt.Sprint("t", i), int64(i+1))
	}
	count := func() map[string]int {
		tasks, err := st.Tasks()
		if err != nil {
			t.Fatal(err)
		}
		n := make(map[string]int)
		for _, task := range tasks {
			n[task.SessionID]++
			if strings.HasSuffix(task.Task.Name, "/t0") || strings.HasSuffix(task.Task.Name, "/t1") {
				t.Errorf("kept the oldest %s", task.Task.Name)
			}
		}
		return n
	}
	if n := count(); n["s1"] != KeptTasks+1 || n["s2"] != 1 {
		t.Errorf("kept %v", n)
	}
	if err := st.DeleteSession("s1"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n["s1"] != 0 || n["s2"] != 1 {
		t.Errorf("after deleting s1: %v", n)
	}
}

func TestDeleteSessionDeletesUsage(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutUsage("u1", "s1", "claude", 1, &nodev1.UsageRecord{Id: "u1", Session: "sessions/s1", Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutUsage("u2", "s2", "claude", 2, &nodev1.UsageRecord{Id: "u2", Session: "sessions/s2", Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession("s1"); err != nil {
		t.Fatal(err)
	}
	got, err := st.QueryUsage(0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Id != "u2" {
		t.Fatalf("usage after deleting s1 = %v, want only u2", got)
	}
}

func TestNodeSettings(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if ns, err := st.NodeSettings(); err != nil || !proto.Equal(ns, &nodev1.NodeSettings{}) {
		t.Errorf("before any: %v, %v", ns, err)
	}
	for _, want := range []*nodev1.NodeSettings{
		{Agents: map[string]*nodev1.AgentSettings{"codex": {Disabled: true}}},
		{Agents: map[string]*nodev1.AgentSettings{"claude": {Command: "/opt/claude"}}},
	} {
		if err := st.PutNodeSettings(want); err != nil {
			t.Fatal(err)
		}
		if ns, err := st.NodeSettings(); err != nil || !proto.Equal(ns, want) {
			t.Errorf("settings %v, %v; want %v", ns, err, want)
		}
	}
}

// TestOpenNew creates the latest schema at once, and opening again is a no-op.
func TestOpenNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	for range 2 {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutCatalog("codex", "0.1", &nodev1.Agent{}); err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
}

// A database a newer node left is refused, not migrated backwards.
func TestOpenNewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("open %v", err)
	}
}

// TestAttachments keeps which sessions have an attachment: one goes with
// its session unless another session, a fork, has it too.
func TestAttachments(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	own := func(session string) []string {
		ids, err := st.OwnAttachments(session)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(ids)
		return ids
	}
	if err := cmp.Or(st.PutAttachments("s1", []string{"a", "b"}), st.PutAttachments("s1", []string{"b"}), st.ShareAttachments("s1", "s2"), st.PutAttachments("s2", []string{"c"})); err != nil {
		t.Fatal(err)
	}
	if ids := own("s1"); len(ids) != 0 {
		t.Errorf("s1 alone has %v", ids)
	}
	if ids := own("s2"); !slices.Equal(ids, []string{"c"}) {
		t.Errorf("s2 alone has %v", ids)
	}
	if err := st.DeleteSession("s1"); err != nil {
		t.Fatal(err)
	}
	if ids := own("s2"); !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Errorf("s2 alone has %v after s1 went", ids)
	}
	if all, err := st.Attachments(); err != nil || len(all) != 3 {
		t.Errorf("all attachments %v, %v", all, err)
	}
}

func TestPasses(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, err := st.Passes(); err != nil || n != 0 {
		t.Errorf("a new store has made %d passes, %v", n, err)
	}
	if err := cmp.Or(st.SetPasses(1), st.SetPasses(2)); err != nil {
		t.Fatal(err)
	}
	if n, err := st.Passes(); err != nil || n != 2 {
		t.Errorf("%d passes, %v", n, err)
	}
}

// TestMigrateTerminalShell verifies that a database created before terminals.shell
// existed upgrades cleanly and stores shell ids for new terminals.
func TestMigrateTerminalShell(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO terminals (id, workspace, dir, title, agent, script, tmux_session, create_time)
		VALUES ('t1', 'workspaces/w', '/tmp', 'zsh', '', '', 'tether-t1', 100)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.PutTerminal(StoredTerminal{
		ID:          "t2",
		Session:     "sessions/source",
		Workspace:   "workspaces/w",
		Dir:         "/tmp",
		Title:       "bash",
		Shell:       "bash",
		TmuxSession: "tether-t2",
		CreateTime:  200,
	}); err != nil {
		t.Fatal(err)
	}
	terms, err := st.Terminals()
	if err != nil {
		t.Fatal(err)
	}
	if len(terms) != 2 || terms[0].ID != "t1" || terms[0].Shell != "" || terms[1].ID != "t2" || terms[1].Shell != "bash" || terms[0].Session != "" || terms[1].Session != "sessions/source" {
		t.Fatalf("terminals = %+v", terms)
	}
}
