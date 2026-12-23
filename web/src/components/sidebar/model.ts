// Which sessions the sidebar lists, where and in what order: the pinned and
// running shelves across machines, delegation parent-child trees, activity
// triage list, and each workspace's own sessions.

import { timestampMs } from "@bufbuild/protobuf/wkt";

import { SessionState, type Session } from "@tether/proto/node/v1/session";
import type { Terminal } from "@tether/proto/node/v1/terminal";
import type { Workspace } from "@tether/proto/node/v1/workspace";

import { hasActiveParent } from "~/lib/notifications";
import type { DeviceSettings } from "~/lib/settings";
import type { NodeData } from "~/state/store";

import { folderKey, type SidebarView } from "./view";

export type SessionSort = DeviceSettings["sessionSort"];

/** A workspace lists this many top-level sessions until 显示更多 is clicked. */
export const SHOWN = 6;
/** Deepest indent of a delegated child; deeper descendants still show, at this indent. */
export const MAX_TREE_DEPTH = 3;

export const sessionKey = (nodeId: string, sessionName: string) => `${nodeId}/${sessionName}`;

/** Whether a title holds the search, which is trimmed. */
export function matchesQuery(title: string, query: string): boolean {
  return title.toLowerCase().includes(query.toLowerCase());
}

/** A session with the machine it lives on. */
export interface Placed {
  nodeId: string;
  session: Session;
}

/** Archived sessions are kept but out of the lists. */
export function listed(session: Session): boolean {
  return session.archiveTime === undefined;
}

export function isRunning(session: Session): boolean {
  return session.state === SessionState.RUNNING || session.attention;
}

function timeOf(s: Session, sort: SessionSort): number {
  return timestampMs((sort === "created" ? s.createTime : s.updateTime)!);
}

/** Newest first, by last activity or by creation. */
export function sortSessions(list: Session[], sort: SessionSort): Session[] {
  return list.sort((a, b) => timeOf(b, sort) - timeOf(a, sort));
}

export function sortPlaced(list: Placed[], sort: SessionSort): Placed[] {
  return list.sort((a, b) => timeOf(b.session, sort) - timeOf(a.session, sort));
}

export function sortedWorkspaces(data: NodeData): Workspace[] {
  return Object.values(data.workspaces).sort((a, b) => timestampMs(a.createTime!) - timestampMs(b.createTime!));
}

/** Every listed session of every machine, in machine order. */
export function allSessions(nodes: Record<string, NodeData>, nodeOrder: string[]): Placed[] {
  return nodeOrder.flatMap((nodeId) =>
    Object.values(nodes[nodeId]!.sessions)
      .filter(listed)
      .map((session) => ({ nodeId, session })),
  );
}

/** The shelves above the machines: pinned sessions, then the running ones not pinned. */
export function shelves(all: Placed[], sort: SessionSort, runningShelf: boolean): { pinned: Placed[]; running: Placed[] } {
  return {
    pinned: sortPlaced(
      all.filter((p) => p.session.pinned),
      sort,
    ),
    running: runningShelf
      ? sortPlaced(
          all.filter((p) => !p.session.pinned && isRunning(p.session)),
          sort,
        )
      : [],
  };
}

/** Sessions or terminals by workspace, keeping their order. */
export function groupByWorkspace<T extends { workspace: string }>(list: T[]): Map<string, T[]> {
  const groups = new Map<string, T[]>();
  for (const x of list) groups.set(x.workspace, [...(groups.get(x.workspace) ?? []), x]);
  return groups;
}

/** A machine's listed, unpinned sessions by workspace, each list sorted. */
export function byWorkspace(data: NodeData, sort: SessionSort, include?: (s: Session) => boolean): Map<string, Session[]> {
  const sessions = Object.values(data.sessions).filter((s) => listed(s) && !s.pinned && (!include || include(s)));
  return groupByWorkspace(sortSessions(sessions, sort));
}

/** The lists whose items' titles hold query, which is trimmed; the others go. */
export function matching<T extends { title: string }>(groups: Map<string, T[]>, query: string): Map<string, T[]> {
  if (!query) return groups;
  return new Map(
    [...groups]
      .map(([ws, list]) => [ws, list.filter((x) => matchesQuery(x.title, query))] as const)
      .filter(([, list]) => list.length > 0),
  );
}

function terminalOrder(a: Terminal, b: Terminal): number {
  return (a.createTime ? timestampMs(a.createTime) : 0) - (b.createTime ? timestampMs(b.createTime) : 0);
}

/** Searching a renamed CLI should bring up its thread as well. */
export function matchesSession(nodeId: string, session: Session, query: string, index: DelegationIndex): boolean {
  if (matchesQuery(session.title, query)) return true;
  return index.terminalsBySession.get(sessionKey(nodeId, session.name))?.some((t) => matchesQuery(t.title, query)) ?? false;
}

/** Keep open CLI groups accessible even after newer threads push them past Show more. */
export function compactSessions(nodeId: string, sessions: Session[], index: DelegationIndex): Session[] {
  return sessions.filter((s, i) => {
    const key = sessionKey(nodeId, s.name);
    return i < SHOWN || index.terminalsBySession.has(key) || index.terminalAncestors.has(key);
  });
}

/** Standalone terminals stay in their workspace. Session CLIs travel with their source row. */
export function nodeFolderLists(nodeId: string, data: NodeData, sort: SessionSort, query: string, index: DelegationIndex, hideChildSessions = false) {
  const workspaces = sortedWorkspaces(data);
  const sessions = byWorkspace(data, sort, (s) =>
    query ? matchesSession(nodeId, s, query, index) : !index.nested.has(sessionKey(nodeId, s.name)),
  );
  const standalone = Object.values(data.terminals).filter((t) => {
    if (t.docked) return false;
    const key = sessionKey(nodeId, t.session);
    if (hideChildSessions && !query && index.nested.has(key)) return true;
    return !index.terminalsBySession.has(key) || data.sessions[t.session]?.workspace !== t.workspace;
  });
  const terminals = matching(groupByWorkspace(standalone.sort(terminalOrder)), query);
  const shown = query ? workspaces.filter((ws) => sessions.has(ws.name) || terminals.has(ws.name)) : workspaces;
  return { workspaces, sessions, terminals, shown };
}

/** Every listed session not already open in the split tree, most recently active first. */
export function splitCandidates(nodes: Record<string, NodeData>, nodeOrder: string[], openKeys: ReadonlySet<string>): Placed[] {
  return sortPlaced(
    allSessions(nodes, nodeOrder).filter((p) => !openKeys.has(sessionKey(p.nodeId, p.session.name))),
    "activity",
  );
}

export interface ChildStats {
  total: number;
  running: number;
  waiting: number;
}

export interface DelegationIndex {
  /** Children grouped by parent sessionKey ("parentNodeId/sessions/parentId"), sorted. */
  childrenByParent: Map<string, Placed[]>;
  /** Unpinned child session key → listed parent session key. */
  nested: Map<string, string>;
  /** Linked terminals are not delegated agents and never count toward child stats. */
  terminalsBySession: Map<string, Terminal[]>;
  terminalAncestors: Set<string>;
}

/**
 * Indexes parent → child delegation links across all nodes (supporting both
 * same-node and cross-node children). Pinned children lift cleanly to top-level
 * shelves rather than staying buried in a collapsed tree.
 */
export function buildDelegationIndex(
  nodes: Record<string, NodeData>,
  nodeOrder: string[],
  sort: SessionSort,
): DelegationIndex {
  const all = allSessions(nodes, nodeOrder);
  const byKey = new Map<string, Placed>();
  for (const p of all) byKey.set(sessionKey(p.nodeId, p.session.name), p);

  const childrenByParent = new Map<string, Placed[]>();
  const nested = new Map<string, string>();

  for (const p of all) {
    if (p.session.pinned) continue;
    const parent = p.session.parent;
    if (!parent?.session) continue;
    const parentNodeId = parent.nodeId || p.nodeId;
    const pKey = sessionKey(parentNodeId, parent.session);
    const selfKey = sessionKey(p.nodeId, p.session.name);
    if (pKey === selfKey || !byKey.has(pKey)) continue;
    // Guard against cyclic parent pointers.
    if (wouldCycle(selfKey, pKey, byKey)) continue;

    const list = childrenByParent.get(pKey) ?? [];
    list.push(p);
    childrenByParent.set(pKey, list);
    nested.set(selfKey, pKey);
  }
  for (const list of childrenByParent.values()) sortPlaced(list, sort);

  const terminalsBySession = new Map<string, Terminal[]>();
  const terminalAncestors = new Set<string>();
  for (const nodeId of nodeOrder) {
    for (const terminal of Object.values(nodes[nodeId]!.terminals)) {
      if (terminal.docked || !terminal.session) continue;
      const key = sessionKey(nodeId, terminal.session);
      const owner = byKey.get(key);
      if (!owner || owner.session.workspace !== terminal.workspace) continue;
      const group = terminalsBySession.get(key) ?? [];
      group.push(terminal);
      terminalsBySession.set(key, group);
      // Reveal the path to a linked CLI unless explicitly collapsed.
      let parent = nested.get(key);
      while (parent && !terminalAncestors.has(parent)) {
        terminalAncestors.add(parent);
        parent = nested.get(parent);
      }
    }
  }
  for (const group of terminalsBySession.values()) group.sort(terminalOrder);
  return { childrenByParent, nested, terminalsBySession, terminalAncestors };
}

function wouldCycle(childKey: string, startParentKey: string, byKey: Map<string, Placed>): boolean {
  let cur: string | undefined = startParentKey;
  for (let i = 0; i < 64 && cur; i++) {
    if (cur === childKey) return true;
    const placed = byKey.get(cur);
    const p = placed?.session.parent;
    cur = p?.session ? sessionKey(p.nodeId || placed!.nodeId, p.session) : undefined;
  }
  return false;
}

/** Aggregates total, running, and waiting counts across the whole descendant subtree, however deep. */
export function subtreeStats(parentKey: string, index: DelegationIndex): ChildStats {
  const kids = index.childrenByParent.get(parentKey);
  if (!kids || kids.length === 0) return { total: 0, running: 0, waiting: 0 };
  let total = 0;
  let running = 0;
  let waiting = 0;
  for (const k of kids) {
    total += 1;
    if (k.session.attention) waiting += 1;
    else if (k.session.state === SessionState.RUNNING) running += 1;
    const sub = subtreeStats(sessionKey(k.nodeId, k.session.name), index);
    total += sub.total;
    running += sub.running;
    waiting += sub.waiting;
  }
  return { total, running, waiting };
}

export type AggregateStatus = "attention" | "working" | "unseen";

/** Highest-priority status for a collapsed folder header: attention > working > unseen. */
export function aggregateStatus(
  sessions: readonly Placed[],
  isUnread: (nodeId: string, session: Session) => boolean,
): AggregateStatus | undefined {
  let best: AggregateStatus | undefined;
  for (const { nodeId, session } of sessions) {
    if (session.attention) return "attention";
    if (session.state === SessionState.RUNNING) best = "working";
    else if (best === undefined && isUnread(nodeId, session)) best = "unseen";
  }
  return best;
}

/** Top-level sessions together with all delegated descendants beneath them. */
export function collectSubtreePlaced(roots: readonly Placed[], delegation: DelegationIndex): Placed[] {
  const out: Placed[] = [];
  const walk = (p: Placed) => {
    out.push(p);
    for (const child of delegation.childrenByParent.get(sessionKey(p.nodeId, p.session.name)) ?? []) walk(child);
  };
  for (const r of roots) walk(r);
  return out;
}

export interface ActivityGroups {
  /** Waiting for approval/input or currently running. */
  working: Placed[];
  /** Finished turns not yet viewed on this device. */
  completed: Placed[];
}

/**
 * Splits the activity view into two distinct sections — active work (waiting or
 * running) and unseen completed sessions — each ordered by urgency then recency.
 */
export function activityGroups(
  nodes: Record<string, NodeData>,
  nodeOrder: string[],
  query: string,
  isUnread?: (nodeId: string, session: Session) => boolean,
): ActivityGroups {
  const q = query.trim();
  const working: Placed[] = [];
  const completed: Placed[] = [];
  const urgency = (p: Placed): number => {
    if (p.session.attention && !hasActiveParent(p.nodeId, p.session, nodes)) return 0;
    if (p.session.attention || p.session.state === SessionState.RUNNING) return 1;
    if (isUnread?.(p.nodeId, p.session)) return 2;
    return 3;
  };
  for (const p of allSessions(nodes, nodeOrder)) {
    if (q && !matchesQuery(p.session.title, q)) continue;
    const u = urgency(p);
    if (u < 2) working.push(p);
    else if (u === 2) completed.push(p);
  }
  working.sort((a, b) => urgency(a) - urgency(b) || timeOf(b.session, "activity") - timeOf(a.session, "activity"));
  completed.sort((a, b) => timeOf(b.session, "activity") - timeOf(a.session, "activity"));
  return { working, completed };
}

/**
 * Activity view list: sessions waiting for approval, currently running, or
 * matching the unread predicate, ordered strictly by urgency then recency.
 */
export function activitySessions(
  nodes: Record<string, NodeData>,
  nodeOrder: string[],
  query: string,
  isUnread?: (nodeId: string, session: Session) => boolean,
): Placed[] {
  const { working, completed } = activityGroups(nodes, nodeOrder, query, isUnread);
  return [...working, ...completed];
}

/**
 * The sessions as the sidebar shows them top to bottom, each once: what the
 * previous and next session commands walk.
 */
export function sidebarOrder(
  nodes: Record<string, NodeData>,
  nodeOrder: string[],
  sort: SessionSort,
  runningShelf: boolean,
  view: Pick<SidebarView, "query" | "folded" | "more"> & Partial<Pick<SidebarView, "expandedParents">>,
  hideChildSessions = false,
): Placed[] {
  const query = view.query.trim();
  const index = buildDelegationIndex(nodes, nodeOrder, sort);
  const { pinned, running } = shelves(
    allSessions(nodes, nodeOrder).filter(
      (p) => matchesSession(p.nodeId, p.session, query, index) && (!hideChildSessions || query !== "" || !index.nested.has(sessionKey(p.nodeId, p.session.name))),
    ),
    sort,
    runningShelf,
  );
  const shelved = new Set(running.map((p) => sessionKey(p.nodeId, p.session.name)));
  const expanded = view.expandedParents ?? {};

  const walkTree = (placed: Placed): Placed[] => {
    const k = sessionKey(placed.nodeId, placed.session.name);
    const out: Placed[] = shelved.has(k) ? [] : [placed];
    if (hideChildSessions && !query) return out;
    const kids = index.childrenByParent.get(k) ?? [];
    const stats = subtreeStats(k, index);
    const open = expanded[k] ?? (stats.running > 0 || stats.waiting > 0 || index.terminalAncestors.has(k));
    if (!open && !query) return out;
    for (const child of kids) out.push(...walkTree(child));
    return out;
  };

  const rest = nodeOrder.flatMap((nodeId) => {
    const data = nodes[nodeId]!;
    const { sessions, shown: workspaces } = nodeFolderLists(nodeId, data, sort, query, index, hideChildSessions);
    return workspaces.flatMap((ws) => {
      const key = folderKey(nodeId, ws.name);
      const roots = sessions.get(ws.name) ?? [];
      const shown = query ? roots : view.folded[key] ? [] : view.more[key] ? roots : compactSessions(nodeId, roots, index);
      return shown.flatMap((session) => (query ? (shelved.has(sessionKey(nodeId, session.name)) ? [] : [{ nodeId, session }]) : walkTree({ nodeId, session })));
    });
  });
  const pinnedWalk = query ? pinned : pinned.flatMap((p) => walkTree(p));
  return [...pinnedWalk, ...running, ...rest];
}
