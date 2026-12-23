import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";

import { NodeSchema } from "@tether/proto/hub/v1/node";
import { SessionSchema, SessionState, type Session } from "@tether/proto/node/v1/session";
import { WorkspaceSchema } from "@tether/proto/node/v1/workspace";

import type { NodeData } from "~/state/store";

import { NodeState } from "@tether/proto/hub/v1/node";
import { TerminalSchema } from "@tether/proto/node/v1/terminal";

import {
  MAX_TREE_DEPTH,
  activityGroups,
  activitySessions,
  aggregateStatus,
  allSessions,
  buildDelegationIndex,
  byWorkspace,
  nodeFolderLists,
  shelves,
  sidebarOrder,
  splitCandidates,
  subtreeStats,
} from "./model";

function session(id: string, workspace: string, updated: number, more: MessageInitShape<typeof SessionSchema> = {}): Session {
  return create(SessionSchema, {
    name: `sessions/${id}`,
    title: id,
    workspace,
    state: SessionState.IDLE,
    createTime: timestampFromMs(100 - updated),
    updateTime: timestampFromMs(updated),
    ...more,
  });
}

function node(id: string, workspaces: string[], sessions: Session[]): NodeData {
  return {
    node: create(NodeSchema, { name: `nodes/${id}` }),
    agents: [],
    workspaces: Object.fromEntries(
      workspaces.map((w, i) => [w, create(WorkspaceSchema, { name: w, createTime: timestampFromMs(i) })]),
    ),
    sessions: Object.fromEntries(sessions.map((s) => [s.name, s])),
    terminals: {},
    browserTabs: {},
    tasks: {},
    settings: undefined,
    rateLimits: {},
  };
}

const archived = { archiveTime: timestampFromMs(1) };
const nodes = {
  a: node(
    "a",
    ["workspaces/w1", "workspaces/w2"],
    [
      session("old", "workspaces/w1", 1),
      session("new", "workspaces/w1", 9),
      session("pin", "workspaces/w2", 5, { pinned: true }),
      session("gone", "workspaces/w2", 7, archived),
      session("busy", "workspaces/w2", 3, { state: SessionState.RUNNING }),
    ],
  ),
  b: node("b", ["workspaces/w1"], [session("ask", "workspaces/w1", 4, { attention: true, pinned: true }), session("wait", "workspaces/w1", 2, { attention: true })]),
};
const order = ["a", "b"];
const ids = (list: { session: Session }[]) => list.map((p) => p.session.name.slice("sessions/".length));

describe("sidebar model", () => {
  it("shelves pinned sessions, then running ones not pinned", () => {
    const { pinned, running } = shelves(allSessions(nodes, order), "activity", true);
    expect(ids(pinned)).toEqual(["pin", "ask"]);
    expect(ids(running)).toEqual(["busy", "wait"]);
    expect(shelves(allSessions(nodes, order), "activity", false).running).toEqual([]);
  });

  it("lists each workspace's unpinned, unarchived sessions in the chosen order", () => {
    const groups = byWorkspace(nodes.a, "activity");
    expect(groups.get("workspaces/w1")!.map((s) => s.name)).toEqual(["sessions/new", "sessions/old"]);
    expect(groups.get("workspaces/w2")!.map((s) => s.name)).toEqual(["sessions/busy"]);
    expect(byWorkspace(nodes.a, "created").get("workspaces/w1")!.map((s) => s.name)).toEqual(["sessions/old", "sessions/new"]);
  });

  const view = { query: "", folded: {}, more: {} };

  it("walks the sidebar top to bottom, each session once", () => {
    expect(ids(sidebarOrder(nodes, order, "activity", true, view))).toEqual(["pin", "ask", "busy", "wait", "new", "old"]);
    expect(ids(sidebarOrder(nodes, order, "activity", false, view))).toEqual(["pin", "ask", "new", "old", "busy", "wait"]);
  });

  it("walks only what the sidebar shows: past folded workspaces, the first six of each, or the matches of a search", () => {
    const many = { c: node("c", ["workspaces/w"], Array.from({ length: 8 }, (_, i) => session(`s${i}`, "workspaces/w", 20 - i))) };
    expect(ids(sidebarOrder(many, ["c"], "activity", true, view))).toEqual(["s0", "s1", "s2", "s3", "s4", "s5"]);
    expect(ids(sidebarOrder(many, ["c"], "activity", true, { ...view, more: { "c/workspaces/w": true } }))).toHaveLength(8);
    expect(ids(sidebarOrder(nodes, order, "activity", false, { ...view, folded: { "a/workspaces/w1": true } }))).toEqual([
      "pin",
      "ask",
      "busy",
      "wait",
    ]);
    const folded = { "c/workspaces/w": true };
    expect(ids(sidebarOrder(many, ["c"], "activity", true, { query: " S7 ", folded, more: {} }))).toEqual(["s7"]);
  });

  it("nests same-node and cross-node delegated children under their parent while lifting pinned children", () => {
    const treeNodes = {
      mac: node("mac", ["workspaces/w1"], [
        session("parent", "workspaces/w1", 10),
        session("localChild", "workspaces/w1", 9, { parent: { nodeId: "mac", session: "sessions/parent", hopCount: 0 }, state: SessionState.RUNNING }),
        session("pinnedChild", "workspaces/w1", 8, { parent: { nodeId: "mac", session: "sessions/parent", hopCount: 0 }, pinned: true }),
      ]),
      vps: node("vps", ["workspaces/w2"], [
        session("remoteChild", "workspaces/w2", 7, { parent: { nodeId: "mac", session: "sessions/parent", hopCount: 1 }, attention: true }),
      ]),
    };
    const index = buildDelegationIndex(treeNodes, ["mac", "vps"], "activity");
    expect(ids(index.childrenByParent.get("mac/sessions/parent") ?? [])).toEqual(["localChild", "remoteChild"]);
    expect(index.nested.has("mac/sessions/pinnedChild")).toBe(false);
    expect(subtreeStats("mac/sessions/parent", index)).toEqual({ total: 2, running: 1, waiting: 1 });
  });

  it("walks unpinned children nested under a pinned parent", () => {
    const pinnedParentNodes = {
      mac: node("mac", ["workspaces/w1"], [
        session("parent", "workspaces/w1", 10, { pinned: true }),
        session("child", "workspaces/w1", 9, { parent: { nodeId: "mac", session: "sessions/parent", hopCount: 0 } }),
      ]),
    };
    expect(
      ids(
        sidebarOrder(pinnedParentNodes, ["mac"], "activity", false, {
          ...view,
          expandedParents: { "mac/sessions/parent": true },
        }),
      ),
    ).toEqual(["parent", "child"]);
  });

  it("ranks activity sessions by waiting > running > unread, keeping parent-managed waiting below top-level waiting", () => {
    const act = activitySessions(nodes, order, "", (_n, s) => s.name === "sessions/new");
    expect(ids(act)).toEqual(["ask", "wait", "busy", "new"]);

    const delegatedNodes = {
      a: node("a", ["workspaces/w1"], [
        session("parent", "workspaces/w1", 10, { state: SessionState.RUNNING }),
        session("childWait", "workspaces/w1", 20, {
          attention: true,
          parent: { nodeId: "a", session: "sessions/parent", hopCount: 0 },
        }),
        session("topWait", "workspaces/w1", 5, { attention: true }),
      ]),
    };
    expect(ids(activitySessions(delegatedNodes, ["a"], ""))).toEqual(["topWait", "childWait", "parent"]);
  });

  it("splits activity sessions into working and completed groups without overlap", () => {
    const groups = activityGroups(nodes, order, "", (_n, s) => s.name === "sessions/new" || s.name === "sessions/old" || s.name === "sessions/busy");
    expect(ids(groups.working)).toEqual(["ask", "wait", "busy"]);
    expect(ids(groups.completed)).toEqual(["new", "old"]);

    const filtered = activityGroups(nodes, order, "ne", (_n, s) => s.name === "sessions/new" || s.name === "sessions/old");
    expect(ids(filtered.working)).toEqual([]);
    expect(ids(filtered.completed)).toEqual(["new"]);
  });

  it("keeps delegated descendants deeper than the indent cap, in the walk and in the counts", () => {
    const chain = Array.from({ length: MAX_TREE_DEPTH + 3 }, (_, i) =>
      session(`d${i}`, "workspaces/w1", 50 - i, {
        state: i === MAX_TREE_DEPTH + 2 ? SessionState.RUNNING : SessionState.IDLE,
        ...(i > 0 ? { parent: { nodeId: "mac", session: `sessions/d${i - 1}`, hopCount: 0 } } : {}),
      }),
    );
    const deep = { mac: node("mac", ["workspaces/w1"], chain) };
    const index = buildDelegationIndex(deep, ["mac"], "activity");
    // The running leaf at depth 5 opens every parent above it and counts towards the root.
    expect(subtreeStats("mac/sessions/d0", index)).toEqual({ total: MAX_TREE_DEPTH + 2, running: 1, waiting: 0 });
    expect(ids(sidebarOrder(deep, ["mac"], "activity", false, view))).toEqual(chain.map((s) => s.title));
  });

  it("lists a machine's matches only, and nothing for a machine without any", () => {
    const withTerminal: NodeData = {
      ...nodes.a,
      terminals: {
        "terminals/t": create(TerminalSchema, { name: "terminals/t", title: "claude shell", agent: "claude", workspace: "workspaces/w2" }),
        "terminals/s": create(TerminalSchema, { name: "terminals/s", title: "zsh", agent: "", workspace: "workspaces/w1" }),
      },
    };
    const none = buildDelegationIndex({ a: withTerminal }, ["a"], "activity");
    const all = nodeFolderLists("a", withTerminal, "activity", "", none);
    expect(all.shown.map((w) => w.name)).toEqual(["workspaces/w1", "workspaces/w2"]);
    expect(all.terminals.get("workspaces/w1")!.map((t) => t.name)).toEqual(["terminals/s"]);
    expect(all.terminals.get("workspaces/w2")!.map((t) => t.name)).toEqual(["terminals/t"]);
    const found = nodeFolderLists("a", withTerminal, "activity", "shell", none);
    expect(found.shown.map((w) => w.name)).toEqual(["workspaces/w2"]);
    expect(found.sessions.size).toBe(0);
    expect(nodeFolderLists("a", withTerminal, "activity", "zsh", none).shown.map((w) => w.name)).toEqual(["workspaces/w1"]);
    expect(nodeFolderLists("a", withTerminal, "activity", "OLD", none).sessions.get("workspaces/w1")!.map((s) => s.name)).toEqual(["sessions/old"]);
    expect(nodeFolderLists("b", nodes.b, "activity", "shell", none).shown).toEqual([]);
    const offline = { ...nodes.b, node: create(NodeSchema, { name: "nodes/off", state: NodeState.OFFLINE }), workspaces: {}, sessions: {} };
    expect(nodeFolderLists("off", offline, "activity", "wait", none).shown).toEqual([]);
  });

  it("keeps CLIs with their originating thread across reordering, search, and pinning", () => {
    const ws = "workspaces/w";
    const sessions = Array.from({ length: 8 }, (_, i) => session(`s${i}`, ws, 10 - i));
    const a = node("a", [ws], sessions);
    const b = node("b", [ws], [session("s7", ws, 1)]);
    const cli = (name: string, owner: string, time: number) =>
      create(TerminalSchema, { name, agent: "codex", title: "Codex", session: owner, workspace: ws, createTime: timestampFromMs(time) });
    a.terminals = {
      second: cli("second", "sessions/s7", 2),
      first: cli("first", "sessions/s7", 1),
      other: cli("other", "sessions/s1", 3),
      standalone: cli("standalone", "", 4),
    };
    a.terminals.first!.title = "renamed CLI";
    const index = buildDelegationIndex({ a, b }, ["a", "b"], "activity");
    expect(index.terminalsBySession.get("a/sessions/s7")?.map((t) => t.name)).toEqual(["first", "second"]);
    expect(index.terminalsBySession.get("a/sessions/s1")).toEqual([a.terminals.other]);
    expect(index.terminalsBySession.has("b/sessions/s7")).toBe(false);
    expect(nodeFolderLists("a", a, "activity", "", index).terminals.get(ws)).toEqual([a.terminals.standalone]);
    expect(ids(sidebarOrder({ a }, ["a"], "activity", false, view))).toEqual(["s0", "s1", "s2", "s3", "s4", "s5", "s7"]);
    expect(ids(sidebarOrder({ a }, ["a"], "created", false, view))[0]).toBe("s7");
    a.sessions["sessions/s7"]!.pinned = true;
    expect(ids(sidebarOrder({ a }, ["a"], "activity", false, { ...view, query: "renamed" }))).toEqual(["s7"]);
  });

  it("keeps a CLI accessible if its thread is hidden, archived or deleted", () => {
    const ws = "workspaces/w";
    const parent = session("p", ws, 1);
    const child = session("c", ws, 2, { parent: { session: parent.name } });
    const a = node("a", [ws], [parent, child]);
    const cli = create(TerminalSchema, { name: "terminals/t", workspace: ws, session: child.name });
    a.terminals[cli.name] = cli;
    const standalone = (hide = false) =>
      nodeFolderLists("a", a, "activity", "", buildDelegationIndex({ a }, ["a"], "activity"), hide).terminals.get(ws);
    expect(ids(sidebarOrder({ a }, ["a"], "activity", false, view))).toEqual(["p", "c"]);
    expect(standalone()).toBeUndefined();
    expect(standalone(true)).toEqual([cli]);
    child.archiveTime = archived.archiveTime;
    expect(standalone()).toEqual([cli]);
    delete a.sessions[child.name];
    expect(standalone()).toEqual([cli]);
  });

  it("excludes docked terminals from sidebar folder lists", () => {
    const withTerminals: NodeData = {
      ...nodes.a,
      terminals: {
        "terminals/standalone": create(TerminalSchema, { name: "terminals/standalone", title: "zsh", workspace: "workspaces/w1" }),
        "terminals/docked": create(TerminalSchema, { name: "terminals/docked", title: "pane-zsh", workspace: "workspaces/w2", docked: true }),
      },
    };
    const none = buildDelegationIndex({ a: withTerminals }, ["a"], "activity");
    const all = nodeFolderLists("a", withTerminals, "activity", "", none);
    expect(all.terminals.get("workspaces/w1")?.map((t) => t.name)).toEqual(["terminals/standalone"]);
    expect(all.terminals.get("workspaces/w2")).toBeUndefined();
    expect(nodeFolderLists("a", withTerminals, "activity", "pane-zsh", none).shown).toEqual([]);
  });

  it("offers every listed session not already open in the split tree, most recently active first", () => {
    const many = {
      c: node("c", ["workspaces/w"], Array.from({ length: 20 }, (_, i) => session(`s${i}`, "workspaces/w", i))),
      d: node("d", ["workspaces/w"], [session("remote", "workspaces/w", 30), session("hidden", "workspaces/w", 40, archived)]),
    };
    const offered = splitCandidates(many, ["c", "d"], new Set(["c/sessions/s19", "d/sessions/remote"]));
    expect(offered).toHaveLength(19);
    expect(ids(offered).slice(0, 3)).toEqual(["s18", "s17", "s16"]);
    expect(offered.at(-1)!.session.title).toBe("s0");
  });

  it("picks collapsed folder aggregate dot priority: attention > working > unseen > none", () => {
    const idle = { nodeId: "a", session: session("idle", "workspaces/w1", 1) };
    const unseen = { nodeId: "a", session: session("unseen", "workspaces/w1", 2) };
    const working = { nodeId: "a", session: session("working", "workspaces/w1", 3, { state: SessionState.RUNNING }) };
    const attention = { nodeId: "a", session: session("ask", "workspaces/w1", 4, { attention: true }) };
    const isUnread = (_nodeId: string, s: Session) => s.name === "sessions/unseen";

    expect(aggregateStatus([], isUnread)).toBeUndefined();
    expect(aggregateStatus([idle], isUnread)).toBeUndefined();
    expect(aggregateStatus([idle, unseen], isUnread)).toBe("unseen");
    expect(aggregateStatus([unseen, working, idle], isUnread)).toBe("working");
    expect(aggregateStatus([unseen, working, attention], isUnread)).toBe("attention");
    expect(aggregateStatus([idle, attention], isUnread)).toBe("attention");
  });
});
